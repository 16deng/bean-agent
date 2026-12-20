// Package mcp exposes approved delegation and delivery reads to local MCP
// clients over stdio. The control service still makes every authorization
// decision using the credential supplied by the local launcher.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

const protocolVersion = "2025-11-25"

type request struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type response struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve uses one newline-delimited JSON-RPC message per frame. Writes stay
// sequential and stdout carries protocol messages only.
func Serve(ctx context.Context, c client.Client, in io.Reader, out io.Writer) error {
	return ServeWithReady(ctx, c, in, out, nil)
}

// ServeWithReady invokes ready once after writing a successful initialize reply.
func ServeWithReady(ctx context.Context, c client.Client, in io.Reader, out io.Writer, ready func()) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	writer := json.NewEncoder(out)
	initialized := false
	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		reply := response{Version: "2.0"}
		var req request
		switch {
		case !json.Valid(line):
			reply.Error = &rpcError{-32700, "parse error"}
		case json.Unmarshal(line, &req) != nil || req.Version != "2.0" || req.Method == "":
			reply.Error = &rpcError{-32600, "invalid request"}
		case len(req.ID) == 0:
			// Notifications, including notifications/initialized, receive no response.
			continue
		case req.ID[0] != '"' && req.ID[0] != '-' && (req.ID[0] < '0' || req.ID[0] > '9'):
			reply.Error = &rpcError{-32600, "invalid request ID"}
		default:
			reply.ID = req.ID
			reply.Result, reply.Error = dispatch(ctx, c, req, line, &initialized)
		}
		if err := writer.Encode(reply); err != nil {
			return err
		}
		if initialized && ready != nil {
			ready()
			ready = nil
		}
	}
	return scanner.Err()
}

func dispatch(ctx context.Context, c client.Client, req request, raw []byte, initialized *bool) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if *initialized || json.Unmarshal(req.Params, &p) != nil || p.ProtocolVersion == "" {
			return nil, &rpcError{-32602, "invalid initialization"}
		}
		version := protocolVersion
		switch p.ProtocolVersion {
		case "2024-11-05", "2025-03-26", "2025-06-18", protocolVersion:
			version = p.ProtocolVersion
		}
		*initialized = true
		return map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": struct{}{}},
			"serverInfo":      map[string]string{"name": "bean-agent", "version": "1"},
		}, nil
	case "ping":
		return struct{}{}, nil
	}
	if !*initialized {
		return nil, &rpcError{-32002, "server not initialized"}
	}
	switch req.Method {
	case "tools/list":
		return map[string]any{"tools": append(slices.Clone(tools), workflowPlanDraftTool)}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			return nil, &rpcError{-32602, "invalid tool call"}
		}
		if p.Name == workflowIssueDispatchTool.Name && !exactWorkflowDispatchEnvelope(raw) {
			return toolError(domain.Invalid), nil
		}
		return callTool(ctx, c, p.Name, p.Arguments)
	default:
		return nil, &rpcError{-32601, "method not found"}
	}
}

type tool struct {
	Name        string       `json:"name"`
	Description string       `json:"description"`
	InputSchema objectSchema `json:"inputSchema"`
}

type objectSchema struct {
	Type                 string            `json:"type"`
	Properties           map[string]schema `json:"properties"`
	Required             []string          `json:"required,omitempty"`
	AdditionalProperties bool              `json:"additionalProperties"`
}

type schema struct {
	Type        string `json:"type"`
	Description string `json:"description"`
}

var workflowPlanDraftTool = tool{
	Name:        "bean_draft_plan",
	Description: "Create a V2 plan draft only. The owner must separately approve the returned revision and digest. Do not automatically repeat a draft with an unknown outcome.",
	InputSchema: objectSchema{
		Type: "object", Required: []string{"project_id", "spec"}, Properties: map[string]schema{
			"project_id": {"string", "The exact registered project ID."},
			"spec":       {"object", "The V2 plan: goal, base_commit, acceptor (owner or main), issues, and optional reviewer and checks_resolved. Each issue has issue_key, title, and role, with optional write_paths, depends_on, parent_issue_key, checks_resolved and knowledge_manifest."},
		},
	},
}

var tools = []tool{
	{"bean_delegate", "Queue an already approved revision. Reuse the same key and inputs if a reply is lost.", objectSchema{
		Type: "object", Required: []string{"revision", "sha256", "key"}, Properties: map[string]schema{
			"revision": {"integer", "The approved plan revision."},
			"sha256":   {"string", "The exact approved plan digest."},
			"key":      {"string", "Stable request key for this single delegation."},
		},
	}},
	{"bean_inbox", "List runs visible to this credential in the original discussion.", objectSchema{
		Type: "object", Properties: map[string]schema{},
	}},
	workflowIssueDispatchTool,
	{"bean_get_run", "Read a run and its available delivery in the original discussion.", objectSchema{
		Type: "object", Required: []string{"run_id"}, Properties: map[string]schema{
			"run_id": {"integer", "The run ID returned by delegation or the inbox."},
		},
	}},
	workflowPlanReadTool,
	{"bean_events", "Read one page of event identifiers from the original discussion.", objectSchema{
		Type: "object", Required: []string{"after"}, Properties: map[string]schema{
			"after": {"string", "Decimal cursor as an exact string. Use 0 initially or the previous page's next_after."},
		},
	}},
	workflowNoteSearchTool,
	{"bean_knowledge_search", "Find exact project note versions visible to this credential. Returns selectors for later explicit use.", objectSchema{
		Type: "object", Properties: map[string]schema{
			"query": {"string", "Literal text to search in the note alias or Markdown. Omit to list."},
			"after": {"string", "Exclusive alias cursor from the previous page's next_after."},
		},
	}},
	{"bean_get_delivery", "Read one exact V2 delivery and its verified evidence by project and delivery ID. This does not sign off, run checks, or apply a patch.", objectSchema{
		Type: "object", Required: []string{"project_id", "delivery_id"}, Properties: map[string]schema{
			"project_id":  {"string", "The registered project ID."},
			"delivery_id": {"string", "The exact delivery ID; no latest-delivery fallback."},
		},
	}},
	workflowWorkNoteTool,
}

func callTool(ctx context.Context, c client.Client, name string, raw json.RawMessage) (any, *rpcError) {
	const inbox = "/v1/threads/ledger/deliveries"
	var value any
	var err error
	switch name {
	case "bean_draft_plan":
		var a struct {
			ProjectID string                   `json:"project_id"`
			Spec      *domain.WorkflowPlanSpec `json:"spec"`
		}
		// Check the original text before decoding can replace malformed input with U+FFFD.
		if !domain.ValidWorkflowJSONText(raw) || !decodeArguments(raw, &a) || a.Spec == nil {
			return toolError(domain.Invalid), nil
		}
		value, err = c.DraftWorkflowPlan(ctx, a.ProjectID, *a.Spec)
	case "bean_delegate":
		var a struct {
			Revision int    `json:"revision"`
			Digest   string `json:"sha256"`
			Key      string `json:"key"`
		}
		if !decodeArguments(raw, &a) {
			return toolError(domain.Invalid), nil
		}
		value, err = c.Dispatch(ctx, a.Key, domain.Selection{Revision: a.Revision, Digest: a.Digest})
	case "bean_inbox":
		if len(raw) != 0 && !decodeArguments(raw, &struct{}{}) {
			return toolError(domain.Invalid), nil
		}
		value, err = c.Call(ctx, http.MethodGet, inbox, nil)
	case "bean_dispatch_issue":
		project, request, ok := decodeWorkflowIssueDispatch(raw)
		if !ok {
			return toolError(domain.Invalid), nil
		}
		value, err = c.DelegateWorkflowRun(ctx, project, request)
	case "bean_get_run":
		var a struct {
			Run int `json:"run_id"`
		}
		if !decodeArguments(raw, &a) || a.Run < 1 || a.Run > 2147483647 {
			return toolError(domain.Invalid), nil
		}
		value, err = c.Call(ctx, http.MethodGet, fmt.Sprintf("%s/%d", inbox, a.Run), nil)
	case "bean_get_plan":
		project, revision, ok := decodeWorkflowPlanSelection(raw)
		if !ok {
			return toolError(domain.Invalid), nil
		}
		value, err = c.WorkflowPlan(ctx, project, revision)
	case "bean_events":
		var a struct {
			After string `json:"after"`
		}
		if !decodeArguments(raw, &a) {
			return toolError(domain.Invalid), nil
		}
		after, cursorErr := domain.ParseEventCursor(a.After)
		if cursorErr != nil {
			return toolError(cursorErr), nil
		}
		var page domain.EventPage
		page, err = c.Events(ctx, after)
		value = eventWirePage(page)
	case "bean_search_workflow_notes":
		project, query, ok := decodeWorkflowNoteSearch(raw)
		if !ok {
			return toolError(domain.Invalid), nil
		}
		value, err = c.SearchWorkflowNotes(ctx, project, query)
	case "bean_knowledge_search":
		var query domain.ProjectMarkdownSearch
		if len(raw) != 0 && !decodeArguments(raw, &query) {
			return toolError(domain.Invalid), nil
		}
		value, err = c.SearchProjectMarkdown(ctx, query)
	case "bean_get_delivery":
		var a struct {
			ProjectID  string `json:"project_id"`
			DeliveryID string `json:"delivery_id"`
		}
		if !decodeArguments(raw, &a) {
			return toolError(domain.Invalid), nil
		}
		value, err = c.WorkflowDelivery(ctx, a.ProjectID, a.DeliveryID)
	case "bean_get_accepted_work_note":
		project, delivery, digest, ok := decodeAcceptedWorkNoteSelection(raw)
		if !ok {
			return toolError(domain.Invalid), nil
		}
		value, err = c.AcceptedWorkflowWorkNote(ctx, project, delivery, digest)
	default:
		return nil, &rpcError{-32602, "unknown tool"}
	}
	if err != nil {
		return toolError(err), nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return toolError(domain.BadArtifact), nil
	}
	return toolResult(string(data), false), nil
}

type wireEvent struct {
	Seq      int64  `json:"seq,string"`
	Kind     string `json:"kind"`
	Revision int    `json:"revision,omitempty"`
	Run      int64  `json:"run_id,omitempty"`
}

// Tool callers may parse the result with a JavaScript JSON parser. Preserve
// all event positions as decimal strings rather than rounded numbers.
func eventWirePage(page domain.EventPage) any {
	wire := struct {
		Thread    string      `json:"thread_id"`
		Watermark int64       `json:"watermark,string"`
		NextAfter int64       `json:"next_after,string"`
		More      bool        `json:"more_events"`
		Events    []wireEvent `json:"events"`
	}{
		Thread: page.Thread, Watermark: page.Watermark, NextAfter: page.NextAfter, More: page.More,
		Events: make([]wireEvent, 0, len(page.Events)),
	}
	for _, event := range page.Events {
		wire.Events = append(wire.Events, wireEvent(event))
	}
	return wire
}

func decodeArguments(raw json.RawMessage, out any) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(out) == nil
}

func toolError(err error) any {
	code := "control_error"
	var fault domain.Fault
	if errors.As(err, &fault) {
		code = string(fault)
	} else if errors.Is(err, client.ErrNoReply) {
		code = "no_reply"
	}
	data, _ := json.Marshal(map[string]string{"error": code})
	return toolResult(string(data), true)
}

func toolResult(text string, failed bool) any {
	return map[string]any{
		"content": []map[string]string{{"type": "text", "text": text}},
		"isError": failed,
	}
}

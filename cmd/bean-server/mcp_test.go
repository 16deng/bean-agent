//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestMCPWorkflowDeliveryRejectsInvalidSelectorsLocally(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("malformed delivery tool input reached the control service: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	frames := []string{mcpInitialize}
	for _, arguments := range []string{
		`{}`,
		`{"project_id":"proj_fixture"}`,
		`{"delivery_id":"delivery-fixture"}`,
		`{"project_id":"proj_fixture","delivery_id":3}`,
		`{"project_id":"proj_fixture","delivery_id":"delivery-fixture","accept":true}`,
		`{"project_id":"proj_fixture","delivery_id":"delivery/other"}`,
		`{"project_id":"project/other","delivery_id":"delivery-fixture"}`,
	} {
		id := strconv.Itoa(len(frames))
		frames = append(frames, `{"jsonrpc":"2.0","id":`+id+`,"method":"tools/call","params":{"name":"bean_get_delivery","arguments":`+arguments+`}}`)
	}
	replies := runMCP(t, server.Listener.Addr().String(), "synthetic", frames...)
	if len(replies) != len(frames) {
		t.Fatalf("expected %d replies, got %d", len(frames), len(replies))
	}
	for _, reply := range replies[1:] {
		reply.check(t, string(domain.Invalid))
	}
}

const mcpInitialize = `{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

type mcpReply struct {
	ID     json.RawMessage
	Result json.RawMessage
	Error  struct {
		Code int
	}
}

func runMCP(t *testing.T, addr, token string, frames ...string) []mcpReply {
	t.Helper()
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), prog, "mcp")
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + addr, "BEAN_TOKEN=" + token}
	cmd.Stdin = strings.NewReader(strings.Join(frames, "\n") + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bean mcp: %v: %s", err, stderr.String())
	}
	decoder := json.NewDecoder(bytes.NewReader(out))
	var replies []mcpReply
	for {
		var reply mcpReply
		err := decoder.Decode(&reply)
		if err == io.EOF {
			return replies
		}
		if err != nil {
			t.Fatal(err)
		}
		replies = append(replies, reply)
	}
}

func (reply mcpReply) check(t *testing.T, code string) map[string]any {
	t.Helper()
	var result struct {
		Content []struct{ Type, Text string }
		IsError bool
	}
	if err := json.Unmarshal(reply.Result, &result); err != nil || len(result.Content) != 1 ||
		result.Content[0].Type != "text" || result.IsError != (code != "") {
		t.Fatalf("unexpected tool response: %s", reply.Result)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].Text), &body); err != nil || (code != "" && body["error"] != code) {
		t.Fatalf("want error %q, got %s", code, result.Content[0].Text)
	}
	return body
}

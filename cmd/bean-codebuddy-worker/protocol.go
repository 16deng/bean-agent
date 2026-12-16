package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// These fields mirror the kind:command development envelope of bean workspace.
type developmentRequest struct {
	Role         string             `json:"role"`
	Instructions string             `json:"instructions"`
	Issue        int                `json:"issue"`
	Attempt      int                `json:"attempt"`
	Goal         string             `json:"goal,omitempty"`
	Ticket       developmentTicket  `json:"ticket"`
	Files        map[string]*string `json:"files,omitempty"`
	Comments     []comment          `json:"comments,omitempty"`
	Prior        string             `json:"prior_feedback,omitempty"`
	Patch        string             `json:"patch,omitempty"`
	Tests        []checkResult      `json:"tests,omitempty"`
}

type developmentTicket struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Brief     string   `json:"brief"`
	Agent     string   `json:"agent"`
	Read      []string `json:"read,omitempty"`
	Write     []string `json:"write"`
	Knowledge []string `json:"knowledge,omitempty"`
	Depends   []string `json:"depends,omitempty"`
	Checks    []string `json:"checks,omitempty"`
}

type comment struct {
	Ticket   string   `json:"ticket"`
	Text     string   `json:"text"`
	Mentions []string `json:"mentions,omitempty"`
	At       string   `json:"at"`
}

type checkResult struct {
	Name   string `json:"name"`
	Exit   int    `json:"exit"`
	Output string `json:"output"`
}

type reply struct {
	Session string `json:"session"`
	Text    string `json:"text"`
}

var ticketID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)
var errInvalidRequest = errors.New("invalid CodeBuddy development request")
var errInvalidResult = errors.New("CodeBuddy did not return a successful native result")

func readRequest(input io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(input, maxPayload+1))
	if err != nil || len(data) > maxPayload {
		return nil, errors.New("could not read a bounded CodeBuddy request")
	}
	fields, ok := uniqueObject(data)
	if !ok {
		return nil, errInvalidRequest
	}
	if _, ok := uniqueObject(fields["ticket"]); !ok {
		return nil, errInvalidRequest
	}
	var req developmentRequest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || !req.valid() {
		return nil, errInvalidRequest
	}
	// Canonicalize the validated envelope before giving it to another parser.
	data, err = json.Marshal(req)
	if err != nil || len(data) > maxPayload {
		return nil, errInvalidRequest
	}
	return data, nil
}

func (r developmentRequest) valid() bool {
	t := r.Ticket
	if r.Role != "development" || r.Issue < 1 || r.Attempt < 1 || strings.TrimSpace(r.Instructions) == "" ||
		strings.ContainsRune(r.Instructions, 0) || !ticketID.MatchString(t.ID) || t.ID == "integration" ||
		len(t.Write) < 1 || len(t.Write) > 24 || len(t.Read) > 48 || len(t.Knowledge) > 24 {
		return false
	}
	for _, c := range r.Comments {
		if c.Ticket != "" && c.Ticket != t.ID {
			return false
		}
	}
	allowed := make(map[string]bool)
	for _, file := range t.Write {
		if !projectPath(file) || allowed[file] {
			return false
		}
		allowed[file] = true
	}
	for _, list := range [][]string{t.Read, t.Knowledge} {
		for _, file := range list {
			if !projectPath(file) {
				return false
			}
			allowed[file] = true
		}
	}
	total := 0
	for file, body := range r.Files {
		if !allowed[file] || body == nil || len(*body) > 128<<10 || strings.ContainsRune(*body, 0) {
			return false
		}
		total += len(*body)
	}
	return total <= 768<<10
}

func projectPath(file string) bool {
	if !fs.ValidPath(file) || file == "." || len(file) > 240 || strings.ContainsAny(file, "\\:\x00\r\n\t") {
		return false
	}
	for _, part := range strings.Split(file, "/") {
		if strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}

// Reject incomplete, non-object, and ambiguous envelopes before reading their fields.
func uniqueObject(data []byte) (map[string]json.RawMessage, bool) {
	if !utf8.Valid(data) || !json.Valid(data) {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		key := strings.ToLower(name)
		if err != nil || !ok || seen[key] {
			return nil, false
		}
		seen[key] = true
		var field json.RawMessage
		if decoder.Decode(&field) != nil {
			return nil, false
		}
		fields[name] = field
	}
	return fields, true
}

func readNativeResult(data []byte) (reply, error) {
	if !utf8.Valid(data) || !json.Valid(data) {
		return reply{}, errInvalidResult
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return reply{}, errInvalidResult
	}
	switch trimmed[0] {
	case '{':
		fields, ok := uniqueObject(trimmed)
		if !ok {
			return reply{}, errInvalidResult
		}
		return parseNativeResultObject(fields)
	case '[':
		fields, ok := finalArrayResultObject(trimmed)
		if !ok {
			return reply{}, errInvalidResult
		}
		return parseNativeResultObject(fields)
	default:
		return reply{}, errInvalidResult
	}
}

// CodeBuddy 2.x --output-format json emits a JSON array of event objects ending
// with one final result object. Require every element to be a unique-key object,
// disallow earlier result entries, and parse only the terminal result entry.
func finalArrayResultObject(data []byte) (map[string]json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('[') {
		return nil, false
	}
	var items []json.RawMessage
	for decoder.More() {
		var item json.RawMessage
		if decoder.Decode(&item) != nil {
			return nil, false
		}
		items = append(items, item)
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim(']') {
		return nil, false
	}
	if _, err := decoder.Token(); err != io.EOF || len(items) == 0 {
		return nil, false
	}
	var last map[string]json.RawMessage
	for i, item := range items {
		fields, ok := uniqueObject(item)
		if !ok {
			return nil, false
		}
		isResult := string(fields["type"]) == `"result"`
		if i < len(items)-1 && isResult {
			return nil, false
		}
		if i == len(items)-1 {
			if !isResult {
				return nil, false
			}
			last = fields
		}
	}
	return last, true
}

func parseNativeResultObject(fields map[string]json.RawMessage) (reply, error) {
	if string(fields["type"]) != `"result"` || string(fields["subtype"]) != `"success"` ||
		string(fields["is_error"]) != "false" {
		return reply{}, errInvalidResult
	}
	var result reply
	if json.Unmarshal(fields["session_id"], &result.Session) != nil ||
		json.Unmarshal(fields["result"], &result.Text) != nil ||
		result.Session == "" || len(result.Session) > 256 ||
		strings.ContainsFunc(result.Session, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) ||
		strings.TrimSpace(result.Text) == "" || strings.ContainsRune(result.Text, 0) {
		return reply{}, errInvalidResult
	}
	return result, nil
}

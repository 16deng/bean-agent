package domain

import (
	"math"
	"strconv"
	"strings"
	"testing"
)

func TestWorkflowRunRequestValidation(t *testing.T) {
	valid := WorkflowRunRequest{Revision: 1, Digest: strings.Repeat("a", 64), IssueKey: "Docs_2", IdempotencyKey: "issue-once"}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	last := valid
	last.Revision = math.MaxInt32
	if err := last.Validate(); err != nil {
		t.Fatalf("maximum PostgreSQL integer revision: %v", err)
	}
	if strconv.IntSize > 32 {
		last.Revision++
		if err := last.Validate(); err != Invalid {
			t.Fatalf("overflowing PostgreSQL integer revision: %v", err)
		}
	}
	for name, mutate := range map[string]func(*WorkflowRunRequest){
		"zero revision":         func(r *WorkflowRunRequest) { r.Revision = 0 },
		"negative revision":     func(r *WorkflowRunRequest) { r.Revision = -1 },
		"malformed digest":      func(r *WorkflowRunRequest) { r.Digest = "not-a-digest" },
		"uppercase digest":      func(r *WorkflowRunRequest) { r.Digest = strings.ToUpper(r.Digest) },
		"unsafe issue key":      func(r *WorkflowRunRequest) { r.IssueKey = "../docs" },
		"missing issue key":     func(r *WorkflowRunRequest) { r.IssueKey = "" },
		"unsafe request key":    func(r *WorkflowRunRequest) { r.IdempotencyKey = "bad%2fkey" },
		"oversized request key": func(r *WorkflowRunRequest) { r.IdempotencyKey = strings.Repeat("k", 97) },
	} {
		t.Run(name, func(t *testing.T) {
			request := valid
			mutate(&request)
			if err := request.Validate(); err != Invalid {
				t.Fatalf("Validate() = %v, want %v", err, Invalid)
			}
		})
	}
}

func TestWorkflowRunRequestPayloadDigest(t *testing.T) {
	request := WorkflowRunRequest{Revision: 7, Digest: strings.Repeat("a", 64), IssueKey: "docs", IdempotencyKey: "once"}
	digest := request.PayloadDigest("project-a")
	want := Hash([]byte(`{"project_id":"project-a","revision":7,"digest":"` + request.Digest + `","issue_key":"docs","kind":"execute"}`))
	if digest != want || request.PayloadDigest("project-a") != want {
		t.Fatalf("PayloadDigest() = %s, want %s", digest, want)
	}
	if request.PayloadDigest("project-b") == digest {
		t.Fatal("project must bind the request digest")
	}
	for name, mutate := range map[string]func(*WorkflowRunRequest){
		"revision":    func(r *WorkflowRunRequest) { r.Revision++ },
		"plan digest": func(r *WorkflowRunRequest) { r.Digest = strings.Repeat("b", 64) },
		"issue key":   func(r *WorkflowRunRequest) { r.IssueKey = "source" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := request
			mutate(&changed)
			if changed.PayloadDigest("project-a") == digest {
				t.Fatalf("changing %s must change the request digest", name)
			}
		})
	}
	request.IdempotencyKey = "different-key"
	if request.PayloadDigest("project-a") != digest {
		t.Fatal("the lookup key must be independent of the request digest")
	}
}

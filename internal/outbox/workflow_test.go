package outbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestWorkflowOutboxResendsTheDurablePayloadAfterRestart(t *testing.T) {
	root := t.TempDir()
	completion := domain.WorkflowExecuteCompletion{
		ProjectID: "fixture-project", PlanRevision: 2, PlanDigest: strings.Repeat("d", 64),
		IssueID: "fixture-issue", RunID: "fixture-run", Attempt: 3, CompletionKey: "fixture-finish",
		WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{Summary: "Worker fixture",
			Checks: []domain.WorkflowCheckResult{{Argv: []string{"git", "diff", "--check"}, Output: strings.Repeat("x", 2*domain.MaxReport)}}},
		WorkNote: "Fixture work note.",
	}
	expected, err := json.Marshal(completion)
	if err != nil || len(expected) <= domain.MaxReport {
		t.Fatalf("expected a workflow payload larger than the report budget: %d bytes (%v)", len(expected), err)
	}
	_, deliveryDigest, payloadDigest, err := completion.Digests()
	if err != nil {
		t.Fatal(err)
	}
	deliveryID, noteID := completion.EvidenceIDs()
	receipt := domain.WorkflowCompletionReceipt{
		ProjectID: completion.ProjectID, PlanRevision: completion.PlanRevision, PlanDigest: completion.PlanDigest,
		IssueID: completion.IssueID, RunID: completion.RunID, Attempt: completion.Attempt, CompletionKey: completion.CompletionKey,
		DeliveryID: deliveryID, WorkNoteID: noteID, PayloadSHA: payloadDigest, DeliveryDigest: deliveryDigest,
	}
	box, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = box.Close() })
	key, err := box.SaveWorkflowCompletion(completion)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := box.SaveWorkflowCompletion(completion); err != nil || replay != key {
		t.Fatalf("save replay: %+v (%v)", replay, err)
	}
	dir, err := key.dir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, dir, "completion.json")
	assertPending := func() {
		t.Helper()
		stored, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(stored, expected) {
			t.Fatalf("durable payload differs: %d bytes (%v)", len(stored), err)
		}
	}
	assertPending()
	modified := completion
	modified.CompletionKey = "different-key"
	if _, err := box.SaveWorkflowCompletion(modified); err != domain.Changed {
		t.Fatalf("attempt accepted a different completion key: %v", err)
	}

	ticket := strings.Repeat("b", 64)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(body, append(bytes.Clone(expected), '\n')) || r.Method != http.MethodPut ||
			r.URL.Path != "/v2/projects/fixture-project/runs/fixture-run/attempts/3/completion-requests/fixture-finish" ||
			r.Header.Get("Authorization") != "Device "+ticket {
			t.Errorf("resent request differs from the saved completion (%v)", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch calls.Add(1) {
		case 1:
			// The control fixture processed the bytes but returned no receipt.
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Error("expected an HTTP/1 connection")
				return
			}
			conn, _, err := hijacker.Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
		case 2:
			bad := receipt
			bad.DeliveryDigest = strings.Repeat("c", 64)
			_ = json.NewEncoder(w).Encode(bad)
		default:
			_ = json.NewEncoder(w).Encode(receipt)
		}
	}))
	t.Cleanup(server.Close)
	worker, err := client.NewDeviceClient(server.URL, ticket)
	if err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(root, dir, ".saving-completion.json")
	if err := os.Rename(path, stage); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stage, expected[:len(expected)/2], 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := box.ResendWorkflowCompletion(t.Context(), worker, key); !errors.Is(err, domain.Pending) || calls.Load() != 0 {
		t.Fatalf("incomplete local body should stay pending without transmission: %v (%d calls)", err, calls.Load())
	}
	if partial, err := os.ReadFile(stage); err != nil || !bytes.Equal(partial, expected[:len(expected)/2]) {
		t.Fatalf("incomplete stage changed: %d bytes (%v)", len(partial), err)
	}
	if err := os.WriteFile(stage, expected, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := box.ResendWorkflowCompletion(t.Context(), worker, key); !errors.Is(err, client.ErrNoReply) {
		t.Fatalf("lost reply: %v", err)
	}
	assertPending()
	if err := box.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if got, err := reopened.ResendWorkflowCompletion(t.Context(), worker, key); err == nil || got != (domain.WorkflowCompletionReceipt{}) {
		t.Fatalf("mismatched reply: %+v (%v)", got, err)
	}
	assertPending()
	if got, err := reopened.ResendWorkflowCompletion(t.Context(), worker, key); err != nil || got != receipt {
		t.Fatalf("recovered receipt: %+v (%v)", got, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("acknowledged body still in outbox: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(root, dir, "sha256")); err != nil || string(got) != payloadDigest {
		t.Fatalf("attempt digest after acknowledgement: %q (%v)", got, err)
	}
	if _, err := reopened.SaveWorkflowCompletion(modified); err != domain.Changed || calls.Load() != 3 {
		t.Fatalf("sealed attempt accepted different bytes or retried unexpectedly: %v (%d calls)", err, calls.Load())
	}
}

func TestWorkflowReviewOutboxResendsOnlyTheSavedDecision(t *testing.T) {
	root := t.TempDir()
	decision := domain.WorkflowReviewCompletion{
		ProjectID: "fixture-project", PlanRevision: 2, PlanDigest: strings.Repeat("a", 64),
		IssueID: "fixture-issue", RunID: "fixture-review", Attempt: 4, CompletionKey: "fixture-verdict",
		DeliveryID: "fixture-delivery", DeliveryDigest: strings.Repeat("b", 64),
		Verdict: "rejected", Reason: "Missing check for A & B.",
	}
	expected, err := json.Marshal(decision)
	if err != nil {
		t.Fatal(err)
	}
	receipt := domain.WorkflowReviewCompletionReceipt{
		ProjectID: decision.ProjectID, PlanRevision: decision.PlanRevision, PlanDigest: decision.PlanDigest,
		IssueID: decision.IssueID, RunID: decision.RunID, Attempt: decision.Attempt, CompletionKey: decision.CompletionKey,
		DeliveryID: decision.DeliveryID, DeliveryDigest: decision.DeliveryDigest, Verdict: decision.Verdict,
		PayloadSHA: domain.Hash(expected), RecordedAt: time.Unix(1, 0).UTC(), Archived: true,
	}
	box, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	key, err := box.SaveWorkflowReviewCompletion(decision)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := box.SaveWorkflowReviewCompletion(decision); err != nil || replay != key {
		t.Fatalf("save replay: %+v (%v)", replay, err)
	}
	changed := decision
	changed.DeliveryDigest = strings.Repeat("d", 64)
	if _, err := box.SaveWorkflowReviewCompletion(changed); err != domain.Changed {
		t.Fatalf("same key changed delivery: %v", err)
	}
	dir, err := key.dir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, dir, "completion.json")
	assertPending := func() {
		t.Helper()
		if stored, err := os.ReadFile(path); err != nil || !bytes.Equal(stored, expected) {
			t.Fatalf("pending decision differs: %d bytes (%v)", len(stored), err)
		}
	}
	assertPending()

	ticket := strings.Repeat("c", 64)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(body, append(bytes.Clone(expected), '\n')) || r.Method != http.MethodPut ||
			r.URL.Path != "/v2/projects/fixture-project/runs/fixture-review/attempts/4/review-completion-requests/fixture-verdict" ||
			r.Header.Get("Authorization") != "Device "+ticket {
			t.Error("unexpected review request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch calls.Add(1) {
		case 1:
			panic(http.ErrAbortHandler) // The decision arrived but the response was lost.
		case 2:
			bad := receipt
			bad.DeliveryDigest = changed.DeliveryDigest
			_ = json.NewEncoder(w).Encode(bad)
		case 3:
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]domain.Fault{"error": domain.KeyConflict})
		default:
			_ = json.NewEncoder(w).Encode(receipt)
		}
	}))
	t.Cleanup(server.Close)
	worker, err := client.NewDeviceClient(server.URL, ticket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := box.ResendWorkflowCompletion(t.Context(), worker, key); err != domain.BadArtifact || calls.Load() != 0 {
		t.Fatalf("review sent as execution: %v", err)
	}
	if _, err := box.ResendWorkflowReviewCompletion(t.Context(), worker, key); err != client.ErrNoReply {
		t.Fatalf("lost receipt: %v", err)
	}
	assertPending()
	if err := box.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if got, err := reopened.ResendWorkflowReviewCompletion(t.Context(), worker, key); err == nil || got != (domain.WorkflowReviewCompletionReceipt{}) {
		t.Fatalf("accepted wrong delivery: %+v (%v)", got, err)
	}
	assertPending()
	if _, err := reopened.ResendWorkflowReviewCompletion(t.Context(), worker, key); err != domain.KeyConflict {
		t.Fatalf("conflict: %v", err)
	}
	assertPending()
	if err := os.WriteFile(path, expected[:len(expected)/2], 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.ResendWorkflowReviewCompletion(t.Context(), worker, key); err != domain.Changed || calls.Load() != 3 {
		t.Fatalf("corrupted decision: %v (%d calls)", err, calls.Load())
	}
	if err := os.WriteFile(path, expected, 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := reopened.ResendWorkflowReviewCompletion(t.Context(), worker, key); err != nil || got != receipt || calls.Load() != 4 {
		t.Fatalf("late decision: %+v (%v), %d calls", got, err, calls.Load())
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("acknowledged body still pending: %v", err)
	}
	otherKey := decision
	otherKey.CompletionKey = "other-verdict"
	if _, err := reopened.SaveWorkflowReviewCompletion(otherKey); err != domain.Changed {
		t.Fatalf("reused attempt with another key: %v", err)
	}
}

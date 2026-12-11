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

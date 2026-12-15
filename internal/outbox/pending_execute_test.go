package outbox

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestPendingExecuteRequiresExactDurableBody(t *testing.T) {
	root := t.TempDir()
	b, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	key := WorkflowKey{ProjectID: "project", RunID: "run_" + domain.Hash([]byte("one")), Attempt: 1}
	if p, err := b.PendingExecute(key); err != nil || p != nil {
		t.Fatalf("fresh: %v %v", p, err)
	}
	c := domain.WorkflowExecuteCompletion{
		ProjectID: key.ProjectID, RunID: key.RunID, Attempt: 1, PlanRevision: 2, PlanDigest: domain.Hash(nil),
		IssueID: "issue_" + domain.Hash(nil), CompletionKey: "first", WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{
			Summary: "failing command", Checks: []domain.WorkflowCheckResult{{Argv: []string{"false"}, Exit: 1}}}}
	if saved, err := b.SaveWorkflowCompletion(c); err != nil || saved != key {
		t.Fatalf("save: %v", err)
	}
	dir, _ := key.dir()
	file := filepath.Join(root, dir, "completion.json")
	if err := os.Rename(file, filepath.Join(root, dir, ".saving-completion.json")); err != nil {
		t.Fatal(err)
	}
	p, err := b.PendingExecute(key)
	if err != nil || p == nil || p.Key() != "first" || p.ChecksPassed() {
		t.Fatalf("recover: %v", err)
	}
	if _, err := p.Resend(t.Context(), client.DeviceClient{}); err != domain.InvalidDeviceTicket {
		t.Fatalf("invalid device: %v", err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal("unconfirmed completion lost")
	}
	if err := os.Rename(file, file+".held"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.PendingExecute(key); !errors.Is(err, domain.WrongState) {
		t.Fatalf("digest-only attempt: %v", err)
	}
	if err := os.WriteFile(file, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.PendingExecute(key); !errors.Is(err, domain.Changed) {
		t.Fatalf("altered completion: %v", err)
	}
}

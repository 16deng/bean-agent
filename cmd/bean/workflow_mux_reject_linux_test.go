//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestMuxWorkflowAcceptanceRejectsWithoutWriting(t *testing.T) {
	x := newMuxAcceptanceFixture(t)
	ctx := t.Context()
	refs := runGit(t, x.repo, "show-ref", "--head")
	assertPending := func(t *testing.T) {
		t.Helper()
		var status string
		var unsigned bool
		var runs, deliveries int
		err := x.db.QueryRow(ctx, `SELECT i.status, d.accepted_at IS NULL AND d.accepted_by IS NULL,
			(SELECT count(*) FROM bean_v2_runs), (SELECT count(*) FROM bean_v2_deliveries)
			FROM bean_v2_issues i JOIN bean_v2_deliveries d ON i.current_delivery_id=d.delivery_id
			WHERE i.issue_id=$1 AND d.delivery_id=$2`, x.delivery.IssueID, x.delivery.DeliveryID).
			Scan(&status, &unsigned, &runs, &deliveries)
		if err != nil || status != "awaiting_accept" || !unsigned || runs != 1 || deliveries != 1 {
			t.Fatalf("pending delivery: status=%q unsigned=%v runs=%d deliveries=%d err=%v", status, unsigned, runs, deliveries, err)
		}
		if got := runGit(t, x.repo, "show-ref", "--head"); got != refs {
			t.Fatalf("Git refs changed from %q to %q", refs, got)
		}
		if got := runGit(t, x.repo, "status", "--porcelain", "--branch"); got != "## main" {
			t.Fatalf("checkout, index or worktree changed: %q", got)
		}
	}
	reject := func(t *testing.T, token, answer, want string, onPrompt func(string)) {
		t.Helper()
		if answer == "" {
			onPrompt = func(string) { t.Fatal("archived delivery prompted for confirmation") }
		}
		out, err := runMuxAcceptancePTY(t, x.f, x.repo, token, answer, onPrompt, x.args()...)
		if err == nil || !strings.Contains(out, want) || strings.Contains(out, "Acceptance confirmed") {
			t.Fatalf("wanted rejection %q, got %q (%v)", want, out, err)
		}
		if strings.Contains(out, "Type ACCEPT") != (answer != "") {
			t.Fatalf("unexpected confirmation prompt state: %q", out)
		}
		assertPending(t)
	}

	t.Run("cancel", func(t *testing.T) {
		reject(t, x.f.owner, "CANCEL\n", "acceptance cancelled", func(string) { assertPending(t) })
	})
	t.Run("main cannot accept for owner", func(t *testing.T) {
		reject(t, x.f.main, "ACCEPT\n", string(domain.Denied), nil)
	})
	t.Run("project rebound during preview", func(t *testing.T) {
		// A fresh init uses the same Git history and control address but a different project ID.
		marker := filepath.Join(x.repo, ".git", projectBindingFile)
		reject(t, x.f.owner, "ACCEPT\n", "project binding changed", func(string) {
			if err := os.Rename(marker, marker+".saved"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Rename(marker+".saved", marker); err != nil {
					t.Error(err)
				}
			})
			other := registerMuxFixtureProject(t, x.f, x.repo)
			if other.ID == x.plan.ProjectID || other.InitialCommit != x.plan.Spec.BaseCommit {
				t.Fatal("expected a distinct project at the same base")
			}
		})
	})
	t.Run("plan superseded during preview", func(t *testing.T) {
		reject(t, x.f.owner, "ACCEPT\n", string(domain.Stale), func(string) {
			next, err := x.owner.DraftWorkflowPlan(ctx, x.plan.ProjectID, x.plan.Spec)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := x.owner.ApproveWorkflowPlan(ctx, next.ProjectID, next.Revision, next.Digest); err != nil {
				t.Fatal(err)
			}
		})
		// Reopening the archived delivery must fail before asking for input.
		reject(t, x.f.owner, "", "acceptance requires a current delivery", nil)
	})
}

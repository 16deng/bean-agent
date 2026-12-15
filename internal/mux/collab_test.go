package mux

import (
	"errors"
	"strings"
	"testing"
)

func TestCollabCommentsReviewGateAndDependencyAdvancement(t *testing.T) {
	b := NewMemoryDispatchBackend()
	sub, err := b.SubmitPlan(DispatchPlan{
		Goal: "API then tests",
		Tasks: []DispatchTask{
			{ID: "api", Title: "Build API", Brief: "Implement handler", Worker: "/bin/sh", RequireReview: true},
			{ID: "tests", Title: "Add tests", Brief: "Verify handler", Worker: "/bin/sh", DependsOn: []string{"api"}},
		},
	})
	if err != nil {
		t.Fatalf("SubmitPlan: %v", err)
	}
	if _, err := b.ApprovePlan(sub.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	if err := b.MarkTaskRunning("api"); err != nil {
		t.Fatalf("MarkTaskRunning: %v", err)
	}

	// Comment normal & rejection paths.
	if _, err := b.AddComment("api", "user", "   ", false); err == nil {
		t.Fatal("accepted blank comment")
	}
	if _, err := b.AddComment("unknown", "user", "hi", false); err == nil {
		t.Fatal("accepted comment for unknown task")
	}
	c, err := b.AddComment("api", "user", "use token bucket", true)
	if err != nil || c.ID == "" || !c.Delivered {
		t.Fatalf("AddComment = %+v, %v", c, err)
	}

	// Accepting a waiting downstream task before upstream is accepted must fail.
	if _, err := b.AcceptTask(sub.ID, "tests", "", "", nil); err == nil || !strings.Contains(err.Error(), "waiting") {
		t.Fatalf("expected waiting error for tests, got %v", err)
	}

	// RequireReview=true blocks acceptance until reviewed (or toggled off).
	if _, err := b.AcceptTask(sub.ID, "api", "1 file", "diff", nil); err == nil || !strings.Contains(err.Error(), "requires review") {
		t.Fatalf("expected review gate error, got %v", err)
	}
	if err := b.MarkReviewed(sub.ID, "api", "patch-api", "looks good"); err != nil {
		t.Fatalf("MarkReviewed: %v", err)
	}
	if next, err := b.AcceptTask(sub.ID, "api", "1 file changed", "patch-api", func([]string) error {
		return errors.New("delivery is temporarily unavailable")
	}); err == nil || len(next) != 0 {
		t.Fatalf("failed delivery advanced downstream: %+v (%v)", next, err)
	}
	task, _ := b.TaskRecord("api")
	waiting, _ := b.TaskRecord("tests")
	if task.Phase != TaskRunning || waiting.Phase != TaskWaitingDeps {
		t.Fatalf("failed delivery changed state: %s, %s", task.Phase, waiting.Phase)
	}
	downstream, err := b.AcceptTask(sub.ID, "api", "1 file changed", "patch-api", fixtureLanding)
	if err != nil {
		t.Fatalf("AcceptTask(api): %v", err)
	}
	if len(downstream) != 1 || downstream[0].ID != "tests" {
		t.Fatalf("downstream = %+v, want [tests]", downstream)
	}

	// Downstream task defaults to review-free (RequireReview=false) and can be accepted directly once running.
	if err := b.MarkTaskRunning("tests"); err != nil {
		t.Fatalf("MarkTaskRunning(tests): %v", err)
	}
	downstream2, err := b.AcceptTask(sub.ID, "tests", "1 file changed", "patch-tests", fixtureLanding)
	if err != nil || len(downstream2) != 0 {
		t.Fatalf("AcceptTask(tests) = %+v, %v", downstream2, err)
	}
	// Double accept must fail.
	if _, err := b.AcceptTask(sub.ID, "tests", "", "", nil); err == nil {
		t.Fatal("accepted already-accepted task")
	}
}

func fixtureLanding([]string) error { return nil }

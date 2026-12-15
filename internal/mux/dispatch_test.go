package mux

import (
	"strings"
	"testing"
)

func TestDispatchPlanValidationAndReadyTasks(t *testing.T) {
	valid := DispatchPlan{
		Goal: "Add rate limiting",
		Tasks: []DispatchTask{
			{ID: "api", Title: "API limiter", Brief: "Add middleware", Worker: "codex"},
			{ID: "tests", Title: "Add tests", Brief: "Verify limits", Worker: "claude", DependsOn: []string{"api"}},
		},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid plan rejected: %v", err)
	}
	ready := valid.ReadyTasks(nil)
	if len(ready) != 1 || ready[0].ID != "api" {
		t.Fatalf("ready tasks before completion = %+v, want [api]", ready)
	}
	ready = valid.ReadyTasks(map[string]bool{"api": true})
	if len(ready) != 1 || ready[0].ID != "tests" {
		t.Fatalf("ready tasks after api = %+v, want [tests]", ready)
	}

	for _, tc := range []struct {
		name string
		plan DispatchPlan
		want string
	}{
		{"empty goal", DispatchPlan{Tasks: valid.Tasks}, "goal"},
		{"no tasks", DispatchPlan{Goal: "g"}, "1 and 16"},
		{"bad id", DispatchPlan{Goal: "g", Tasks: []DispatchTask{{ID: "Bad ID", Title: "t", Brief: "b", Worker: "sh"}}}, "invalid task id"},
		{"nul brief", DispatchPlan{Goal: "g", Tasks: []DispatchTask{{ID: "a", Title: "t", Brief: "bad\x00brief", Worker: "sh"}}}, "NUL"},
		{"duplicate id", DispatchPlan{Goal: "g", Tasks: []DispatchTask{
			{ID: "a", Title: "t", Brief: "b", Worker: "sh"},
			{ID: "a", Title: "t", Brief: "b", Worker: "sh"},
		}}, "duplicate task id"},
		{"self dependency", DispatchPlan{Goal: "g", Tasks: []DispatchTask{
			{ID: "a", Title: "t", Brief: "b", Worker: "sh", DependsOn: []string{"a"}},
		}}, "depend on itself"},
		{"unknown dependency", DispatchPlan{Goal: "g", Tasks: []DispatchTask{
			{ID: "a", Title: "t", Brief: "b", Worker: "sh", DependsOn: []string{"missing"}},
		}}, "unknown task"},
		{"cycle", DispatchPlan{Goal: "g", Tasks: []DispatchTask{
			{ID: "a", Title: "t", Brief: "b", Worker: "sh", DependsOn: []string{"b"}},
			{ID: "b", Title: "t", Brief: "b", Worker: "sh", DependsOn: []string{"a"}},
		}}, "cycle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.plan.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestMemoryDispatchBackendLifecycle(t *testing.T) {
	b := NewMemoryDispatchBackend()
	plan := DispatchPlan{
		Goal: "Ship feature",
		Tasks: []DispatchTask{
			{ID: "api", Title: "API", Brief: "Implement", Worker: "codex"},
		},
	}
	sub, err := b.SubmitPlan(plan)
	if err != nil || sub.Status != PlanPendingConfirm || sub.ID == "" {
		t.Fatalf("SubmitPlan = %+v, %v", sub, err)
	}
	// Second concurrent pending plan is rejected until human confirms or rejects the first.
	if _, err := b.SubmitPlan(plan); err == nil {
		t.Fatal("accepted second pending plan while first is awaiting confirmation")
	}
	toggled, err := b.ToggleTaskReview(sub.ID, "api")
	if err != nil || !toggled.Tasks[0].RequireReview {
		t.Fatalf("ToggleTaskReview = %+v, %v", toggled, err)
	}
	approved, err := b.ApprovePlan(sub.ID)
	if err != nil || approved.Status != PlanApproved {
		t.Fatalf("ApprovePlan = %+v, %v", approved, err)
	}
	if _, ok := b.PendingPlan(); ok {
		t.Fatal("pending plan still present after approval")
	}

	// Reject flow
	sub2, err := b.SubmitPlan(plan)
	if err != nil {
		t.Fatalf("second SubmitPlan: %v", err)
	}
	rej, err := b.RejectPlan(sub2.ID)
	if err != nil || rej.Status != PlanRejected {
		t.Fatalf("RejectPlan = %+v, %v", rej, err)
	}
	if !strings.Contains(SkillPrompt(), "bean mux dispatch") {
		t.Fatal("SkillPrompt missing bean mux dispatch guidance")
	}
}

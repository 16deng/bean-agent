package main

import (
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

// TestV2WorkflowPostgresSentinel proves the v2 workflow schema initializes on a
// real PostgreSQL instance and can create a plan.
func TestV2WorkflowPostgresSentinel(t *testing.T) {
	dsn := database(t)
	ctx := t.Context()
	s, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	base := strings.Repeat("a", 40)
	project, err := s.RegisterProject(ctx, "owner", domain.ProjectRegistration{
		ProjectID: "proj_sentinel", Name: "Sentinel", InitialCommit: base,
	})
	if err != nil || project.ID != "proj_sentinel" {
		t.Fatalf("register project: %+v (%v)", project, err)
	}
	spec := domain.WorkflowPlanSpec{
		Goal: "Sentinel workflow plan", BaseCommit: base, Acceptor: "owner",
		ChecksResolved: [][]string{{"go", "test", "./..."}},
		Issues: []domain.WorkflowIssueSpec{
			{IssueKey: "root", Title: "Prepare changes", Role: "developer", WritePaths: []string{"docs/sentinel.md"}},
		},
	}
	plan, err := s.DraftWorkflowPlan(ctx, "main", "proj_sentinel", spec)
	if err != nil || plan.ProjectID != "proj_sentinel" || plan.Revision != 1 || plan.Status != "draft" {
		t.Fatalf("draft workflow plan: %+v (%v)", plan, err)
	}
}

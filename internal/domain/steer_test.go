package domain

import (
	"strings"
	"testing"
	"time"
)

func validRunSteerFixture() RunSteer {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	return RunSteer{
		ID: 1, ProjectID: "project_steer", RunID: "run_" + strings.Repeat("a", 64),
		Attempt: 1, IssueID: "issue_1", Actor: "owner", Text: "please fix the test",
		Status: SteerStatusQueued, CreatedAt: now, UpdatedAt: now,
	}
}

func TestRunSteerValidation(t *testing.T) {
	good := validRunSteerFixture()
	if err := good.Validate(good.ProjectID); err != nil {
		t.Fatalf("valid steer rejected: %v", err)
	}
	delivered := time.Date(2026, 12, 24, 12, 1, 0, 0, time.UTC)
	written := good
	written.Status, written.DeliveredAt = SteerStatusWrittenToPTY, &delivered
	if err := written.Validate(good.ProjectID); err != nil {
		t.Fatalf("written steer rejected: %v", err)
	}
	fallback := good
	fallback.Status, fallback.FallbackReason = SteerStatusFallbackQueued, SteerFallbackLimitReached
	if err := fallback.Validate(good.ProjectID); err != nil {
		t.Fatalf("fallback steer rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*RunSteer)
	}{
		{"wrong project", func(s *RunSteer) { s.ProjectID = "project_other" }},
		{"worker actor", func(s *RunSteer) { s.Actor = "worker" }},
		{"blank text", func(s *RunSteer) { s.Text = "  \n" }},
		{"oversized text", func(s *RunSteer) { s.Text = strings.Repeat("x", MaxSteerTextBytes+1) }},
		{"control char", func(s *RunSteer) { s.Text = "hello\x00world" }},
		{"fallback without reason", func(s *RunSteer) { s.Status = SteerStatusFallbackQueued }},
		{"unknown fallback reason", func(s *RunSteer) {
			s.Status, s.FallbackReason = SteerStatusFallbackQueued, "unknown_reason"
		}},
		{"reason on queued", func(s *RunSteer) { s.FallbackReason = SteerFallbackAgentBlocked }},
		{"written without delivered_at", func(s *RunSteer) { s.Status = SteerStatusWrittenToPTY }},
		{"delivered_at on queued", func(s *RunSteer) { s.DeliveredAt = &delivered }},
		{"fallback with delivered_at", func(s *RunSteer) {
			s.Status, s.FallbackReason, s.DeliveredAt = SteerStatusFallbackQueued, SteerFallbackRunEnded, &delivered
		}},
		{"zero timestamp", func(s *RunSteer) { s.CreatedAt = time.Time{} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bad := good
			tc.mutate(&bad)
			if err := bad.Validate(good.ProjectID); err == nil {
				t.Fatal("invalid steer accepted")
			}
		})
	}
}

func TestSteerRequestsValidation(t *testing.T) {
	if err := (SteerCreateRequest{Text: "tighten the loop"}).Validate(); err != nil {
		t.Fatalf("valid create rejected: %v", err)
	}
	for _, bad := range []SteerCreateRequest{{Text: ""}, {Text: strings.Repeat("a", MaxSteerTextBytes+1)}, {Text: "bad\x07bell"}} {
		if bad.Validate() == nil {
			t.Fatalf("invalid create accepted: %+v", bad)
		}
	}
	if err := (SteerStateRequest{Status: SteerStatusWrittenToPTY}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (SteerStateRequest{Status: SteerStatusDeliveryUnknown}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (SteerStateRequest{Status: SteerStatusFallbackQueued, FallbackReason: SteerFallbackAttached}).Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []SteerStateRequest{
		{Status: SteerStatusQueued},
		{Status: SteerStatusWrittenToPTY, FallbackReason: SteerFallbackAttached},
		{Status: SteerStatusFallbackQueued},
		{Status: SteerStatusFallbackQueued, FallbackReason: SteerFallbackLimitReached},
		{Status: SteerStatusFallbackQueued, FallbackReason: "other"},
	} {
		if bad.Validate() == nil {
			t.Fatalf("invalid state report accepted: %+v", bad)
		}
	}
}

package workspace

import (
	"testing"

	"github.com/16deng/bean-agent/internal/adapter/codex"
)

func TestIssueDeliverySerializesTaskClaim(t *testing.T) {
	for _, order := range []string{"second task first", "delivery first", "runner recovery"} {
		t.Run(order, func(t *testing.T) {
			ctx := t.Context()
			repo, store := t.TempDir(), Store{Dir: t.TempDir()}
			if _, err := git(ctx, repo, nil, "init", "-q"); err != nil {
				t.Fatal(err)
			}
			root, err := repository(ctx, repo)
			if err != nil {
				t.Fatal(err)
			}
			common, err := commonGitDir(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			project, err := projectID(common, true)
			if err != nil {
				t.Fatal(err)
			}
			a, b := Ticket{ID: "a"}, Ticket{ID: "b"}
			issue := Issue{Number: 1, Digest: "approved", Phase: "working", Approved: true,
				Plan: Plan{Proposal: Proposal{Tickets: []Ticket{a, b}}, Config: Config{Parallelism: 2}},
				Runs: map[string]Run{"a": {Status: "running", Attempts: []Attempt{{Number: 1}}},
					"b": {Status: "blocked", Attempts: []Attempt{{Number: 1}}}}}
			if err := atomicJSON(store.Dir, store.statePath(), State{Version: 1, Repository: root, ProjectID: project, Issues: []Issue{issue}}); err != nil {
				t.Fatal(err)
			}
			box := issueInbox{store: store, job: job{issue: issue, ticket: a, attempt: 1}}
			if err := box.OpenTurn(ctx, "thread-a", "turn-a"); err != nil {
				t.Fatal(err)
			}
			if err := store.recordIssueMessage(ctx, issue.Number, "question", "message"); err != nil {
				t.Fatal(err)
			}
			if err := store.retry("b", "old attempt checked"); err != nil {
				t.Fatal(err)
			}
			claim := func(want int) {
				t.Helper()
				jobs, err := store.claim(ctx, 1)
				if err != nil || len(jobs) != want || (want == 1 && jobs[0].ticket.ID != "b") {
					t.Fatalf("claimed %+v, want %d jobs, %v", jobs, want, err)
				}
			}
			wantStatus := issueCheck
			if order == "second task first" {
				claim(1)
				wantStatus = issueRejected
			} else {
				input := box.TakeInput(ctx)
				if input.Text == "" {
					t.Fatal("the only running task could not take the message")
				}
				claim(0)
				if order == "runner recovery" {
					err = store.recover()
				} else {
					err = input.Finish(codex.InputUnconfirmed)
				}
				if err != nil {
					t.Fatal(err)
				}
				claim(1)
			}
			if box.TakeInput(ctx).Text != "" {
				t.Fatal("message became eligible for delivery again")
			}
			state, err := store.read()
			if err != nil {
				t.Fatal(err)
			}
			if got := state.Issues[0].Comments[0].Delivery.Status; got != wantStatus {
				t.Fatalf("delivery status %q, want %q", got, wantStatus)
			}
		})
	}
}

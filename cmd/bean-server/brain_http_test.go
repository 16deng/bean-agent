package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func brainHTTPFixtureSnapshot(body string) domain.BrainSnapshot {
	return domain.BrainSnapshot{
		SchemaVersion: 1,
		Cards: []domain.BrainCard{{
			ID: "pitfall-a", Title: "Explicit errors", Kind: "pitfall", Branch: "main",
			Files: []string{"internal/example.go"}, Revision: 1,
			UpdatedAt: time.Date(2026, 12, 23, 7, 0, 0, 0, time.UTC), Body: body,
		}},
	}
}

func TestBrainHTTPOwnershipAndOptimisticLock(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	const project = "proj_brain_http"
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{
		ProjectID: project, Name: "brain test", InitialCommit: strings.Repeat("a", 40),
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := owner.GetBrain(ctx, project); !errors.Is(err, domain.Missing) {
		t.Fatalf("GetBrain before create err = %v", err)
	}
	snapshot := brainHTTPFixtureSnapshot("Prefer explicit errors.")
	if _, err := main.PutBrain(ctx, project, 0, "fixture-slug", snapshot); !errors.Is(err, domain.Denied) {
		t.Fatalf("main PutBrain err = %v", err)
	}
	created, err := owner.PutBrain(ctx, project, 0, "fixture-slug", snapshot)
	if err != nil || created.Revision != 1 || created.ProjectID != project || created.ProjectSlug != "fixture-slug" ||
		created.Payload.Cards[0].Body != "Prefer explicit errors." {
		t.Fatalf("created brain = %+v err=%v", created, err)
	}
	got, err := owner.GetBrain(ctx, project)
	if err != nil || got.Revision != 1 || got.Payload.Cards[0].ID != "pitfall-a" {
		t.Fatalf("GetBrain = %+v err=%v", got, err)
	}

	next := brainHTTPFixtureSnapshot("Prefer explicit errors and retries.")
	updated, err := owner.PutBrain(ctx, project, 1, "fixture-slug", next)
	if err != nil || updated.Revision != 2 || updated.Payload.Cards[0].Body != "Prefer explicit errors and retries." {
		t.Fatalf("updated brain = %+v err=%v", updated, err)
	}

	// Stale If-Match returns 409 with the current remote snapshot, untouched.
	_, err = owner.PutBrain(ctx, project, 1, "fixture-slug", brainHTTPFixtureSnapshot("stale overwrite"))
	var conflict *domain.BrainSyncConflict
	if !errors.As(err, &conflict) || !errors.Is(err, domain.Stale) || conflict.Current.Revision != 2 ||
		conflict.Current.Payload.Cards[0].Body != "Prefer explicit errors and retries." {
		t.Fatalf("stale PutBrain conflict = %#v err=%v", conflict, err)
	}
	after, err := owner.GetBrain(ctx, project)
	if err != nil || after.Revision != 2 || after.Payload.Cards[0].Body != "Prefer explicit errors and retries." {
		t.Fatalf("stale put changed remote: %+v err=%v", after, err)
	}

	// Creating against an existing project is also a conflict carrying current.
	_, err = owner.PutBrain(ctx, project, 0, "fixture-slug", snapshot)
	if !errors.As(err, &conflict) || conflict.Current.Revision != 2 {
		t.Fatalf("create-conflict = %#v err=%v", conflict, err)
	}

	// Missing If-Match and unknown fields are rejected before touching data.
	for name, request := range map[string]func() (*http.Request, error){
		"missing if-match": func() (*http.Request, error) {
			body, _ := json.Marshal(domain.BrainSyncWrite{ProjectSlug: "fixture-slug", Payload: snapshot})
			return http.NewRequest(http.MethodPut, "http://"+f.addr+"/v2/projects/"+project+"/brain", bytes.NewReader(body))
		},
		"unknown body field": func() (*http.Request, error) {
			body, _ := json.Marshal(map[string]any{"project_slug": "fixture-slug", "payload": snapshot, "extra": true})
			req, err := http.NewRequest(http.MethodPut, "http://"+f.addr+"/v2/projects/"+project+"/brain", bytes.NewReader(body))
			if req != nil {
				req.Header.Set("If-Match", "2")
			}
			return req, err
		},
		"bad if-match": func() (*http.Request, error) {
			body, _ := json.Marshal(domain.BrainSyncWrite{ProjectSlug: "fixture-slug", Payload: snapshot})
			req, err := http.NewRequest(http.MethodPut, "http://"+f.addr+"/v2/projects/"+project+"/brain", bytes.NewReader(body))
			if req != nil {
				req.Header.Set("If-Match", "2,3")
			}
			return req, err
		},
	} {
		req, err := request()
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+f.owner)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s request: %v", name, err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400", name, res.StatusCode)
		}
	}

	// Quoted If-Match ETag form is accepted.
	req, err := http.NewRequest(http.MethodPut, "http://"+f.addr+"/v2/projects/"+project+"/brain",
		bytes.NewReader(mustBrainWriteJSON(t, snapshot)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.owner)
	req.Header.Set("If-Match", `"2"`)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("quoted If-Match status = %d", res.StatusCode)
	}

	if _, err := owner.GetBrain(ctx, "proj_missing_brain"); !errors.Is(err, domain.Missing) {
		t.Fatalf("missing project GetBrain err = %v", err)
	}
}

func mustBrainWriteJSON(t *testing.T, snapshot domain.BrainSnapshot) []byte {
	t.Helper()
	raw, err := json.Marshal(domain.BrainSyncWrite{ProjectSlug: "fixture-slug", Payload: snapshot})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

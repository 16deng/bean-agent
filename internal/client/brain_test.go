package client

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func brainTestView(project, slug string, rev int) domain.BrainSyncView {
	return domain.BrainSyncView{
		ProjectID: project, ProjectSlug: slug, Revision: rev,
		UpdatedAt: time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC),
		Payload: domain.BrainSnapshot{SchemaVersion: 1, Cards: []domain.BrainCard{{
			ID: "pitfall-a", Title: "Explicit errors", Kind: "pitfall", Revision: 1,
			UpdatedAt: time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC), Body: "Return typed faults.",
		}}},
	}
}

func TestGetBrainStrictDecodeAndMissing(t *testing.T) {
	const project = "fixture-project"
	view := brainTestView(project, "fixture-slug", 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v2/projects/"+project+"/brain" || r.Header.Get("Authorization") != "Bearer owner-token" {
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(view)
	}))
	defer server.Close()
	c := Client{Addr: strings.TrimPrefix(server.URL, "http://"), Token: "owner-token"}
	got, err := c.GetBrain(t.Context(), project)
	if err != nil || got.Revision != 2 || len(got.Payload.Cards) != 1 || got.Payload.Cards[0].ID != "pitfall-a" {
		t.Fatalf("GetBrain = %+v err=%v", got, err)
	}

	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(io.NopCloser(strings.NewReader(`{"project_id":"fixture-project","project_slug":"fixture-slug","revision":2,"updated_at":"2026-12-23T02:00:00Z","payload":{"schema_version":1,"cards":[]},"extra":1}`))).Decode(&body)
		_ = json.NewEncoder(w).Encode(body)
	})
	if _, err := c.GetBrain(t.Context(), project); err == nil {
		t.Fatal("extra field in brain view accepted")
	}
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"not_found"}`, http.StatusNotFound)
	})
	if _, err := c.GetBrain(t.Context(), project); !errors.Is(err, domain.Missing) {
		t.Fatalf("missing brain err = %v", err)
	}
	if _, err := c.GetBrain(t.Context(), "../bad"); !errors.Is(err, domain.Invalid) {
		t.Fatalf("invalid project err = %v", err)
	}
}

func TestPutBrainIfMatchAndConflict(t *testing.T) {
	const project = "fixture-project"
	view := brainTestView(project, "fixture-slug", 3)
	var gotMethod, gotIfMatch, gotAuth string
	var gotBody domain.BrainSyncWrite
	status := http.StatusOK
	var reply any = view
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotIfMatch = r.Header.Get("If-Match")
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(reply)
	}))
	defer server.Close()
	c := Client{Addr: strings.TrimPrefix(server.URL, "http://"), Token: "owner-token"}
	snapshot := brainTestView(project, "", 1).Payload
	got, err := c.PutBrain(t.Context(), project, 2, "fixture-slug", snapshot)
	if err != nil || got.Revision != 3 || gotMethod != http.MethodPut || gotIfMatch != "2" || gotAuth != "Bearer owner-token" ||
		gotBody.ProjectSlug != "fixture-slug" || len(gotBody.Payload.Cards) != 1 {
		t.Fatalf("PutBrain = %+v err=%v method=%s ifmatch=%q body=%+v", got, err, gotMethod, gotIfMatch, gotBody)
	}

	current := brainTestView(project, "fixture-slug", 4)
	status = http.StatusConflict
	reply = map[string]any{"error": domain.Stale, "current": current}
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotIfMatch = r.Header.Get("If-Match")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(reply)
	})
	_, err = c.PutBrain(t.Context(), project, 3, "fixture-slug", snapshot)
	var conflict *domain.BrainSyncConflict
	if !errors.As(err, &conflict) || !errors.Is(err, domain.Stale) || conflict.Current.Revision != 4 || gotIfMatch != "3" {
		t.Fatalf("conflict = %#v err=%v ifmatch=%q", conflict, err, gotIfMatch)
	}

	// Malformed conflict payloads are rejected, not partially trusted.
	for _, bad := range []string{
		`{"error":"stale_revision"}`,
		`{"error":"stale_revision","current":{"project_id":"fixture-project"},"extra":1}`,
	} {
		server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(bad))
		})
		if _, err := c.PutBrain(t.Context(), project, 3, "fixture-slug", snapshot); err == nil || errors.As(err, &conflict) {
			t.Fatalf("malformed conflict %q accepted: %v", bad, err)
		}
	}

	if _, err := c.PutBrain(t.Context(), project, -1, "fixture-slug", snapshot); !errors.Is(err, domain.Invalid) {
		t.Fatalf("negative expected revision err = %v", err)
	}
	if _, err := c.PutBrain(t.Context(), project, 0, "fixture-slug", domain.BrainSnapshot{SchemaVersion: 1}); !errors.Is(err, domain.Invalid) {
		t.Fatalf("nil cards err = %v", err)
	}
	if _, err := c.PutBrain(t.Context(), project, 0, "bad slug", snapshot); !errors.Is(err, domain.Invalid) {
		t.Fatalf("bad slug err = %v", err)
	}
}

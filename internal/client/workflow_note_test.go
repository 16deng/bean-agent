package client

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestPublishWorkflowNote(t *testing.T) {
	const path = "/v2/projects/demo_1/notes/guide"
	content := []byte("# Example\n")
	expected := 2
	hash := domain.Hash(content)
	save := domain.ProjectMarkdownSave{Expected: &expected, Digest: hash, Content: content}
	valid := domain.ProjectMarkdownReceipt{Alias: "guide", Version: 3, Digest: hash}
	reply := workflowNoteJSON(t, valid)
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"saved", http.StatusOK, reply, nil},
		{"different alias", http.StatusOK, strings.Replace(reply, "guide", "other", 1), invalidReply},
		{"different version", http.StatusOK, strings.Replace(reply, `"version":3`, `"version":2`, 1), invalidReply},
		{"different hash", http.StatusOK, strings.Replace(reply, hash, domain.Hash([]byte("other")), 1), invalidReply},
		{"unexpected content", http.StatusOK, strings.TrimSuffix(reply, "}") + `,"content":"body"}`, invalidReply},
		{"duplicate field", http.StatusOK, `{"alias":"guide",` + reply[1:], invalidReply},
		{"wrong success status", http.StatusCreated, reply, invalidReply},
		{"stale version", http.StatusConflict, `{"error":"stale_revision"}`, domain.Stale},
		{"forbidden", http.StatusForbidden, `{"error":"scope_denied"}`, domain.Denied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := workflowNoteClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != http.MethodPut || r.URL.RequestURI() != path || r.Header.Get("Authorization") != "Bearer synthetic" {
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
				}
				raw, err := io.ReadAll(r.Body)
				var request domain.ProjectMarkdownSave
				if err != nil || !exactFields(raw, map[string]any{"expected_version": &request.Expected, "sha256": &request.Digest, "content": &request.Content}) || !reflect.DeepEqual(request, save) {
					t.Fatalf("unexpected request body: %s (%v)", raw, err)
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			got, err := c.PublishWorkflowNote(t.Context(), "demo_1", "guide", save)
			want := valid
			if tc.want != nil {
				want = domain.ProjectMarkdownReceipt{}
			}
			if got != want || err != tc.want || calls != 1 {
				t.Fatalf("publish = (%+v, %v), calls = %d", got, err, calls)
			}
		})
	}
}

func TestSearchWorkflowNotes(t *testing.T) {
	hash := domain.Hash([]byte("# Example\n"))
	entries := make([]domain.ProjectMarkdownReceipt, domain.ProjectMarkdownPageSize)
	for i := range entries {
		entries[i] = domain.ProjectMarkdownReceipt{Alias: fmt.Sprintf("guide-%02d", i+1), Version: i + 1, Digest: hash}
	}
	cursor := entries[len(entries)-1].Alias
	const query = "UI & 版本 + ?"
	q := domain.ProjectMarkdownSearch{Query: query, After: "guide-00"}
	page := domain.ProjectMarkdownIndex{Entries: entries, NextAfter: cursor}
	for _, tc := range []struct {
		name string
		body string
		want *domain.ProjectMarkdownIndex
	}{
		{"continued", workflowNoteJSON(t, page), &page},
		{"final full page", workflowNoteJSON(t, domain.ProjectMarkdownIndex{Entries: entries}), &domain.ProjectMarkdownIndex{Entries: entries}},
		{"empty page", `{"entries":[]}`, &domain.ProjectMarkdownIndex{Entries: []domain.ProjectMarkdownReceipt{}}},
		{"missing entries", `{}`, nil},
		{"null entries", `{"entries":null}`, nil},
		{"null cursor", `{"entries":[],"next_after":null}`, nil},
		{"duplicate alias", workflowNoteJSON(t, domain.ProjectMarkdownIndex{Entries: []domain.ProjectMarkdownReceipt{entries[0], entries[0]}}), nil},
		{"out of order", workflowNoteJSON(t, domain.ProjectMarkdownIndex{Entries: []domain.ProjectMarkdownReceipt{entries[1], entries[0]}}), nil},
		{"before cursor", workflowNoteJSON(t, domain.ProjectMarkdownIndex{Entries: []domain.ProjectMarkdownReceipt{{Alias: q.After, Version: 1, Digest: hash}}}), nil},
		{"invalid digest", workflowNoteJSON(t, domain.ProjectMarkdownIndex{Entries: []domain.ProjectMarkdownReceipt{{Alias: "guide-01", Version: 1, Digest: "bad"}}}), nil},
		{"oversized page", workflowNoteJSON(t, domain.ProjectMarkdownIndex{Entries: append(entries, domain.ProjectMarkdownReceipt{Alias: "more", Version: 1, Digest: hash})}), nil},
		{"short page with cursor", workflowNoteJSON(t, domain.ProjectMarkdownIndex{Entries: entries[:1], NextAfter: entries[0].Alias}), nil},
		{"wrong cursor", workflowNoteJSON(t, domain.ProjectMarkdownIndex{Entries: entries, NextAfter: "guide-99"}), nil},
		{"unexpected body", fmt.Sprintf(`{"entries":[{"alias":"guide-01","version":1,"sha256":%q,"content":"body"}]}`, hash), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := workflowNoteClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v2/projects/demo_1/notes" ||
					len(r.URL.Query()) != 2 || r.URL.Query().Get("query") != query || r.URL.Query().Get("after") != q.After {
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
				}
				fmt.Fprint(w, tc.body)
			})
			got, err := c.SearchWorkflowNotes(t.Context(), "demo_1", q)
			if tc.want == nil {
				if err != invalidReply || got.Entries != nil || got.NextAfter != "" {
					t.Fatalf("search returned an invalid page: %+v, %v", got, err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, *tc.want) {
				t.Fatalf("search = (%+v, %v), want %+v", got, err, *tc.want)
			}
		})
	}
}

func TestWorkflowNoteBindsContent(t *testing.T) {
	content := []byte("test")
	hash := domain.Hash(content)
	note := domain.ProjectMarkdown{ProjectMarkdownReceipt: domain.ProjectMarkdownReceipt{Alias: "guide", Version: 3, Digest: hash}, Content: content}
	reply := workflowNoteJSON(t, note)
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"exact version", http.StatusOK, reply, nil},
		{"wrong alias", http.StatusOK, strings.Replace(reply, "guide", "other", 1), invalidReply},
		{"wrong version", http.StatusOK, strings.Replace(reply, `"version":3`, `"version":4`, 1), invalidReply},
		{"changed bytes", http.StatusOK, strings.Replace(reply, `"dGVzdA=="`, `"YmFk"`, 1), invalidReply},
		{"noncanonical bytes", http.StatusOK, strings.Replace(reply, `"dGVzdA=="`, `"dGVzdB=="`, 1), invalidReply},
		{"byte array", http.StatusOK, strings.Replace(reply, `"dGVzdA=="`, `[116,101,115,116]`, 1), invalidReply},
		{"missing content", http.StatusOK, workflowNoteJSON(t, note.ProjectMarkdownReceipt), invalidReply},
		{"forbidden", http.StatusForbidden, `{"error":"scope_denied"}`, domain.Denied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := workflowNoteClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/v2/projects/demo_1/notes/guide/versions/3" {
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			got, err := c.WorkflowNote(t.Context(), "demo_1", "guide", 3)
			want := note
			if tc.want != nil {
				want = domain.ProjectMarkdown{}
			}
			if err != tc.want || !reflect.DeepEqual(got, want) {
				t.Fatalf("read = (%+v, %v)", got, err)
			}
		})
	}
}

func TestWorkflowNoteRejectsInvalidInputsBeforeHTTP(t *testing.T) {
	c := workflowNoteClient(t, func(_ http.ResponseWriter, r *http.Request) {
		t.Fatalf("invalid input reached HTTP: %s %s", r.Method, r.URL)
	})
	first, max := 0, domain.MaxProjectMarkdownVersion
	content := []byte("example")
	valid := domain.ProjectMarkdownSave{Expected: &first, Digest: domain.Hash(content), Content: content}
	for _, tc := range []struct {
		project string
		alias   string
		save    domain.ProjectMarkdownSave
	}{
		{"bad/project", "guide", valid},
		{"demo_1", "guide/other", valid},
		{"demo_1", "guide", domain.ProjectMarkdownSave{Digest: valid.Digest, Content: content}},
		{"demo_1", "guide", domain.ProjectMarkdownSave{Expected: &max, Digest: valid.Digest, Content: content}},
		{"demo_1", "guide", domain.ProjectMarkdownSave{Expected: &first, Digest: valid.Digest, Content: []byte("different")}},
		{"demo_1", "guide", domain.ProjectMarkdownSave{Expected: &first, Digest: domain.Hash([]byte("bad\x00text")), Content: []byte("bad\x00text")}},
	} {
		if _, err := c.PublishWorkflowNote(t.Context(), tc.project, tc.alias, tc.save); err != domain.Invalid {
			t.Fatalf("publish validation = %v", err)
		}
	}
	for _, q := range []domain.ProjectMarkdownSearch{{After: "../guide"}, {Query: "note\n"}, {Query: strings.Repeat("x", domain.MaxProjectMarkdownQueryBytes+1)}} {
		if _, err := c.SearchWorkflowNotes(t.Context(), "demo_1", q); err != domain.Invalid {
			t.Fatalf("search validation = %v", err)
		}
	}
	if _, err := c.WorkflowNote(t.Context(), "demo_1", "guide", 0); err != domain.Invalid {
		t.Fatalf("version validation = %v", err)
	}
	if _, err := c.WorkflowNoteQBaseSource(t.Context(), "demo_1", "guide", 0); err != domain.Invalid {
		t.Fatalf("qbase source version validation = %v", err)
	}
	badImport := domain.WorkflowQBaseNoteImport{
		ProjectMarkdownSave: valid,
		Source: domain.QBaseFileSource{
			Kind:         domain.QBaseFileSourceKind,
			RelPath:      "works/private.md",
			SourceSHA256: valid.Digest,
		},
	}
	if _, err := c.ImportWorkflowQBaseNote(t.Context(), "demo_1", "guide", badImport); err != domain.Invalid {
		t.Fatalf("qbase import validation = %v", err)
	}
}

func TestImportAndReadWorkflowQBaseNote(t *testing.T) {
	content := []byte("# Imported Rule\n\nSummary.\n")
	expected := 0
	hash := domain.Hash(content)
	rng := domain.QBaseByteRange{10, 10 + len(content)}
	fullHash := domain.Hash([]byte("full-file-content"))
	req := domain.WorkflowQBaseNoteImport{
		ProjectMarkdownSave: domain.ProjectMarkdownSave{Expected: &expected, Digest: hash, Content: content},
		Source: domain.QBaseFileSource{
			Kind:         domain.QBaseFileSourceKind,
			VaultName:    "my-qbase",
			RelPath:      "wiki/rule.md",
			SourceSHA256: fullHash,
			RangeBytes:   &rng,
		},
	}
	wantOrigin := domain.WorkflowNoteQBaseOrigin{
		ProjectMarkdownReceipt: domain.ProjectMarkdownReceipt{Alias: "rule", Version: 1, Digest: hash},
		Source:                 req.Source,
	}
	reply := workflowNoteJSON(t, wantOrigin)

	c := workflowNoteClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.RequestURI() == "/v2/projects/demo_1/notes/rule/qbase-import":
			fmt.Fprint(w, reply)
		case r.Method == http.MethodGet && r.URL.RequestURI() == "/v2/projects/demo_1/notes/rule/versions/1/qbase-source":
			fmt.Fprint(w, reply)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
		}
	})

	got, err := c.ImportWorkflowQBaseNote(t.Context(), "demo_1", "rule", req)
	if err != nil || !reflect.DeepEqual(got, wantOrigin) {
		t.Fatalf("ImportWorkflowQBaseNote = (%+v, %v), want %+v", got, err, wantOrigin)
	}
	gotSrc, err := c.WorkflowNoteQBaseSource(t.Context(), "demo_1", "rule", 1)
	if err != nil || !reflect.DeepEqual(gotSrc, wantOrigin) {
		t.Fatalf("WorkflowNoteQBaseSource = (%+v, %v), want %+v", gotSrc, err, wantOrigin)
	}

	// Reject malformed server replies (wrong range arity, extra fields, mismatched source).
	for _, tc := range []struct {
		name string
		body string
	}{
		{"three_element_range", strings.Replace(reply, `[10,36]`, `[10,36,99]`, 1)},
		{"extra_source_field", strings.Replace(reply, `"kind":"qbase_file"`, `"kind":"qbase_file","host":"/etc"`, 1)},
		{"mismatched_rel_path", strings.Replace(reply, `"wiki/rule.md"`, `"wiki/other.md"`, 1)},
		{"empty_vault_name", strings.Replace(reply, `"my-qbase"`, `""`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badClient := workflowNoteClient(t, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, tc.body)
			})
			if _, err := badClient.ImportWorkflowQBaseNote(t.Context(), "demo_1", "rule", req); err != invalidReply {
				t.Fatalf("%s: err = %v, want invalidReply", tc.name, err)
			}
		})
	}
}

type workflowNoteTransport http.HandlerFunc

func (f workflowNoteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	w := httptest.NewRecorder()
	f(w, r)
	return w.Result(), nil
}

func workflowNoteClient(t *testing.T, handler http.HandlerFunc) Client {
	t.Helper()
	previous := httpClient
	stub := *previous
	stub.Transport = workflowNoteTransport(handler)
	httpClient = &stub
	t.Cleanup(func() { httpClient = previous })
	return Client{Addr: "workflow-note.test", Token: "synthetic"}
}

func workflowNoteJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

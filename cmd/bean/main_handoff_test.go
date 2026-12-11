//go:build linux || darwin

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func TestMainHandoffReadDigest(t *testing.T) {
	maxToken := strings.Repeat("x", 1024)
	minToken := strings.Repeat("x", 32)
	for _, tc := range []struct {
		name, input, token string
	}{
		{"exact limit without newline", maxToken, maxToken},
		{"exact limit with LF", maxToken + "\n", maxToken},
		{"exact limit with CRLF", maxToken + "\r\n", maxToken},
		{"extra byte after max CRLF", maxToken + "\r\nx", ""},
		{"extra newline after max CRLF", maxToken + "\r\n\n", ""},
		{"extra byte after max LF", maxToken + "\nx", ""},
		{"second line below limit", minToken + "\r\nnext\n", ""},
		{"bare CR", minToken + "\r", ""},
		{"NUL", minToken + "\x00", ""},
		{"trailing space", minToken + " ", ""},
		{"leading tab", "\t" + minToken, ""},
		{"overlong token", maxToken + "x", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readHandoffDigest(strings.NewReader(tc.input))
			if tc.token == "" {
				if err != domain.Invalid || got != "" {
					t.Fatal("expected invalid input and no digest", err)
				}
				return
			}
			if err != nil || got != domain.Hash([]byte(tc.token)) {
				t.Fatal("expected digest of the token only", err)
			}
		})
	}
}

func TestMainHandoffCLI(t *testing.T) {
	f := titleProject(t)
	h := plan(t, f, true)
	original := f.call(f.main, "", "delegate", "1", h, "--key", "first")
	before := f.call(f.main, "", "main")
	if before["epoch"] != 1.0 || before["name"] != "main" || before["thread_id"] != domain.Thread {
		t.Fatal(before)
	}
	second := rand.Text() + rand.Text()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	handoff := func(token string, epoch, name, newToken string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), exe, "handoff", epoch, name)
		cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + token}
		cmd.Stdin = strings.NewReader(newToken + "\n")
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatal("handoff failed", e)
		}
		if bytes.Contains(out, []byte(newToken)) || bytes.Contains(out, []byte(domain.Hash([]byte(newToken)))) {
			t.Fatal("credential in receipt")
		}
		return out
	}
	o := client.Client{Addr: f.addr, Token: f.owner}
	endpoint := "/v1/threads/ledger/main"
	req := func(epoch int, name, token string) domain.MainHandoff {
		return domain.MainHandoff{ExpectedEpoch: epoch, Name: name, Digest: domain.Hash([]byte(token))}
	}
	if _, err = (client.Client{Addr: f.addr, Token: f.main}).Call(t.Context(), "POST", endpoint, req(1, "second", second)); err != domain.Denied {
		t.Fatal(err)
	}
	for _, reserved := range []string{f.owner, f.worker, f.main} {
		if _, err = o.Call(t.Context(), "POST", endpoint, req(1, "second", reserved)); err != domain.Invalid {
			t.Fatal("expected invalid for a configured credential", err)
		}
	}
	one := handoff(f.owner, "1", "second", second)
	two := handoff(f.owner, "1", "second", second)
	var record domain.Coordinator
	if err = json.Unmarshal(one, &record); err != nil || record.Epoch != 2 || record.Name != "second" || record.Thread != domain.Thread || !bytes.Equal(one, two) {
		t.Fatal(record, err)
	}
	if _, err = o.Call(t.Context(), "POST", endpoint, req(1, "other", rand.Text()+rand.Text())); err != domain.Stale {
		t.Fatal(err)
	}
	f.call(f.main, "unauthenticated", "comment", "retired")
	f.call(f.main, "unauthenticated", "delegate", "1", h, "--key", "first")
	f.call(f.main, "unauthenticated", "draft", "retired", "main")
	f.call(f.worker, "", "fixture-worker", "1")
	f.stop()
	f.start()
	o.Addr = f.addr
	f.call(f.main, "unauthenticated", "main")
	view := f.call(second, "", "delivery", "1")
	sign := f.call(second, "", "accept", "1", expectedHash)
	if view["issue_id"] != original["issue_id"] || sign["accepted_sha256"] != expectedHash || f.call(second, "", "status")["run_count"] != 1.0 {
		t.Fatal(view, sign)
	}
	if _, err = (client.Client{Addr: f.addr, Token: f.owner}).Call(t.Context(), "POST", endpoint, req(2, "old", f.main)); err == nil {
		t.Fatal("retired bootstrap accepted")
	}
	third := rand.Text() + rand.Text()
	handoff(f.owner, "2", "third", third)
	if replay := handoff(f.owner, "1", "second", second); !bytes.Equal(one, replay) {
		t.Fatal("historical replay did not return the original receipt")
	}
	if _, err = o.Call(t.Context(), "POST", endpoint, req(1, "other", second)); err != domain.Stale {
		t.Fatal("historical request with a different name should be stale", err)
	}
	if _, err = o.Call(t.Context(), "POST", endpoint, req(1, "second", third)); err != domain.Stale {
		t.Fatal("historical request with a different digest should be stale", err)
	}
	if _, err = (client.Client{Addr: f.addr, Token: third}).Call(t.Context(), "POST", endpoint, req(1, "second", second)); err != domain.Denied {
		t.Fatal("historical replay should require the owner role", err)
	}
	if _, err = o.Call(t.Context(), "POST", endpoint, req(3, "old", second)); err != domain.Invalid {
		t.Fatal("retired second credential should be invalid for a fresh transition", err)
	}
	if current := f.call(third, "", "main"); current["epoch"] != 3.0 || current["name"] != "third" {
		t.Fatal("historical replay changed the active term", current)
	}
	f.call(second, "unauthenticated", "main")

	// Restart on the same database with the retired second token configured as main.
	f.stop()
	bootstrap := f.main
	f.main = second
	f.start()
	o.Addr = f.addr
	if replay := handoff(f.owner, "1", "second", second); !bytes.Equal(one, replay) {
		t.Fatal("replay after configuration rotation did not return the original receipt")
	}
	if _, err = o.Call(t.Context(), "POST", endpoint, req(3, "collision", second)); err != domain.Invalid {
		t.Fatal("fresh handoff accepted the configured main credential or returned the wrong fault")
	}
	if current := f.call(third, "", "main"); current["epoch"] != 3.0 || current["name"] != "third" {
		t.Fatal("configuration rotation changed the active term")
	}
	f.call(second, "unauthenticated", "main")
	f.call(bootstrap, "unauthenticated", "main")

	// Keep the same database, but restore bootstrap so it cannot mask the
	// owner and worker collision cases.
	owner, worker := f.owner, f.worker
	for _, role := range []string{"owner", "worker"} {
		f.stop()
		f.main, f.owner, f.worker = bootstrap, owner, worker
		if role == "owner" {
			f.owner = second
		} else {
			f.worker = second
		}
		f.start()
		if replay := handoff(f.owner, "1", "second", second); !bytes.Equal(one, replay) {
			t.Fatalf("replay with the historical credential configured as %s did not return the original receipt", role)
		}
		authorized := client.Client{Addr: f.addr, Token: f.owner}
		if _, err = authorized.Call(t.Context(), "POST", endpoint, req(3, "collision", second)); err != domain.Invalid {
			t.Fatalf("fresh handoff with the configured %s credential: want invalid, got %v", role, err)
		}
		// With no exact receipt, the configured collision takes precedence over a stale epoch.
		if _, err = authorized.Call(t.Context(), "POST", endpoint, req(1, "collision", second)); err != domain.Invalid {
			t.Fatalf("non-exact handoff with the configured %s credential: want invalid, got %v", role, err)
		}
		if current := f.call(third, "", "main"); current["epoch"] != 3.0 || current["name"] != "third" {
			t.Fatalf("%s configuration rotation changed the active term: %v", role, current)
		}
	}

	// This request was authenticated while second was current. Check the write transaction fence independently of HTTP routing.
	st, err := postgres.Open(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	stale := postgres.WithMainCredential(t.Context(), domain.Hash([]byte(second)), domain.Hash([]byte(bootstrap)))
	if err = st.Comment(stale, "main", "stale in-flight request"); err != domain.Denied {
		t.Fatal(err)
	}
	if _, err = st.RequestRun(stale, domain.Selection{Revision: 1, Digest: h}, "main", nil, "first"); err != domain.Denied {
		t.Fatal(err)
	}
	if _, err = st.Accept(stale, 1, expectedHash, "main", nil); err != domain.Denied {
		t.Fatal(err)
	}
	if _, err = st.Draft(stale, "main", domain.DraftInput{Spec: domain.Spec{Path: domain.Report, Operation: domain.FirstLine, Title: "stale", Acceptor: "main"}}); err != domain.Denied {
		t.Fatal(err)
	}
	var changes int
	if err = st.Pool.QueryRow(t.Context(), "SELECT COUNT(*) FROM bean_events WHERE kind='main_changed'").Scan(&changes); err != nil || changes != 2 {
		t.Fatal(changes, err)
	}
	t.Logf("same Issue %v Run 1; two handoff events, one signed delivery %s", view["issue_id"], expectedHash)
}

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
		if _, err = o.Call(t.Context(), "POST", endpoint, req(1, "second", reserved)); err == nil {
			t.Fatal("accepted reserved credential")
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
	if _, err = (client.Client{Addr: f.addr, Token: f.owner}).Call(t.Context(), "POST", endpoint, req(3, "old", second)); err == nil {
		t.Fatal("retired second accepted")
	}
	// This request was authenticated while second was current. Check the write transaction fence independently of HTTP routing.
	st, err := postgres.Open(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	stale := postgres.WithMainCredential(t.Context(), domain.Hash([]byte(second)), domain.Hash([]byte(f.main)))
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

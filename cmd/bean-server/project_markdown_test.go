//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func TestProjectMarkdownInput(t *testing.T) {
	for _, b := range [][]byte{nil, []byte("\r\n　\t"), {0xff}, bytes.Repeat([]byte("x"), 8193)} {
		var out bytes.Buffer
		err := projectMarkdown(t.Context(), client.Client{}, []string{"save", "notes", "0"}, bytes.NewReader(b), &out)
		if err == nil || !strings.Contains(err.Error(), "nonblank UTF-8") || out.Len() != 0 {
			t.Fatal("invalid stdin was not rejected locally", err)
		}
	}
}

func TestProjectMarkdownPostgres(t *testing.T) {
	a, b := titleProject(t), titleProject(t)
	const path = "/v1/threads/ledger/project-markdown/notes"
	old := []byte("# 初版\r\n\r\nCafe\u0301\r\n")
	newBody := []byte("# 次版\r\n雪")
	other := []byte("# Other project\n")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cli := func(f *fixture, token string, body []byte, args ...string) ([]byte, string, error) {
		prog, err := os.Executable()
		if err != nil {
			return nil, "", err
		}
		cmd := exec.CommandContext(ctx, prog, append([]string{"knowledge"}, args...)...)
		cmd.Dir = f.root
		cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + token}
		cmd.Stdin = bytes.NewReader(body)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		return out, stderr.String(), err
	}
	type result struct {
		out    []byte
		stderr string
		err    error
	}
	checkReceipt := func(out []byte, version int, body []byte) {
		t.Helper()
		var got domain.ProjectMarkdownReceipt
		var fields map[string]json.RawMessage
		want := domain.ProjectMarkdownReceipt{Alias: "notes", Version: version, Digest: domain.Hash(body)}
		if json.Unmarshal(out, &got) != nil || json.Unmarshal(out, &fields) != nil || len(fields) != 3 || got != want {
			t.Fatalf("bad receipt for version %d: %s", version, out)
		}
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			out, stderr, err := cli(a, a.owner, old, "save", "notes", "0")
			results <- result{out, stderr, err}
		}()
	}
	close(start)
	wins, stale := 0, 0
	for range 2 {
		r := <-results
		if r.err == nil {
			wins++
			checkReceipt(r.out, 1, old)
		} else if len(r.out) == 0 && strings.Contains(r.stderr, string(domain.Stale)) {
			stale++
		} else {
			t.Fatalf("unexpected concurrent save: %v %s", r.err, r.stderr)
		}
	}
	if wins != 1 || stale != 1 {
		t.Fatalf("want one commit and one stale response, got %d and %d", wins, stale)
	}
	save := func(f *fixture, expected int, body []byte) {
		t.Helper()
		out, stderr, err := cli(f, f.owner, body, "save", "notes", strconv.Itoa(expected))
		if err != nil {
			t.Fatalf("save: %v %s", err, stderr)
		}
		checkReceipt(out, expected+1, body)
	}
	save(a, 1, newBody)
	save(b, 0, other)
	checkRead := func(f *fixture, version int, body []byte) {
		t.Helper()
		out, stderr, err := cli(f, f.owner, nil, "read", "notes", strconv.Itoa(version), domain.Hash(body))
		if err != nil || !bytes.Equal(out, body) {
			t.Fatalf("version %d did not round-trip: %v %s", version, err, stderr)
		}
	}
	for _, f := range []*fixture{a, b} {
		f.stop()
		f.start()
	}
	checkRead(a, 1, old)
	checkRead(a, 2, newBody)
	checkRead(b, 1, other)
	call := func(f *fixture, token, method, url string, req any, want error) {
		t.Helper()
		c := client.Client{Addr: f.addr, Token: token}
		if _, err := c.Call(ctx, method, url, req); !errors.Is(err, want) {
			t.Fatalf("%s %s: want %v, got %v", method, url, want, err)
		}
	}
	selection := path + "/1/" + domain.Hash(old)
	expected := 2
	req := domain.ProjectMarkdownSave{Expected: &expected, Digest: domain.Hash(newBody), Content: newBody}
	for _, token := range []string{a.main, a.worker} {
		call(a, token, "GET", selection, nil, domain.Denied)
		call(a, token, "POST", path, req, domain.Denied)
	}
	call(b, b.owner, "GET", selection, nil, domain.Missing)
	call(a, a.owner, "GET", path+"/3/"+domain.Hash(old), nil, domain.Missing)
	call(a, a.owner, "GET", path+"/1/"+domain.Hash(newBody), nil, domain.Missing)
	call(a, a.owner, "GET", path+"/2147483648/"+domain.Hash(old), nil, domain.Invalid)
	bad := req
	bad.Digest = domain.Hash(old)
	call(a, a.owner, "POST", path, bad, domain.Invalid)
	unbound := setup(t)
	call(unbound, unbound.owner, "GET", selection, nil, domain.Unavailable)
	call(unbound, unbound.owner, "POST", path, req, domain.Unavailable)

	db, err := postgres.Open(ctx, a.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	foreign, err := project.Open(b.root)
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	if err := db.Bind(ctx, foreign); !errors.Is(err, domain.Denied) {
		t.Fatal("foreign root could bind the first ledger", err)
	}
	selected := domain.ProjectMarkdownReceipt{Alias: "notes", Version: 1, Digest: domain.Hash(old)}
	if doc, err := db.ReadProjectMarkdown(ctx, "owner", foreign, selected); !errors.Is(err, domain.Denied) || len(doc.Content) != 0 {
		t.Fatal("foreign root read was not denied", err)
	}
	if _, err := db.SaveProjectMarkdown(ctx, "owner", foreign, "notes", req); !errors.Is(err, domain.Denied) {
		t.Fatal("foreign root save was not denied", err)
	}
	checkRead(a, 1, old)
	checkRead(a, 2, newBody)
	t.Logf("local PostgreSQL fixture: notes v1=%s v2=%s; distinct ledger v1=%s; one concurrent save committed, one stale", domain.Hash(old), domain.Hash(newBody), domain.Hash(other))
}

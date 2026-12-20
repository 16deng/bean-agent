//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestArchivedVersionsHTTP(t *testing.T) {
	f := codingProject(t)
	old, next, worker := checkedJob(t, f)
	ctx := t.Context()
	main := client.Client{Addr: f.addr, Token: f.main}
	owner := client.Client{Addr: f.addr, Token: f.owner}
	path := func(run int, attempt string) string {
		return fmt.Sprintf("/v1/threads/ledger/deliveries/%d/attempts/%s/late", run, attempt)
	}
	read := func(c client.Client, p string, wantErr error) domain.ArchivePage {
		t.Helper()
		var page domain.ArchivePage
		if err := c.Value(ctx, "GET", p, nil, &page); err != wantErr {
			t.Fatalf("GET %s: got %v, want %v", p, err, wantErr)
		}
		return page
	}
	check := func(page domain.ArchivePage, want []string) {
		t.Helper()
		if page.Run != 1 || page.Attempt != old.Attempt || page.Hashes == nil || !slices.Equal(page.Hashes, want) || page.Next != "" {
			t.Fatalf("got page %+v, want digests %v and no next cursor", page, want)
		}
	}
	p := path(1, old.Attempt)
	check(read(main, p, nil), nil)
	read(main, path(2, old.Attempt), domain.Missing)
	read(main, path(1, next), domain.Missing)
	read(main, path(1, "unknown"), domain.Missing)
	read(worker, p, domain.Denied)
	for _, query := range []string{"after=", "after=bad", "after=%FF", "after=%zz", "unknown=x", "after=x&after=y"} {
		read(main, p+"?"+query, domain.Invalid)
	}

	v1 := bytes.Replace(old.Input, []byte("day > start && day <= next"), []byte("start <= day && day < next"), 1)
	v2 := bytes.Replace(v1, []byte("start <= day && day < next"), []byte("day >= start && day < next"), 1)
	for _, code := range [][]byte{v1, v2, v1} {
		if _, err := worker.Report(ctx, 1, old.Attempt, domain.Hash(code), code); err != domain.LateArchived {
			t.Fatal(err)
		}
	}
	want := []string{domain.Hash(v1), domain.Hash(v2)}
	slices.Sort(want)
	check(read(main, p, nil), want)
	check(read(owner, p, nil), want)
	check(read(owner, p+"?after="+want[0], nil), want[1:])
	check(read(owner, p+"?after="+want[1], nil), nil)
	read(main, p+"?after="+want[0]+"&after="+want[1], domain.Invalid)
	fileIs(t, f.root, coding.Path, string(old.Input))
}

func TestListLateCLIWalksArchive(t *testing.T) {
	f := codingProject(t)
	old, next, worker := checkedJob(t, f)
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cli := func(token string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), prog, args...)
		cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + token}
		return cmd.Output()
	}
	list := func(token string, cursor ...string) domain.ArchivePage {
		t.Helper()
		raw, err := cli(token, append([]string{"list-late", "1", old.Attempt}, cursor...)...)
		if err != nil {
			t.Fatalf("list-late: %v", err)
		}
		var page domain.ArchivePage
		if err := json.Unmarshal(raw, &page); err != nil || page.Run != 1 || page.Attempt != old.Attempt {
			t.Fatalf("invalid CLI page: %s (%v)", raw, err)
		}
		return page
	}
	versions := map[string][]byte{}
	var want []string
	for i := range domain.ArchivePageSize + 2 {
		// Each version is a distinct, in-scope spelling of the same expression.
		expr := "day" + strings.Repeat(" ", i+1) + ">= start && day < next"
		code := bytes.Replace(old.Input, []byte("day > start && day <= next"), []byte(expr), 1)
		hash := domain.Hash(code)
		if _, err := worker.Report(t.Context(), 1, old.Attempt, hash, code); err != domain.LateArchived {
			t.Fatal("archive version", i, err)
		}
		versions[hash] = code
		want = append(want, hash)
		if len(want) == domain.ArchivePageSize {
			full := list(f.main)
			if len(full.Hashes) != domain.ArchivePageSize || full.Next != "" {
				t.Fatal("exactly one full page must be terminal", full)
			}
		}
	}
	f.stop()
	f.start()
	slices.Sort(want)
	first := list(f.main)
	if !slices.Equal(first.Hashes, want[:domain.ArchivePageSize]) || first.Next != want[domain.ArchivePageSize-1] {
		t.Fatal("wrong first page", first)
	}
	last := list(f.owner, first.Next)
	if !slices.Equal(last.Hashes, want[domain.ArchivePageSize:]) || last.Next != "" {
		t.Fatal("wrong continuation", last)
	}
	got, err := cli(f.owner, "open-late", "1", old.Attempt, first.Hashes[0])
	if err != nil || !bytes.Equal(got, versions[first.Hashes[0]]) {
		t.Fatal("could not reopen the exact listed version", err)
	}
	if got, err := cli(f.worker, "list-late", "1", old.Attempt); err == nil || len(got) != 0 {
		t.Fatal("worker received an archive listing")
	}
	d := f.call(f.main, "", "delivery", "1")
	if d["attempt_id"] != next || d["run_state"] != "retry_ready" || d["candidate_sha256"] != nil {
		t.Fatal("listing changed the active delivery", d)
	}
	fileIs(t, f.root, coding.Path, string(old.Input))
}

//go:build linux || darwin

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func TestWorkNotesFromCLI(t *testing.T) {
	f := titleProject(t)
	ctx := t.Context()
	worker := client.Client{Addr: f.addr, Token: f.worker}
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	planHash := plan(t, f, true)
	f.call(f.main, "", "delegate", "1", planHash)
	var work domain.Work
	if err := worker.Value(ctx, "POST", "/v1/runs/1/claim", nil, &work); err != nil {
		t.Fatal(err)
	}
	markdown := []byte("# 运行观察\r\n\t两份实际字节一致。\r\n")
	in := domain.WorkNoteInput{InputDigest: work.InputHash, Digest: domain.Hash(markdown), Markdown: markdown}
	appendNote := func(c client.Client, attempt, key string, in domain.WorkNoteInput, want error) {
		t.Helper()
		if got, err := c.AppendWorkNote(ctx, work.Run, attempt, key, in); !errors.Is(err, want) || got != (domain.WorkNoteRef{}) {
			t.Fatalf("append %s: got %+v, %v, want %v", key, got, err, want)
		}
	}
	appendNote(worker, work.Attempt, "before-start", in, domain.WrongState)
	if _, err := worker.StartWork(ctx, work.Run, work.Attempt, work.InputHash); err != nil {
		t.Fatal(err)
	}
	appendNote(owner, work.Attempt, "owner-forbidden", in, domain.Denied)
	appendNote(main, work.Attempt, "main-forbidden", in, domain.Denied)
	appendNote(worker, "different-attempt", "mismatch", in, domain.WrongAttempt)
	otherInput := in
	otherInput.InputDigest = domain.Hash([]byte("another input"))
	appendNote(worker, work.Attempt, "mismatch", otherInput, domain.BadArtifact)
	envelope, err := owner.PairDevice(ctx, "note-probe", 120)
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := client.NewPairing("http://" + f.addr)
	if err != nil {
		t.Fatal(err)
	}
	device, err := pairing.Redeem(ctx, envelope)
	if err != nil {
		t.Fatal(err)
	}
	devicePath := fmt.Sprintf("http://%s/v1/runs/%d/attempts/%s/work-notes/device", f.addr, work.Run, work.Attempt)
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, devicePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Device "+device.Ticket)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("valid device ticket got work-note status %d", response.StatusCode)
	}

	type appendResult struct {
		note domain.WorkNoteRef
		err  error
	}
	results := make(chan appendResult, 8)
	for range cap(results) {
		go func() {
			note, err := worker.AppendWorkNote(ctx, work.Run, work.Attempt, "observations", in)
			results <- appendResult{note, err}
		}()
	}
	first := <-results
	if first.err != nil || first.note.Issue != 1 || first.note.Digest != in.Digest {
		t.Fatalf("first work note: %+v", first)
	}
	for range cap(results) - 1 {
		if got := <-results; got != first {
			t.Fatalf("replay did not return the first receipt: %+v", got)
		}
	}
	otherNote := in
	otherNote.Markdown = []byte("# Different evidence\n")
	otherNote.Digest = domain.Hash(otherNote.Markdown)
	appendNote(worker, work.Attempt, "observations", otherNote, domain.KeyConflict)

	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cli := func(token string, stdin []byte, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, prog, append([]string{"work-note"}, args...)...)
		cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + token}
		cmd.Stdin = bytes.NewReader(stdin)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("work-note %s: %v", args[0], err)
		}
		return out
	}
	var receipt domain.WorkNoteRef
	if out := cli(f.worker, markdown, "append", "1", work.Attempt, work.InputHash, "observations"); json.Unmarshal(out, &receipt) != nil || receipt != first.note {
		t.Fatal("worker CLI did not return the original receipt")
	}
	var page domain.WorkNotePage
	if out := cli(f.main, nil, "list", "1"); json.Unmarshal(out, &page) != nil || len(page.Notes) != 1 || page.Notes[0] != receipt || bytes.Contains(out, []byte("markdown")) {
		t.Fatal("main CLI list did not return metadata for the original note")
	}
	if out := cli(f.main, nil, "open", "1", strconv.FormatInt(receipt.ID, 10), receipt.Digest); !bytes.Equal(out, markdown) {
		t.Fatal("opened bytes changed")
	}
	if _, err := worker.ReadWorkNote(ctx, 1, receipt.ID, receipt.Digest); !errors.Is(err, domain.Denied) {
		t.Fatalf("worker could read a work note: %v", err)
	}
	f.call(f.main, "", "delegate", "1", planHash)
	if _, err := main.ReadWorkNote(ctx, 2, receipt.ID, receipt.Digest); !errors.Is(err, domain.Missing) {
		t.Fatalf("note resolved under another Issue: %v", err)
	}
	if _, err := main.ReadWorkNote(ctx, 1, receipt.ID, otherNote.Digest); !errors.Is(err, domain.Missing) {
		t.Fatalf("note resolved by an incorrect digest: %v", err)
	}
	events, err := owner.Events(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	added := 0
	for _, e := range events.Events {
		if e.Kind == "work.note_added" && e.Run == int64(work.Run) && e.Revision == 1 {
			added++
		}
	}
	if added != 1 {
		t.Fatalf("work-note event count = %d", added)
	}

	// A handler opened on a different host must reject a known note and attempt
	// even when it connects to the same database with valid role credentials.
	store, err := postgres.Open(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var subject string
	if err := store.Pool.QueryRow(ctx, `SELECT detail FROM bean_events WHERE kind='work.note_added' AND run_id=$1`, receipt.Run).Scan(&subject); err != nil || subject != strconv.FormatInt(receipt.ID, 10) {
		t.Fatalf("work-note event did not reference its receipt: %v", err)
	}
	foreign, err := project.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	handler, err := control.New(store, f.owner, f.main, f.worker, foreign)
	if err != nil {
		t.Fatal(err)
	}
	otherServer := httptest.NewServer(handler)
	defer otherServer.Close()
	other := client.Client{Addr: otherServer.Listener.Addr().String(), Token: f.owner}
	if _, err := other.ReadWorkNote(ctx, 1, receipt.ID, receipt.Digest); !errors.Is(err, domain.Denied) {
		t.Fatalf("wrong project could read a note: %v", err)
	}
	other.Token = f.worker
	appendNote(other, work.Attempt, "foreign", in, domain.Denied)

	old := f.main
	replacement := rand.Text() + rand.Text()
	term := domain.MainHandoff{ExpectedEpoch: 1, Name: "next-main", Digest: domain.Hash([]byte(replacement))}
	if _, err := owner.Call(ctx, "POST", "/v1/threads/ledger/main", term); err != nil {
		t.Fatal(err)
	}
	f.stop()
	f.start()
	if out := cli(replacement, nil, "open", "1", strconv.FormatInt(receipt.ID, 10), receipt.Digest); !bytes.Equal(out, markdown) {
		t.Fatal("work note did not survive restart and handoff")
	}
	retired := client.Client{Addr: f.addr, Token: old}
	if _, err := retired.ReadWorkNote(ctx, 1, receipt.ID, receipt.Digest); err != domain.Fault("unauthenticated") {
		t.Fatalf("old main was not fenced: %v", err)
	}

	// The first page is exhausted at a bounded cursor, independent of event cursors.
	worker.Addr = f.addr
	main = client.Client{Addr: f.addr, Token: replacement}
	for i := range domain.WorkNotePageSize {
		if _, err := worker.AppendWorkNote(ctx, work.Run, work.Attempt, fmt.Sprintf("page-%d", i), in); err != nil {
			t.Fatal(err)
		}
	}
	firstPage, err := main.ListWorkNotes(ctx, receipt.Issue, 0)
	if err != nil || len(firstPage.Notes) != domain.WorkNotePageSize || !firstPage.More {
		t.Fatalf("first page: %d records, more=%t, err=%v", len(firstPage.Notes), firstPage.More, err)
	}
	lastPage, err := main.ListWorkNotes(ctx, receipt.Issue, firstPage.NextAfter)
	if err != nil || len(lastPage.Notes) != 1 || lastPage.More || lastPage.NextAfter <= firstPage.NextAfter {
		t.Fatalf("second page: %+v, %v", lastPage, err)
	}
	path := "/v1/threads/ledger/issues/1/work-notes?after=0&after=1"
	if _, err := main.Call(ctx, http.MethodGet, path, nil); !errors.Is(err, domain.Invalid) {
		t.Fatalf("duplicate cursor was not refused: %v", err)
	}
	if _, err := worker.Report(ctx, work.Run, work.Attempt, expectedHash, []byte(after)); err != nil {
		t.Fatal(err)
	}
	appendNote(worker, work.Attempt, "finished", in, domain.WrongState)
	if stored, err := main.ReadWorkNote(ctx, receipt.Issue, receipt.ID, receipt.Digest); err != nil || !bytes.Equal(stored.Markdown, markdown) {
		t.Fatalf("finished attempt did not retain original note: %v", err)
	}
}

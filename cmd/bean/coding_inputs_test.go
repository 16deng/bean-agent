//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/inputbundle"
	"github.com/jackc/pgx/v5"
)

func TestCodingInputHandoff(t *testing.T) {
	f := codingProject(t)
	selection, plan := codePlan(t, f)
	work := claimInputRun(t, f, selection, "input-handoff")
	other := claimInputRun(t, f, selection, "input-handoff-other")
	worker := client.Client{Addr: f.addr, Token: f.worker}

	// The project may have been edited after dispatch. Only the selected
	// snapshot in the Run may cross to the other process.
	const workingCopy = "working copy edited after dispatch\n"
	put(t, f.root, coding.Path, workingCopy)
	raw := transferInputProcesses(t, f, work)
	var payload inputbundle.CodingPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Run != work.Run || payload.Attempt != work.Attempt || len(payload.Files) != 2 {
		t.Fatalf("unexpected verified output for Run %d", work.Run)
	}
	source, suite := payload.Files[0], payload.Files[1]
	if source.Path != "ledger/range.go" || len(source.Data) != 173 || !bytes.Equal(source.Data, work.Input) || domain.Hash(source.Data) != work.InputHash {
		t.Fatal("receiver did not get the approved Run source snapshot")
	}
	if suite.Path != "ledger/range_test.go" || len(suite.Data) != 1018 || !bytes.Equal(suite.Data, coding.Tests) || domain.Hash(suite.Data) != plan.Spec.Suite {
		t.Fatal("receiver did not get the exact selected test suite")
	}
	t.Logf("verified source %s %d B sha256=%s; suite %s %d B sha256=%s",
		source.Path, len(source.Data), domain.Hash(source.Data), suite.Path, len(suite.Data), domain.Hash(suite.Data))

	wrongSource, wrongSuite := source, suite
	wrongSource.Data = bytes.Clone(source.Data)
	wrongSuite.Data = bytes.Clone(suite.Data)
	wrongSource.Data[0] ^= 1
	wrongSuite.Data[0] ^= 1
	extra := inputbundle.CodingFile{Path: "private/unselected.md", Data: []byte("out of scope")}
	for _, tc := range []struct {
		name  string
		files []inputbundle.CodingFile
		code  domain.Fault
	}{
		{"missing_suite", []inputbundle.CodingFile{source}, domain.Missing},
		{"missing_suite_bytes", []inputbundle.CodingFile{source, {Path: suite.Path}}, domain.Missing},
		{"wrong_source_version", []inputbundle.CodingFile{wrongSource, suite}, domain.BadArtifact},
		{"wrong_suite_version", []inputbundle.CodingFile{source, wrongSuite}, domain.BadArtifact},
		{"unselected_path", []inputbundle.CodingFile{source, suite, extra}, domain.Denied},
		{"duplicate_path", []inputbundle.CodingFile{source, suite, source}, domain.Invalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			submitted := payload
			submitted.Files = tc.files
			wire, err := json.Marshal(submitted)
			if err != nil {
				t.Fatal(err)
			}
			rejectInputCommand(t, f, f.worker, "receive-inputs", work, wire, tc.code)
		})
	}

	for _, tc := range []struct {
		name, field, replacement string
	}{
		{"duplicate_envelope_field", `"run_id":`, `"run_id":0,"run_id":`},
		{"unknown_envelope_field", `"run_id":`, `"sha256":"forged","run_id":`},
		{"duplicate_file_field", `"path":`, `"path":"other","path":`},
		{"unknown_file_field", `"path":`, `"sha256":"forged","path":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := bytes.Replace(raw, []byte(tc.field), []byte(tc.replacement), 1)
			rejectInputCommand(t, f, f.worker, "receive-inputs", work, wire, domain.Invalid)
		})
	}
	t.Run("trailing_json", func(t *testing.T) {
		rejectInputCommand(t, f, f.worker, "receive-inputs", work, append(bytes.Clone(raw), []byte("{}")...), domain.Invalid)
	})
	t.Run("oversized_stdin", func(t *testing.T) {
		rejectInputCommand(t, f, f.worker, "receive-inputs", work, bytes.Repeat([]byte(" "), inputbundle.MaxCodingInputJSON+1), domain.Invalid)
	})
	t.Run("different_run_or_attempt_in_wire", func(t *testing.T) {
		badRun := bytes.Replace(raw, []byte(fmt.Sprintf(`"run_id":%d`, work.Run)), []byte(`"run_id":999999`), 1)
		badAttempt := bytes.Replace(raw, []byte(work.Attempt), []byte("unmatched"), 1)
		for _, wire := range [][]byte{badRun, badAttempt} {
			rejectInputCommand(t, f, f.worker, "receive-inputs", work, wire, domain.BadArtifact)
		}
	})
	t.Run("worker_role_required_for_both_views", func(t *testing.T) {
		for _, token := range []string{f.owner, f.main} {
			rejectInputCommand(t, f, token, "send-inputs", work, nil, domain.Denied)
			rejectInputCommand(t, f, token, "receive-inputs", work, raw, domain.Denied)
		}
		rejectInputCommand(t, f, "unknown", "send-inputs", work, nil, domain.Fault("unauthenticated"))
		rejectInputCommand(t, f, "unknown", "receive-inputs", work, raw, domain.Fault("unauthenticated"))
	})
	t.Run("wrong_attempt_for_run", func(t *testing.T) {
		wrong := work
		wrong.Attempt = other.Attempt
		wire := bytes.Replace(raw, []byte(work.Attempt), []byte(other.Attempt), 1)
		assertInputViewsReject(t, f, wrong)
		rejectInputCommand(t, f, f.worker, "receive-inputs", wrong, wire, domain.Missing)
	})
	t.Run("unavailable_approved_suite", func(t *testing.T) {
		db, err := pgx.Connect(t.Context(), f.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close(t.Context())
		// Simulate a previously selected suite for which this server no longer
		// has the original. Its own embedded test must not replace that version.
		older := plan.Spec
		older.Suite = domain.Hash([]byte("previous suite"))
		const changeSuite = "UPDATE bean_task_specs SET suite_digest=$1,digest=$2 WHERE revision=$3"
		if _, err = db.Exec(t.Context(), changeSuite, older.Suite, older.Digest(), selection.Revision); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.Exec(t.Context(), changeSuite, plan.Spec.Suite, selection.Digest, selection.Revision); err != nil {
				t.Error(err)
			}
		}()
		m, err := worker.CodingInputManifest(t.Context(), work.Run, work.Attempt)
		if err != nil || m.Files[1].SHA256 != older.Suite {
			t.Fatalf("manifest did not use the stored suite digest: %v", err)
		}
		rejectInputCommand(t, f, f.worker, "send-inputs", work, nil, domain.BadArtifact)
		rejectInputCommand(t, f, f.worker, "receive-inputs", work, raw, domain.BadArtifact)
	})

	inspected := f.call(f.main, "", "delivery", strconv.Itoa(work.Run))
	if inspected["run_state"] != "preparing" || inspected["write_state"] != "pending" || inspected["candidate_sha256"] != nil || inspected["accepted_by"] != nil {
		t.Fatalf("handoff changed the delivery state: %v", inspected["run_state"])
	}
	fileIs(t, f.root, coding.Path, workingCopy)

	t.Run("started_attempt", func(t *testing.T) {
		path := fmt.Sprintf("/v1/runs/%d/start", work.Run)
		if _, err := worker.Call(t.Context(), "POST", path, map[string]string{"sha256": work.InputHash}); err != nil {
			t.Fatal(err)
		}
		assertInputViewsReject(t, f, work)
		rejectInputCommand(t, f, f.worker, "receive-inputs", work, raw, domain.Missing)
	})
	t.Run("superseded_approval_and_report_run", func(t *testing.T) {
		put(t, f.root, coding.Path, string(coding.Baseline))
		old := claimInputRun(t, f, selection, "input-handoff-superseded")
		put(t, f.root, domain.Report, "# 账本\n")
		draft := f.call(f.main, "", "draft", "三月", "main")
		reportSelection := domain.Selection{Revision: int(draft["revision"].(float64)), Digest: draft["sha256"].(string)}
		f.call(f.owner, "", "approve", strconv.Itoa(reportSelection.Revision), reportSelection.Digest)
		report := claimInputRun(t, f, reportSelection, "input-handoff-report")
		assertInputViewsReject(t, f, old)
		assertInputViewsReject(t, f, report)
	})
}

func claimInputRun(t *testing.T, f *fixture, selection domain.Selection, request string) domain.Work {
	t.Helper()
	main := client.Client{Addr: f.addr, Token: f.main}
	queued, err := main.Dispatch(t.Context(), request, selection)
	if err != nil {
		t.Fatal(err)
	}
	worker := client.Client{Addr: f.addr, Token: f.worker}
	var work domain.Work
	path := fmt.Sprintf("/v1/runs/%d/claim", queued.Run)
	if err := worker.Value(t.Context(), "POST", path, nil, &work); err != nil {
		t.Fatal(err)
	}
	return work
}

func assertInputViewsReject(t *testing.T, f *fixture, work domain.Work) {
	t.Helper()
	worker := client.Client{Addr: f.addr, Token: f.worker}
	for _, suffix := range []string{"", "/manifest"} {
		path := fmt.Sprintf("/v1/runs/%d/attempts/%s/inputs%s", work.Run, work.Attempt, suffix)
		if raw, err := worker.Call(t.Context(), "GET", path, nil); err != domain.Missing || string(raw) != "{\"error\":\"not_found\"}\n" {
			t.Fatalf("inputs%s: expected not_found and no selected data, got %v", suffix, err)
		}
	}
}

func inputCommand(t *testing.T, f *fixture, token, command string, work domain.Work) *exec.Cmd {
	t.Helper()
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), prog, command, strconv.Itoa(work.Run), work.Attempt)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + token}
	return cmd
}

func transferInputProcesses(t *testing.T, f *fixture, work domain.Work) []byte {
	t.Helper()
	send := inputCommand(t, f, f.worker, "send-inputs", work)
	recv := inputCommand(t, f, f.worker, "receive-inputs", work)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	var verified, sendErr, recvErr bytes.Buffer
	send.Stdout, send.Stderr = w, &sendErr
	recv.Stdin, recv.Stdout, recv.Stderr = r, &verified, &recvErr
	if err := recv.Start(); err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	startErr := send.Start()
	_ = w.Close()
	if startErr != nil {
		_ = recv.Wait()
		t.Fatal(startErr)
	}
	sendExit, recvExit := send.Wait(), recv.Wait()
	if sendExit != nil || recvExit != nil {
		t.Fatalf("send exit %v (%s), receive exit %v (%s)", sendExit, sendErr.String(), recvExit, recvErr.String())
	}
	if send.Process.Pid == recv.Process.Pid {
		t.Fatal("sender and receiver did not run in separate processes")
	}
	if entries, err := os.ReadDir(recv.Dir); err != nil || len(entries) != 0 {
		t.Fatal("receiver changed its working directory")
	}
	if _, err := os.Stat(filepath.Join(f.root, domain.CodingFile(work.Run))); !os.IsNotExist(err) {
		t.Fatal("handoff created a project delivery")
	}
	t.Logf("loopback PostgreSQL fixture Run %d, separate process IDs %d and %d", work.Run, send.Process.Pid, recv.Process.Pid)
	return verified.Bytes()
}

func rejectInputCommand(t *testing.T, f *fixture, token, command string, work domain.Work, wire []byte, code domain.Fault) {
	t.Helper()
	cmd := inputCommand(t, f, token, command, work)
	cmd.Stdin = bytes.NewReader(wire)
	out, err := cmd.Output()
	exit, ok := err.(*exec.ExitError)
	if !ok || len(out) != 0 || strings.TrimSpace(string(exit.Stderr)) != string(code) {
		t.Fatalf("%s: expected error %q and empty output, got %v (%d output bytes)", command, code, err, len(out))
	}
}

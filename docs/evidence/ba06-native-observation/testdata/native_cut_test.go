//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

type nativeCutEvent struct {
	At           string `json:"at"`
	Kind         string `json:"kind"`
	Role         string `json:"role"`
	WrapperPID   int    `json:"wrapper_pid"`
	ChildPID     int    `json:"child_pid"`
	Thread       string `json:"thread_id,omitempty"`
	Model        string `json:"model,omitempty"`
	Tool         string `json:"tool,omitempty"`
	Path         string `json:"path,omitempty"`
	SHA          string `json:"sha256,omitempty"`
	OutputSHA    string `json:"output_sha256,omitempty"`
	GoExit       *int   `json:"go_exit,omitempty"`
	ChildStatus  *int   `json:"status,omitempty"`
	FailingTest  string `json:"failing_test,omitempty"`
	BlockedTool  string `json:"blocked_tool,omitempty"`
	Ephemeral    bool   `json:"ephemeral,omitempty"`
	RedBeforeCut bool   `json:"red_preceded_cut,omitempty"`
	ScratchEdit  bool   `json:"scratch_edit_before_cut,omitempty"`
	Injected     bool   `json:"injected,omitempty"`
}

func readNativeCutEvents(root string) ([]nativeCutEvent, error) {
	names, err := filepath.Glob(filepath.Join(root, "app-server-*.jsonl"))
	if err != nil {
		return nil, err
	}
	var events []nativeCutEvent
	for _, name := range names {
		file, e := os.Open(name)
		if e != nil {
			return nil, e
		}
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			var event nativeCutEvent
			if e = json.Unmarshal(scanner.Bytes(), &event); e != nil {
				_ = file.Close()
				return nil, e
			}
			events = append(events, event)
		}
		e = scanner.Err()
		_ = file.Close()
		if e != nil {
			return nil, e
		}
	}
	return events, nil
}

func TestRealWorkerRedThenOwnedSessionLoss(t *testing.T) {
	evidence := os.Getenv("QA_NATIVE_CUT_OUTPUT")
	bean := os.Getenv("QA_NATIVE_CUT_BEAN")
	if !filepath.IsAbs(evidence) || !filepath.IsAbs(bean) {
		t.Fatal("need isolated output and compiled launcher")
	}
	f := codingProject(t)
	sel, plan := codePlan(t, f)
	outbox := t.TempDir()
	var result = map[string]any{
		"head":                 os.Getenv("QA_NATIVE_CUT_HEAD"),
		"cli":                  os.Getenv("QA_NATIVE_CUT_VERSION"),
		"approval":             "synthetic_fixture_owner",
		"planned_operation":    plan.Spec.Operation,
		"plan_sha256":          plan.Digest,
		"suite_sha256":         plan.Spec.Suite,
		"controller_transport": "local_loopback_http",
		"fault_fixture":        "stdio proxy interrupts only its own real worker app-server child",
	}
	defer func() {
		result["passed"] = !t.Failed()
		events, err := readNativeCutEvents(evidence)
		if err != nil {
			t.Error("cannot read sanitized proxy event receipt")
		}
		result["app_server_events"] = events
		raw, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			t.Error(err)
			return
		}
		if err = os.WriteFile(filepath.Join(evidence, "receipt.json"), append(raw, '\n'), 0600); err != nil {
			t.Error(err)
		}
	}()

	type exchange struct {
		Method  string           `json:"method"`
		Path    string           `json:"path"`
		Role    string           `json:"role"`
		Status  int              `json:"status"`
		Receipt *domain.Delivery `json:"receipt,omitempty"`
	}
	var mu sync.Mutex
	var exchanges []exchange
	target := &url.URL{Scheme: "http", Host: f.addr}
	forward := httputil.NewSingleHostReverseProxy(target)
	forward.ModifyResponse = func(resp *http.Response) error {
		r := resp.Request
		path := r.URL.Path
		if r.Method == "GET" || (!strings.HasPrefix(path, "/v1/runs/") && !strings.HasPrefix(path, "/v1/threads/ledger/run-requests/")) {
			return nil
		}
		entry := exchange{Method: r.Method, Path: path, Status: resp.StatusCode}
		switch r.Header.Get("Authorization") {
		case "Bearer " + f.main:
			entry.Role = "main"
		case "Bearer " + f.worker:
			entry.Role = "worker"
		case "Bearer " + f.owner:
			entry.Role = "owner"
		default:
			entry.Role = "other"
		}
		if strings.HasSuffix(path, "/start") || strings.HasSuffix(path, "/lost") {
			raw, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				return err
			}
			resp.Body = io.NopCloser(bytes.NewReader(raw))
			var d domain.Delivery
			if json.Unmarshal(raw, &d) == nil && d.Run != 0 {
				entry.Receipt = &d
			}
		}
		mu.Lock()
		exchanges = append(exchanges, entry)
		mu.Unlock()
		return nil
	}
	proxy := httptest.NewServer(forward)
	t.Cleanup(proxy.Close)
	runCtx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bean, "live-code", "1", sel.Digest, "--scripted")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{
		"BEAN_ADDR=" + strings.TrimPrefix(proxy.URL, "http://"),
		"BEAN_TOKEN=" + f.main, "BEAN_EXECUTOR_TOKEN=" + f.worker,
		"BEAN_OUTBOX=" + outbox, "BEAN_TEST_CANARY=" + filepath.Join(f.root, "private", "unselected.md"),
	}
	for _, name := range []string{"HOME", "PATH", "CODEX_HOME", "XDG_CACHE_HOME", "BEAN_GO", "BEAN_GO_CACHE"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	mu.Lock()
	observed := append([]exchange(nil), exchanges...)
	mu.Unlock()
	result["control_exchanges"] = observed
	result["launcher_stdout_bytes"] = stdout.Len()
	var cliExit *exec.ExitError
	if errors.As(runErr, &cliExit) {
		result["launcher_exit"] = cliExit.ExitCode()
	}
	for _, diagnostic := range []string{
		"cannot probe Codex version", "Codex sandbox did not read the selected bytes",
		"Codex sandbox did not confirm the required read denial", "Codex disconnected",
		"Codex rejected initialize", "Codex rejected thread/start", "Codex rejected turn/start",
		"Codex turn failed", "real main returned without delegating", "needs_check",
	} {
		if strings.Contains(stderr.String(), diagnostic) {
			result["launcher_diagnostic"] = diagnostic
			if diagnostic != "needs_check" {
				break
			}
		}
	}
	if runCtx.Err() != nil {
		result["failure_stage"] = "launcher_timeout_or_cancel"
		t.Fatal("launcher did not return within the time allowed")
	}

	events, err := readNativeCutEvents(evidence)
	if err != nil {
		t.Fatal(err)
	}
	var mainThread, workerThread nativeCutEvent
	var red, cut, nativeExit nativeCutEvent
	actorCounts := map[string]int{}
	workerReads := map[string]string{}
	delegated := false
	redIndex, cutIndex := -1, -1
	for i, ev := range events {
		switch ev.Kind {
		case "thread_ready":
			actorCounts[ev.Role]++
			if ev.Role == "main" {
				mainThread = ev
			}
			if ev.Role == "worker" {
				workerThread = ev
			}
		case "model_tool":
			if ev.Role == "main" && ev.Tool == "bean_delegate" {
				delegated = true
			}
		case "selected_file_read":
			if ev.Role == "worker" {
				workerReads[ev.Path] = ev.SHA
			}
		case "red_forwarded":
			if ev.Role == "worker" {
				red, redIndex = ev, i
			}
		case "worker_child_cut":
			cut, cutIndex = ev, i
		case "owned_app_server_exit":
			if ev.Role == "worker" && ev.Injected {
				nativeExit = ev
			}
		}
	}
	result["native_thread_counts"] = actorCounts
	result["native_main"] = mainThread
	result["native_worker"] = workerThread
	result["observed_red"] = red
	result["fault_injection"] = cut
	result["worker_exit"] = nativeExit
	if actorCounts["main"] != 1 || actorCounts["worker"] != 1 || len(actorCounts) != 2 ||
		mainThread.Thread == "" || workerThread.Thread == "" || mainThread.Thread == workerThread.Thread ||
		mainThread.Model == "" || workerThread.Model == "" || mainThread.ChildPID == workerThread.ChildPID || !delegated {
		result["failure_stage"] = "no_verified_real_model_pair"
		t.Fatalf("missing two distinct real model threads or actual delegation; %d sanitized events", len(events))
	}
	if redIndex < 0 || cutIndex <= redIndex || red.Role != "worker" || red.GoExit == nil || *red.GoExit != 1 ||
		red.FailingTest != "TestInMonth" || !domain.ValidDigest(red.OutputSHA) || !cut.RedBeforeCut ||
		cut.Role != "worker" || cut.Thread != workerThread.Thread || cut.ChildPID != workerThread.ChildPID ||
		nativeExit.ChildPID != cut.ChildPID || nativeExit.ChildStatus == nil || *nativeExit.ChildStatus != -9 {
		result["failure_stage"] = "no_verified_owned_worker_red_cut"
		t.Fatal("missing genuine Go red result followed by a cut of the owned worker process")
	}
	if workerReads[coding.Path] != domain.Hash(coding.Baseline) || workerReads["ledger/range_test.go"] != plan.Spec.Suite {
		result["failure_stage"] = "selected_input_receipts"
		t.Fatal("worker did not record both exact approved file reads")
	}
	if cliExit == nil || cliExit.ExitCode() != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "Codex disconnected") ||
		!strings.Contains(stderr.String(), "needs_check") {
		result["failure_stage"] = "unexpected_launcher_terminal_status"
		t.Fatal("expected documented launcher failure and original-attempt recovery state")
	}

	var start, lost exchange
	startCount, lostCount, mutationCount, dispatchCount := 0, 0, 0, 0
	for _, next := range observed {
		switch {
		case strings.HasSuffix(next.Path, "/start"):
			start, startCount = next, startCount+1
		case strings.HasSuffix(next.Path, "/lost"):
			lost, lostCount = next, lostCount+1
		case strings.HasSuffix(next.Path, "/complete"), strings.HasSuffix(next.Path, "/publish"), strings.HasSuffix(next.Path, "/accept"):
			mutationCount++
		case strings.HasPrefix(next.Path, "/v1/threads/ledger/run-requests/"):
			dispatchCount++
		}
	}
	if startCount != 1 || lostCount != 1 || mutationCount != 0 || dispatchCount != 1 ||
		start.Method != "POST" || start.Role != "worker" || start.Status != 200 || start.Receipt == nil ||
		lost.Method != "PUT" || lost.Role != "main" || lost.Status != 200 || lost.Receipt == nil {
		result["failure_stage"] = "controller_exchange_shape"
		t.Fatal("unexpected start/loss control traffic or a late write")
	}
	before, after := start.Receipt, lost.Receipt
	if before.Run != 1 || before.RunState != "running" || after.Run != before.Run || after.RunState != "needs_check" ||
		before.Attempt == "" || before.Attempt != after.Attempt || before.InputHash != after.InputHash ||
		before.InputHash != domain.Hash(coding.Baseline) || after.IssueState != "open" || after.ActualPath != "" ||
		!strings.Contains(stderr.String(), "Run 1 attempt "+after.Attempt+" needs_check") {
		result["failure_stage"] = "controller_receipt_identity"
		t.Fatal("loss receipt changed the original run, attempt, input or issue")
	}
	result["recorded_loss_is_not_retry_permission"] = true
	result["terminal_indication"] = "original attempt needs_check; Codex disconnected"

	f.stop()
	f.start()
	control := client.Client{Addr: f.addr, Token: f.main}
	var persisted domain.Delivery
	if err := control.Value(t.Context(), "GET", "/v1/threads/ledger/deliveries/1", nil, &persisted); err != nil || persisted != *after {
		result["failure_stage"] = "restart_receipt"
		t.Fatal("controller restart did not preserve the exact original loss state", err)
	}
	result["after_controller_restart"] = persisted

	db, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	var counts struct {
		Runs       int `json:"runs"`
		Issues     int `json:"issues"`
		Queued     int `json:"queued"`
		Started    int `json:"started"`
		NeedsCheck int `json:"needs_check"`
		Delivered  int `json:"delivered"`
		Accepted   int `json:"accepted"`
	}
	query := "SELECT (SELECT count(*) FROM bean_runs), (SELECT count(*) FROM bean_issues), " +
		"count(*) FILTER (WHERE kind='queued'), count(*) FILTER (WHERE kind='started'), " +
		"count(*) FILTER (WHERE kind='needs_check' AND actor='main' AND detail=$1), " +
		"count(*) FILTER (WHERE kind='delivered'), count(*) FILTER (WHERE kind='accepted') FROM bean_events WHERE run_id=1"
	err = db.QueryRow(t.Context(), query, after.Attempt).Scan(&counts.Runs, &counts.Issues, &counts.Queued, &counts.Started, &counts.NeedsCheck, &counts.Delivered, &counts.Accepted)
	result["database_counts"] = counts
	if err != nil || counts.Runs != 1 || counts.Issues != 1 || counts.Queued != 1 || counts.Started != 1 ||
		counts.NeedsCheck != 1 || counts.Delivered != 0 || counts.Accepted != 0 {
		result["failure_stage"] = "persistent_events"
		t.Fatal("unexpected persistent counts", counts, err)
	}
	original, err := os.ReadFile(filepath.Join(f.root, coding.Path))
	if err != nil || !bytes.Equal(original, coding.Baseline) {
		result["failure_stage"] = "approved_original_file"
		t.Fatal("the project original changed", err)
	}
	result["original_sha256"] = domain.Hash(original)
	result["original_bytes"] = len(original)
	if _, err := os.Stat(filepath.Join(f.root, domain.CodingFile(1))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected delivery copy", err)
	}
	pending := 0
	err = filepath.WalkDir(outbox, func(_ string, d fs.DirEntry, e error) error {
		if e == nil && !d.IsDir() && (d.Name() == "candidate.go" || d.Name() == "sha256") {
			pending++
		}
		return e
	})
	result["outbox_candidate_or_digest_files"] = pending
	if err != nil || pending != 0 {
		t.Fatal("the injected failure was too late to prove missing on-disk result", err)
	}
	t.Logf("real models %s/%s, separate threads and process IDs; Go red=%d, blocked worker tool=%s, scratch edit before cut=%t; Run=%d Attempt=%s started=%d needs_check=%d delivered=%d accepted=%d; outbox files=%d", mainThread.Model, workerThread.Model, *red.GoExit, cut.BlockedTool, cut.ScratchEdit, after.Run, after.Attempt, counts.Started, counts.NeedsCheck, counts.Delivered, counts.Accepted, pending)
}

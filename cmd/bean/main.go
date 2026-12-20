package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/domain"
	fixed "github.com/16deng/bean-agent/internal/fixture"
	"github.com/16deng/bean-agent/internal/followlocal"
	"github.com/16deng/bean-agent/internal/mux"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/16deng/bean-agent/internal/terminal"
	"github.com/16deng/bean-agent/internal/workbench"
	"github.com/16deng/bean-agent/internal/workspace"
)

const usage = "bean workspace | mux | qbase | version | shell | tui | serve | draft TITLE main|owner [version] | draft-code main|owner [--knowledge-stdin|--review-owner|--knowledge-version NAME VERSION SHA256 [--review-owner]] | show REV | approve REV SHA256 | live-code REV SHA256 [--scripted] | main | handoff EPOCH NAME < NEW_TOKEN | comment TEXT | delegate REV SHA256 [--key KEY] | review-input RUN ATTEMPT SHA | review RUN ATTEMPT SHA VERDICT REASON EVIDENCE | review-status RUN | rework RUN ATTEMPT SHA | review-versions RUN | status | events [AFTER] | desk | comments | native-sessions [LAUNCH_ID] | native-run --cli LABEL -- /absolute/program [args...] | native-handshake | inbox | delivery RUN | conflicts RUN | conflict RUN ATTEMPT SHA256 | open RUN | diff RUN | knowledge-open REV SHA256 | export RUN ISSUE ATTEMPT REV SHA256 OUTDIR | rehearse RUN ISSUE ATTEMPT REV SHA256 REPO COMMIT PARENT | accept RUN SHA256 | publish RUN | fixture-main REV SHA256 | fixture-worker RUN"

func main() {
	if e := run(os.Args[1:]); e != nil {
		var status nativeExit
		if errors.As(e, &status) {
			os.Exit(int(status))
		}
		if e.Error() == clientUsage {
			e = errors.New(clientUsage + " | lost RUN ATTEMPT | " + followUsage)
		}
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
func address() (string, error) {
	a := os.Getenv("BEAN_ADDR")
	if a == "" {
		a = "127.0.0.1:8389"
	}
	host, _, e := net.SplitHostPort(a)
	if e != nil || !net.ParseIP(host).IsLoopback() {
		return "", errors.New("BEAN_ADDR must be a loopback IP and port")
	}
	return a, nil
}
func commandClient(addr string) (client.Client, error) {
	token := os.Getenv("BEAN_TOKEN")
	if token == "" {
		return client.Client{}, errors.New("set BEAN_TOKEN for this client")
	}
	return client.Client{Addr: addr, Token: token}, nil
}
func run(args []string) error {
	if len(args) == 0 {
		return workspace.OpenProject(os.Stdin, os.Stdout, os.Stderr)
	}
	if args[0] == "workspace" {
		return workspace.Command(args[1:], os.Stdin, os.Stdout, os.Stderr)
	}
	if args[0] == "mux" {
		return mux.CommandWithControl(args[1:], os.Stdin, os.Stdout, os.Stderr, func() (client.Client, error) {
			addr, err := address()
			if err != nil {
				return client.Client{}, err
			}
			return commandClient(addr)
		})
	}
	if args[0] == "qbase" {
		return runQBase(args[1:], os.Stdout, func() (client.Client, error) {
			addr, err := address()
			if err != nil {
				return client.Client{}, err
			}
			return commandClient(addr)
		})
	}
	if args[0] == "shell" {
		if len(args) != 1 {
			return errors.New(usage)
		}
		return terminal.Shell()
	}
	if args[0] == "worker" {
		if len(args) > 1 && args[1] == "run-once" {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return runWorkerOnce(ctx, args[2:], os.Stdout)
		}
		if len(args) > 1 && args[1] == "eligible-runs" {
			return listWorkerEligibleRuns(context.Background(), args[2:], os.Stdout)
		}
		return pairWorker(context.Background(), args[1:], os.Stdin, os.Stdout)
	}
	switch args[0] {
	case "version", "--version":
		if len(args) != 1 {
			return errors.New("usage: bean version")
		}
		info, _ := debug.ReadBuildInfo()
		return printVersion(os.Stdout, info)
	case "native-handshake":
		if len(args) != 1 {
			return errors.New("usage: bean native-handshake")
		}
		return terminal.NativeHandshake()
	case "native-run":
		return nativeRun(args[1:])
	case "terminal":
		code, err := terminal.ManagedTerminal(args[1:])
		if err == nil && code != 0 {
			return nativeExit(code)
		}
		return err
	}
	a, e := address()
	if e != nil {
		return e
	}
	if args[0] == "serve" {
		return serve(a, args[1:]...)
	}
	c, e := commandClient(a)
	if e != nil {
		return e
	}
	if args[0] == "devices" {
		return manageDevice(context.Background(), c, args[1:], os.Stdout)
	}
	if args[0] == "tui" {
		if len(args) != 1 {
			return errors.New("usage: bean tui")
		}
		return workbench.TUI(c)
	}
	if args[0] == "retry-result" {
		return retryResult(c, args[1:], os.Stdout)
	}
	if args[0] == "live-code" || args[0] == "resume-code" {
		return liveCode(args, c)
	}
	if args[0] == "mcp" && len(args) == 1 {
		return serveMCPBridge(c)
	}
	if args[0] == "follow-watch" {
		return followWatch(c, args[1:], os.Stdout)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if args[0] == "init" {
		return initProject(ctx, c, args[1:], os.Stdout)
	}
	if args[0] == "projects" {
		return listOrGetProjects(ctx, c, args[1:], os.Stdout)
	}
	if args[0] == "list-late" && (len(args) == 3 || len(args) == 4) {
		id, err := postgres.Revision(args[1])
		if err != nil {
			return err
		}
		after := ""
		if len(args) == 4 {
			after = args[3]
			if after == "" {
				return domain.Invalid
			}
		}
		page, err := c.ArchivedVersions(ctx, id, args[2], after)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(page)
	}
	if args[0] == "events" {
		if len(args) > 2 {
			return errors.New(usage)
		}
		var after int64
		if len(args) == 2 {
			after, e = domain.ParseEventCursor(args[1])
			if e != nil {
				return e
			}
		}
		page, err := c.Events(ctx, after)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(page)
	}
	if args[0] == "open-late" && len(args) == 4 {
		id, err := postgres.Revision(args[1])
		if err != nil {
			return err
		}
		code, err := c.ArchivedCode(ctx, id, args[2], args[3])
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(code)
		return err
	}
	if args[0] == "send-inputs" || args[0] == "receive-inputs" {
		return codingInputs(ctx, c, args, os.Stdin, os.Stdout)
	}
	if args[0] == "delegate" && len(args) == 5 && args[3] == "--key" {
		n, err := postgres.Revision(args[1])
		if err != nil {
			return err
		}
		d, err := c.Dispatch(ctx, args[4], domain.Selection{Revision: n, Digest: args[2]})
		if err != nil {
			var f domain.Fault
			if errors.As(err, &f) {
				_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"error": string(f)})
			}
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(d)
	}
	if args[0] == "rehearse" {
		return rehearseIssue(ctx, c, args[1:], os.Stdout)
	}
	if args[0] == "export" {
		return exportIssue(ctx, c, args[1:], os.Stdout)
	}
	if args[0] == "knowledge" {
		return projectMarkdown(ctx, c, args[1:], os.Stdin, os.Stdout)
	}
	if args[0] == "work-note" {
		return workNotes(ctx, c, args[1:], os.Stdin, os.Stdout)
	}
	if args[0] == "knowledge-open" {
		return openPinnedNote(ctx, c, args[1:], os.Stdout)
	}
	if (args[0] == "open" || args[0] == "diff") && len(args) == 2 {
		id, e := postgres.Revision(args[1])
		if e != nil {
			return e
		}
		if args[0] == "diff" {
			return showDiff(ctx, c, id, os.Stdout)
		}
		v, e := openDelivery(ctx, c, id)
		if e != nil {
			return e
		}
		_, e = os.Stdout.Write(v.File)
		return e
	}
	if args[0] == "fixture-main" || args[0] == "fixture-worker" {
		if len(args) < 2 {
			return errors.New(clientUsage)
		}
		id, e := postgres.Revision(args[1])
		if e != nil {
			return e
		}
		var d domain.Delivery
		switch {
		case args[0] == "fixture-main" && len(args) == 3:
			d, e = fixed.Main(ctx, c, domain.Selection{Revision: id, Digest: args[2]}, func(q domain.Delivery) error { return json.NewEncoder(os.Stdout).Encode(q) })
		case args[0] == "fixture-worker" && len(args) == 2:
			d, e = fixed.Worker(ctx, c, id)
		default:
			return errors.New(clientUsage)
		}
		if e != nil {
			var fault domain.Fault
			if errors.As(e, &fault) {
				_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"error": string(fault)})
			}
			return e
		}
		return json.NewEncoder(os.Stdout).Encode(d)
	}
	method, path, body, e := request(args)
	if e != nil {
		return e
	}
	raw, e := c.Call(ctx, method, path, body)
	if len(raw) > 0 {
		if _, w := os.Stdout.Write(raw); w != nil {
			return w
		}
	}
	return e
}
func request(args []string) (string, string, any, error) {
	base := "/v1/plans/ledger/revisions"
	switch args[0] {
	case "checkpoint":
		if len(args) == 3 {
			seq, err := domain.ParseEventCursor(args[2])
			if err != nil || seq == 0 {
				return "", "", nil, domain.Invalid
			}
			path := fmt.Sprintf("/v1/threads/ledger/checkpoints/%d", seq)
			switch args[1] {
			case "show":
				return "GET", path, nil, nil
			case "retry":
				return "POST", path + "/retry", nil, nil
			}
		}
	case "retry-checked":
		if len(args) == 6 && args[4] == "--stopped" && domain.ValidRequestKey(args[2]) && domain.ValidDigest(args[3]) {
			id, err := postgres.Revision(args[1])
			if err != nil {
				return "", "", nil, err
			}
			return "POST", fmt.Sprintf("/v1/runs/%d/attempts/%s/retry", id, args[2]), map[string]string{"sha256": args[3], "stopped_evidence": args[5]}, nil
		}
	case "lost":
		if len(args) == 3 && domain.ValidRequestKey(args[2]) {
			id, err := postgres.Revision(args[1])
			if err != nil {
				return "", "", nil, err
			}
			return "PUT", fmt.Sprintf("/v1/runs/%d/attempts/%s/lost", id, args[2]), nil, nil
		}
	case "draft-code":
		if len(args) >= 3 && args[2] == "--knowledge-pair" {
			req, err := knowledgePairDraft(args)
			return "POST", "/v1/plans/ledger/knowledge-pair", req, err
		}
		if (len(args) == 6 || len(args) == 7) && args[2] == "--knowledge-version" {
			version, err := postgres.Revision(args[4])
			source := domain.ProjectMarkdownReceipt{Alias: args[3], Version: version, Digest: args[5]}
			spec := domain.CodingSpec(args[1])
			if len(args) == 7 {
				if args[6] != "--review-owner" {
					return "", "", nil, domain.Invalid
				}
				spec.Reviewer = "owner"
			}
			if err != nil || source.Validate() != nil || spec.Validate() != nil {
				return "", "", nil, domain.Invalid
			}
			path := fmt.Sprintf("/v1/threads/ledger/project-markdown/%s/%d/%s/draft", source.Alias, source.Version, source.Digest)
			return "POST", path, map[string]string{"acceptor": spec.Acceptor, "reviewer": spec.Reviewer}, nil
		}
		if len(args) == 3 && args[2] == "--review-owner" {
			spec := domain.CodingSpec(args[1])
			spec.Reviewer = "owner"
			if err := spec.Validate(); err != nil {
				return "", "", nil, err
			}
			return "POST", base, spec, nil
		}
		if len(args) == 3 && args[2] == "--knowledge-stdin" {
			b, err := io.ReadAll(io.LimitReader(os.Stdin, domain.MaxKnowledgeBytes+1))
			if err != nil {
				return "", "", nil, err
			}
			d := domain.DraftInput{Spec: domain.CodingSpec(args[1]), KnowledgeBytes: b}
			d.KnowledgeHash = domain.Hash(b)
			if err = d.Validate(); err != nil {
				return "", "", nil, err
			}
			return "POST", base, d, nil
		}
		if len(args) == 2 {
			return "POST", base, domain.CodingSpec(args[1]), nil
		}
	case "draft":
		if len(args) == 3 || (len(args) == 4 && args[3] == "version") {
			s := domain.Spec{Path: domain.Report, Operation: domain.FirstLine, Title: args[1], Acceptor: args[2]}
			if len(args) == 4 {
				s.Output = domain.VersionPath
			}
			return "POST", base, s, nil
		}
	case "desk":
		if len(args) == 1 {
			return "GET", "/v1/threads/ledger/pending-deliveries", nil, nil
		}
	case "conflicts", "conflict":
		if len(args) < 2 {
			break
		}
		id, err := postgres.Revision(args[1])
		if err != nil {
			return "", "", nil, err
		}
		path := fmt.Sprintf("/v1/threads/ledger/deliveries/%d/conflicts", id)
		if args[0] == "conflicts" && len(args) == 2 {
			return "GET", path, nil, nil
		}
		if args[0] == "conflict" && len(args) == 4 {
			return "GET", path + "/" + url.PathEscape(args[2]) + "/" + url.PathEscape(args[3]), nil, nil
		}
	case "inbox":
		if len(args) == 1 {
			return "GET", "/v1/threads/ledger/deliveries", nil, nil
		}
	case "delivery", "accept", "publish":
		if len(args) < 2 {
			break
		}
		id, e := postgres.Revision(args[1])
		if e != nil {
			return "", "", nil, e
		}
		if args[0] == "delivery" && len(args) == 2 {
			return "GET", client.DeliveryPath(id), nil, nil
		}
		if args[0] == "accept" && len(args) == 3 {
			return "POST", fmt.Sprintf("/v1/runs/%d/accept", id), map[string]string{"sha256": args[2]}, nil
		}
		if args[0] == "publish" && len(args) == 2 {
			return "POST", fmt.Sprintf("/v1/runs/%d/publish", id), nil, nil
		}
	case "show", "approve", "delegate":
		if len(args) != 2 && len(args) != 3 {
			break
		}
		n, e := postgres.Revision(args[1])
		if e != nil {
			return "", "", nil, e
		}
		p := base + "/" + url.PathEscape(args[1])
		if args[0] == "show" && len(args) == 2 {
			return "GET", p, nil, nil
		}
		if args[0] == "approve" && len(args) == 3 {
			return "POST", p + "/approve", map[string]string{"sha256": args[2]}, nil
		}
		if args[0] == "delegate" && len(args) == 3 {
			return "POST", "/v1/runs", domain.Selection{Revision: n, Digest: args[2]}, nil
		}
	case "rework", "review-versions", "review-status", "review-input", "review":
		if len(args) < 2 {
			break
		}
		n, err := postgres.Revision(args[1])
		if err != nil {
			return "", "", nil, err
		}
		p := fmt.Sprintf("/v1/threads/ledger/deliveries/%d", n)
		switch {
		case args[0] == "rework" && len(args) == 4:
			return "POST", p + "/rework", map[string]string{"attempt_id": args[2], "candidate_sha256": args[3]}, nil
		case args[0] == "review-versions" && len(args) == 2:
			return "GET", p + "/versions", nil, nil
		case args[0] == "review-status" && len(args) == 2:
			return "GET", p + "/review", nil, nil
		case args[0] == "review-input" && len(args) == 4:
			return "GET", p + "/review-input/" + url.PathEscape(args[2]) + "/" + url.PathEscape(args[3]), nil, nil
		case args[0] == "review" && len(args) == 7:
			return "POST", p + "/review", map[string]string{"attempt_id": args[2], "candidate_sha256": args[3], "verdict": args[4], "reason": args[5], "evidence": args[6]}, nil
		}
	case "comment":
		if len(args) == 2 {
			return "POST", "/v1/threads/ledger/comments", map[string]string{"body": args[1]}, nil
		}
	case "main":
		if len(args) == 1 {
			return "GET", "/v1/threads/ledger/main", nil, nil
		}
	case "follow-presence":
		if len(args) == 1 {
			return "GET", "/v1/threads/ledger/follow-presence", nil, nil
		}
	case "handoff":
		if len(args) == 3 {
			epoch, err := postgres.Revision(args[1])
			if err != nil {
				return "", "", nil, err
			}
			if !domain.ValidRequestKey(args[2]) {
				return "", "", nil, domain.Invalid
			}
			digest, err := readHandoffDigest(os.Stdin)
			if err != nil {
				return "", "", nil, err
			}
			return "POST", "/v1/threads/ledger/main", domain.MainHandoff{ExpectedEpoch: epoch, Name: args[2], Digest: digest}, nil
		}
	case "comments":
		if len(args) == 1 {
			return "GET", "/v1/threads/ledger/comments", nil, nil
		}
	case "native-sessions":
		switch {
		case len(args) == 1:
			return "GET", "/v1/threads/ledger/native-sessions", nil, nil
		case len(args) == 2 && domain.ValidNativeLaunchID(args[1]):
			return "GET", "/v1/threads/ledger/native-sessions/" + args[1], nil, nil
		default:
			return "", "", nil, domain.Invalid
		}
	case "status":
		if len(args) == 1 {
			return "GET", "/v1/threads/ledger", nil, nil
		}
	}
	return "", "", nil, errors.New(clientUsage)
}
func readHandoffDigest(r io.Reader) (string, error) {
	const maxTokenBytes = 1024
	const maxInputBytes = maxTokenBytes + len("\r\n")
	// Read one extra byte to distinguish an exact-limit input from a truncated prefix.
	raw, err := io.ReadAll(io.LimitReader(r, int64(maxInputBytes+1)))
	if err != nil {
		return "", err
	}
	if len(raw) > maxInputBytes {
		return "", domain.Invalid
	}
	token := string(raw)
	if strings.HasSuffix(token, "\n") {
		token = strings.TrimSuffix(strings.TrimSuffix(token, "\n"), "\r")
	}
	if len(token) < 32 || len(token) > maxTokenBytes {
		return "", domain.Invalid
	}
	for i := range len(token) {
		if token[i] <= ' ' || token[i] >= 127 {
			return "", domain.Invalid
		}
	}
	return domain.Hash([]byte(token)), nil
}

func serve(a string, args ...string) error {
	if !validLocalWorkers(args) {
		return errors.New(localWorkerUsage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	initCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	s, e := postgres.Open(initCtx, os.Getenv("BEAN_DATABASE_URL"))
	if e != nil {
		var mismatch *postgres.MigrationDigestError
		if errors.As(e, &mismatch) {
			return mismatch
		}
		return errors.New("cannot initialize BeanAgent database (check service configuration)")
	}
	defer s.Close()
	var host *project.Host
	if path := os.Getenv("BEAN_PROJECT_ROOT"); path != "" {
		host, e = project.Open(path)
		if e != nil {
			return errors.New("cannot open bound project directory")
		}
		defer host.Close()
	}
	var observer *postgres.FollowObserver
	socket := os.Getenv("BEAN_FOLLOW_SOCKET")
	if socket != "" {
		observer, e = postgres.NewFollowObserver("local-runtime-socket")
		if e != nil {
			return e
		}
	}
	mainToken := os.Getenv("BEAN_MAIN_TOKEN")
	admit, e := localWorkflowAdmission(initCtx, s, a, args)
	if e != nil {
		return e
	}
	h, e := control.NewWithWorkflowAdmission(s, os.Getenv("BEAN_OWNER_TOKEN"), mainToken, os.Getenv("BEAN_WORKER_TOKEN"), host, observer, admit)
	if e != nil {
		return e
	}
	if host != nil {
		if e = s.Bind(initCtx, host); e != nil {
			return errors.New("database belongs to a different project or is unavailable")
		}
	}
	if observer != nil {
		closeObserver, err := followlocal.Listen(ctx, socket, s, observer, domain.Hash([]byte(mainToken)))
		if err != nil {
			return fmt.Errorf("start local follow observation: %w", err)
		}
		defer closeObserver()
	}
	normal := http.TimeoutHandler(h, 10*time.Second, "timeout")
	grade := http.TimeoutHandler(h, 160*time.Second, "timeout")
	timed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == "POST" || r.Method == "PUT") && strings.HasPrefix(r.URL.Path, "/v1/runs/") && strings.HasSuffix(r.URL.Path, "/complete") {
			grade.ServeHTTP(w, r)
			return
		}
		normal.ServeHTTP(w, r)
	})
	srv := http.Server{Addr: a, Handler: timed, ReadTimeout: 10 * time.Second, WriteTimeout: 162 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
	ln, e := net.Listen("tcp", a)
	if e != nil {
		return e
	}
	defer ln.Close()
	managed, e := managedTerminalService(host)
	if e != nil {
		return e
	}
	if managed != nil {
		defer managed.Close()
	}
	if host != nil {
		writerCtx, cancelWriter := context.WithCancel(ctx)
		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			s.RunCheckpointWriter(writerCtx, host)
		}()
		defer func() {
			cancelWriter()
			<-writerDone
		}()
	}
	go func() { <-ctx.Done(); _ = srv.Close() }()
	fmt.Fprintln(os.Stderr, "BeanAgent listening on", ln.Addr().String())
	lossCtx, cancelLossMonitor := context.WithCancel(ctx)
	lossDone := make(chan struct{})
	go func() {
		defer close(lossDone)
		runWorkflowLossMonitor(lossCtx, s)
	}()
	defer func() {
		cancelLossMonitor()
		<-lossDone
	}()
	if e = srv.Serve(ln); errors.Is(e, http.ErrServerClosed) {
		return nil
	}
	return e
}

const clientUsage = usage + " | mcp | follow-presence | resume-code RUN NEXT_ATTEMPT | open-late RUN OLD_ATTEMPT SHA256 | list-late RUN OLD_ATTEMPT [AFTER_SHA256] | retry-result RUN ATTEMPT [--wait] | retry-checked RUN ATTEMPT INPUT_SHA --stopped EVIDENCE | send-inputs RUN ATTEMPT | receive-inputs RUN ATTEMPT | checkpoint show|retry SEQ | " + projectMarkdownUsage + " | " + knowledgePairUsage + " | " + deviceUsage + " | " + workNoteUsage +
	" | terminal start | terminal attach [SESSION_ID] | terminal status [SESSION_ID]"

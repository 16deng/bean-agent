//go:build linux

package mux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/16deng/bean-agent/internal/brain"
	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/profile"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/workspace"
)

type focusMode uint8

const (
	focusTerminal focusMode = iota
	focusSidebar
	focusNewSession
	focusConfirmPlan
	focusCommentTask
	focusInspectTask
)

// inputMode is the four-state input machine layered above focusMode.
type inputMode uint8

const (
	modeTerminal inputMode = iota
	modePrefix
	modeNavigate
	modeCopy
)

// drawerKind selects the optional right-side drawer.
type drawerKind uint8

const (
	drawerNone drawerKind = iota
	drawerBrain
	drawerInbox
	drawerReview
)

// dirConflictPrompt holds a pending new-session start that targets a directory
// already hosting an active write session.
type dirConflictPrompt struct {
	cli DiscoveredCLI
}

// worktreeClosePrompt waits for the operator to keep or force-delete a
// worktree that still has uncommitted or unmerged changes.
type worktreeClosePrompt struct {
	SessionID  string
	Worktree   string
	RepoDir    string
	BaseCommit string
	Reason     string
}

const (
	seqPageUp        = "\x1b[5~"
	seqPageDown      = "\x1b[6~"
	seqShiftPageUp   = "\x1b[5;2~"
	seqShiftPageDown = "\x1b[6;2~"
	seqArrowUp       = "\x1b[A"
	seqArrowDown     = "\x1b[B"
	seqHome          = "\x1b[H"
	seqEnd           = "\x1b[F"
)

type workerSpec struct {
	name string
	argv []string
	env  []string
}

type rawWorkerSpec struct {
	name string
	spec string
}

// Command runs `bean mux [--dir PATH] [--main CMD] [--worker NAME:CMD]...`
// or the bridge subcommands `bean mux skill`, `bean mux dispatch`, and `bean mux comment`.
func Command(args []string, input *os.File, output, diagnostics io.Writer) error {
	return CommandWithControl(args, input, output, diagnostics, nil)
}

// CommandWithControl shows a plan or delivery. Acceptance requires an explicit
// --accept and a separate terminal confirmation.
func CommandWithControl(args []string, input *os.File, output, diagnostics io.Writer, workflowClient func() (client.Client, error)) error {
	if len(args) > 0 {
		switch args[0] {
		case "skill":
			_, err := fmt.Fprint(output, SkillPrompt())
			return err
		case "dispatch":
			return dispatchCommand(args[1:], input, output)
		case "comment":
			return commentCommand(args[1:], output)
		case "harnesses":
			return harnessesCommand(args[1:], output)
		case "daemon":
			return daemonCommand(args[1:], output)
		case "attach":
			return attachCommand(args[1:], input, output)
		case "ls":
			return lsCommand(args[1:], output)
		case "stop":
			return stopCommand(args[1:], output)
		}
	}
	var mainCmd, dirOverride, harnessesPath string
	var rawWorkers []rawWorkerSpec
	var planRevision int
	var deliveryID string
	var accept bool
	var foreground bool
	var sessionName string
	// A missing value must not consume the operator's --accept flag.
	missingValue := func(i int) bool {
		return i+1 >= len(args) || args[i+1] == "" || args[i+1] == "--accept"
	}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-h", "--help":
			fmt.Fprintln(output, "usage: bean mux [--dir PATH] [--name NAME] [--harnesses FILE] [--main HARNESS|COMMAND] [--worker NAME:HARNESS|COMMAND]... [--foreground] | daemon [--name NAME] ... | attach [NAME] | ls | stop NAME | harnesses [--harnesses FILE] | [--dir PATH] --plan-revision REV [--delivery-id ID [--accept]] | skill | dispatch | comment")
			fmt.Fprintln(output, "By default bean mux attaches to the project's persistent background daemon, starting one when needed; closing the terminal or pressing Ctrl+Q detaches without stopping sessions. Use --foreground for the old single-terminal mode (Ctrl+Q then asks for confirmation) and `bean mux stop NAME` to stop a daemon.")
			fmt.Fprintln(output, "Scrollback: in terminal focus PgUp/Shift+PgUp scrolls back through output history when available; PgDn/Down/End/Esc returns to live. Inspect view scrolls long patches with PgUp/PgDn or j/k.")
			fmt.Fprintln(output, "Delivery view is read-only by default. --accept prompts for confirmation in the same terminal.")
			return nil
		case "--foreground":
			if foreground {
				return errors.New("--foreground may be specified only once")
			}
			foreground = true
		case "--name":
			if missingValue(i) || sessionName != "" || strings.TrimSpace(args[i+1]) == "" {
				return errors.New("--name requires one session name")
			}
			i++
			sessionName = args[i]
			if err := ValidDaemonName(sessionName); err != nil {
				return err
			}
		case "--dir":
			if missingValue(i) || dirOverride != "" {
				return errors.New("--dir requires one directory path")
			}
			i++
			dirOverride = args[i]
		case "--harnesses":
			if missingValue(i) || harnessesPath != "" || strings.TrimSpace(args[i+1]) == "" {
				return errors.New("--harnesses requires one file path")
			}
			i++
			harnessesPath = args[i]
		case "--main":
			if missingValue(i) || mainCmd != "" || strings.TrimSpace(args[i+1]) == "" {
				return errors.New("--main requires a command")
			}
			i++
			mainCmd = args[i]
		case "--plan-revision":
			if missingValue(i) || planRevision != 0 {
				return errors.New("--plan-revision requires one positive revision number")
			}
			i++
			revision, err := strconv.Atoi(args[i])
			if err != nil || revision < 1 {
				return errors.New("--plan-revision requires one positive revision number")
			}
			planRevision = revision
		case "--delivery-id":
			if missingValue(i) || deliveryID != "" || !domain.ValidRequestKey(args[i+1]) {
				return errors.New("--delivery-id requires one valid delivery ID")
			}
			i++
			deliveryID = args[i]
		case "--accept":
			if accept {
				return errors.New("--accept may be specified only once")
			}
			accept = true
		case "--worker":
			if missingValue(i) {
				return errors.New("--worker requires NAME:COMMAND")
			}
			i++
			name, cmdStr, ok := strings.Cut(args[i], ":")
			if !ok || strings.TrimSpace(name) == "" || strings.TrimSpace(cmdStr) == "" {
				return errors.New("--worker must be formatted as NAME:COMMAND")
			}
			rawWorkers = append(rawWorkers, rawWorkerSpec{name: strings.TrimSpace(name), spec: cmdStr})
		default:
			return fmt.Errorf("unknown bean mux argument %q", args[i])
		}
	}
	if accept && (planRevision == 0 || deliveryID == "") {
		return errors.New("--accept requires --plan-revision and --delivery-id")
	}
	if deliveryID != "" && planRevision == 0 {
		return errors.New("--delivery-id requires --plan-revision")
	}
	if foreground && sessionName != "" {
		return errors.New("--name cannot be combined with --foreground")
	}

	dir := dirOverride
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return err
		}
	}
	if planRevision != 0 {
		if mainCmd != "" || len(rawWorkers) != 0 || harnessesPath != "" || foreground || sessionName != "" {
			return errors.New("--plan-revision cannot be combined with --main, --worker, --harnesses, --foreground, or --name")
		}
		if accept {
			return runWorkflowAcceptance(context.Background(), dir, planRevision, deliveryID, input, output, workflowClient)
		}
		return showWorkflow(context.Background(), dir, planRevision, deliveryID, output, workflowClient)
	}

	outFile, ok := output.(*os.File)
	if input == nil || !ok || !term.IsTerminal(int(input.Fd())) || !term.IsTerminal(int(outFile.Fd())) {
		return errors.New("bean mux requires an interactive terminal")
	}
	if !foreground {
		absDir, err := filepath.Abs(dir)
		if err != nil {
			return err
		}
		name := sessionName
		if name == "" {
			name = sanitizeDaemonName(filepath.Base(absDir))
		}
		opts := DaemonOptions{
			Name:          name,
			Dir:           absDir,
			HarnessesPath: harnessesPath,
			MainCmd:       mainCmd,
			Workers:       rawWorkers,
		}
		return runDefaultAttached(name, absDir, opts, input, outFile)
	}

	registry, err := LoadHarnessRegistry(harnessesPath)
	if err != nil {
		return err
	}
	workers := make([]workerSpec, 0, len(rawWorkers))
	for _, rw := range rawWorkers {
		_, argv, env, resolveErr := registry.Resolve(rw.spec, exec.LookPath)
		if resolveErr != nil {
			return fmt.Errorf("--worker %s: %w", rw.name, resolveErr)
		}
		workers = append(workers, workerSpec{name: rw.name, argv: argv, env: env})
	}

	projectName := filepath.Base(dir)
	var projectID string
	_, binding, bindingErr := project.ReadRepositoryBinding(context.Background(), dir)
	if bindingErr == nil {
		projectID = binding.ProjectID
		if strings.TrimSpace(binding.Name) != "" {
			projectName = binding.Name
		}
	}
	discovered := DiscoverCLIsWithRegistry(registry)
	var mainArgv []string
	var mainEnv []string
	var mainLabel string
	var mainProfileID string
	if strings.TrimSpace(mainCmd) != "" {
		var resolveErr error
		mainLabel, mainArgv, mainEnv, resolveErr = registry.Resolve(mainCmd, exec.LookPath)
		if resolveErr != nil {
			return fmt.Errorf("--main: %w", resolveErr)
		}
		if tokens := splitHarnessCommand(mainCmd); len(tokens) > 0 {
			if p, ok := registry.Lookup(tokens[0]); ok {
				mainProfileID = p.ID
			}
		}
	} else {
		mainArgv = append([]string{discovered[0].Path}, discovered[0].Args...)
		mainEnv = discovered[0].Env
		mainLabel = discovered[0].Label
		mainProfileID = discovered[0].ID
	}

	app := &muxApp{
		in:            input,
		out:           outFile,
		dir:           dir,
		project:       projectName,
		projectID:     projectID,
		branch:        gitBranch(dir),
		registry:      registry,
		discovered:    discovered,
		backend:       NewMemoryDispatchBackend(),
		localDispatch: errors.Is(bindingErr, domain.Missing),
		focus:         focusTerminal,
		mainProfileID: mainProfileID,
		redrawCh:      make(chan struct{}, 1),
	}
	switch {
	case errors.Is(bindingErr, domain.Pending):
		app.statusMsg = "project registration is pending. Retry bean init"
	case errors.Is(bindingErr, domain.BadArtifact):
		app.statusMsg = "invalid Git project binding"
	case bindingErr != nil && !app.localDispatch:
		app.statusMsg = "project binding unavailable: " + bindingErr.Error()
	}
	return app.run(mainLabel, mainArgv, mainEnv, workers)
}

func harnessesCommand(args []string, output io.Writer) error {
	var configPath string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-h", "--help":
			_, err := fmt.Fprintln(output, "usage: bean mux harnesses [--harnesses FILE]")
			return err
		case "--harnesses":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" || configPath != "" {
				return errors.New("--harnesses requires one file path")
			}
			i++
			configPath = args[i]
		default:
			return fmt.Errorf("unknown harnesses argument %q", args[i])
		}
	}
	reg, err := LoadHarnessRegistry(configPath)
	if err != nil {
		return err
	}
	_, err = io.WriteString(output, FormatHarnessList(reg.Discover(exec.LookPath)))
	return err
}

func daemonCommand(args []string, output io.Writer) error {
	var opts DaemonOptions
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-h", "--help":
			_, err := fmt.Fprintln(output, "usage: bean mux daemon [--name NAME] [--dir PATH] [--harnesses FILE] [--main HARNESS|COMMAND] [--worker NAME:HARNESS|COMMAND]...")
			return err
		case "--name":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" || opts.Name != "" {
				return errors.New("--name requires one session name")
			}
			i++
			opts.Name = args[i]
		case "--dir":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" || opts.Dir != "" {
				return errors.New("--dir requires one directory path")
			}
			i++
			opts.Dir = args[i]
		case "--harnesses":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" || opts.HarnessesPath != "" {
				return errors.New("--harnesses requires one file path")
			}
			i++
			opts.HarnessesPath = args[i]
		case "--main":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" || opts.MainCmd != "" {
				return errors.New("--main requires a command")
			}
			i++
			opts.MainCmd = args[i]
		case "--worker":
			if i+1 >= len(args) {
				return errors.New("--worker requires NAME:COMMAND")
			}
			i++
			name, cmdStr, ok := strings.Cut(args[i], ":")
			if !ok || strings.TrimSpace(name) == "" || strings.TrimSpace(cmdStr) == "" {
				return errors.New("--worker must be formatted as NAME:COMMAND")
			}
			opts.Workers = append(opts.Workers, rawWorkerSpec{name: strings.TrimSpace(name), spec: cmdStr})
		default:
			return fmt.Errorf("unknown daemon argument %q", args[i])
		}
	}
	d, err := StartDaemon(opts)
	if err != nil {
		return err
	}
	info := d.Info()
	_, _ = fmt.Fprintf(output, "bean mux daemon %q listening (pid=%d, socket=%s)\nAttach from desktop or mobile SSH: bean mux attach %s\n",
		info.Name, info.PID, info.Socket, info.Name)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	select {
	case <-sigCh:
		d.Close()
	case <-d.doneCh:
	}
	return nil
}

func attachCommand(args []string, input *os.File, output io.Writer) error {
	var name string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-h", "--help":
			_, err := fmt.Fprintln(output, "usage: bean mux attach [NAME]")
			return err
		default:
			if strings.HasPrefix(args[i], "-") || name != "" {
				return fmt.Errorf("unknown attach argument %q", args[i])
			}
			name = args[i]
		}
	}
	outFile, ok := output.(*os.File)
	if !ok {
		return errors.New("bean mux attach requires an interactive terminal")
	}
	return AttachDaemon(name, input, outFile)
}

func lsCommand(args []string, output io.Writer) error {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		_, err := fmt.Fprintln(output, "usage: bean mux ls")
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("unknown ls argument %q", args[0])
	}
	items, err := ListDaemons()
	if err != nil {
		return err
	}
	_, err = io.WriteString(output, FormatDaemonList(items))
	return err
}

func stopCommand(args []string, output io.Writer) error {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		_, err := fmt.Fprintln(output, "usage: bean mux stop NAME")
		return err
	}
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return errors.New("usage: bean mux stop NAME")
	}
	if err := StopDaemon(args[0]); err != nil {
		return err
	}
	_, err := fmt.Fprintf(output, "stopped bean mux session %q\n", args[0])
	return err
}

type muxApp struct {
	in            *os.File
	out           *os.File
	dir           string
	project       string
	projectID     string
	branch        string
	registry      *HarnessRegistry
	discovered    []DiscoveredCLI
	backend       CollabBackend
	localDispatch bool
	daemonMode    bool
	bridge        *BridgeServer
	closeWG       sync.WaitGroup

	mu                  sync.Mutex
	detachRequested     bool
	quitArmed           byte // 0, 0x11 (Ctrl+Q), or 'q' when quit confirmation is armed
	rows                int
	cols                int
	sessions            []*Session
	selected            int
	focus               focusMode
	mode                inputMode
	drawer              drawerKind
	prefixKey           byte
	prefixName          string
	brainStore          *brain.Store
	brainCards          []brain.Card
	brainReceipt        *brain.ContextReceipt
	pending             []brain.PendingCard
	pendingIdx          int
	extractionTriggered map[string]bool
	editorHook          func(path string) error
	mainProfileID       string
	dirLock             *workspace.DirLock
	dirPrompt           *dirConflictPrompt
	wtClosePrompt       *worktreeClosePrompt
	reviewerHarness     string
	reviewerRunner      func(ctx context.Context, prompt string) (string, error)
	reviewOutput        string
	reviewRunning       bool
	reviewSeq           int
	detectors           map[string]*StateDetector
	baseStates          map[string]AgentState
	states              map[string]AgentState
	unread              map[string]bool
	pickerIdx           int
	confirmIdx          int
	commentTaskID       string
	commentBuf          string
	inspectTaskID       string
	inspectSession      *Session
	inspectDiffStat     string
	inspectPatch        string
	inspectReady        bool
	inspectScroll       int
	nextWorker          int
	worktreeRoot        string
	statusMsg           string
	remoteStatuses      []domain.WorkflowRunStatusView
	remoteSeen          map[string]string
	remoteBell          bool
	remoteStop          chan struct{}
	sshTargets          map[string]string
	pendingSSH          *SSHAttachRequest
	brainSyncStarted    bool

	redrawCh chan struct{}
}

func (a *muxApp) triggerRedraw() {
	select {
	case a.redrawCh <- struct{}{}:
	default:
	}
}

// muxPrefixKey resolves the effective prefix key for the mux client.
func muxPrefixKey(p profile.Profile, inTmux bool) (byte, string) {
	return profile.ResolvePrefixKey(p, inTmux)
}

func (a *muxApp) effectivePrefixKey() byte {
	if a.prefixKey != 0 {
		return a.prefixKey
	}
	return 0x02
}

// initLocalIdentity loads the local profile for the prefix key and brain store.
// It is read-only with respect to the business repository.
func (a *muxApp) initLocalIdentity() {
	p, err := profile.Load("")
	if err != nil {
		p = profile.Default()
	}
	a.prefixKey, a.prefixName = muxPrefixKey(p, os.Getenv("TMUX") != "")
	a.reviewerHarness = p.Review.DefaultHarness
	a.sshTargets = p.SSHTargets
	if a.brainStore == nil && strings.TrimSpace(a.dir) != "" {
		if dir, err := brain.StoreDir(p.QBase.VaultDir, a.dir); err == nil {
			a.brainStore = brain.NewStore(dir)
		}
	}
}

func (a *muxApp) refreshBrainDrawerLocked() {
	if a.brainStore == nil {
		return
	}
	if cards, err := a.brainStore.ListCards(); err == nil {
		a.brainCards = cards
	}
	if strings.TrimSpace(a.dir) != "" {
		res, err := brain.Assemble(brain.AssembleOptions{
			Store:                a.brainStore,
			RepoDir:              a.dir,
			Runtime:              "session",
			Branch:               a.branch,
			Now:                  time.Now(),
			SupportsSystemPrompt: true,
		})
		if err == nil {
			receipt := res.Receipt
			a.brainReceipt = &receipt
		}
	}
}

func (a *muxApp) refreshPendingLocked() {
	if a.brainStore == nil {
		a.pending = nil
		a.pendingIdx = 0
		return
	}
	if items, err := a.brainStore.LoadPending(); err == nil {
		a.pending = items
	}
	if len(a.pending) == 0 {
		a.pendingIdx = 0
	} else {
		a.pendingIdx = clampInt(a.pendingIdx, 0, len(a.pending)-1)
	}
}

func (a *muxApp) savePendingQueueLocked() {
	if a.brainStore == nil {
		return
	}
	if err := a.brainStore.SavePending(a.pending); err != nil {
		a.statusMsg = "save pending queue: " + err.Error()
	}
}

func (a *muxApp) approvePendingLocked() {
	if a.brainStore == nil || len(a.pending) == 0 {
		return
	}
	a.pendingIdx = clampInt(a.pendingIdx, 0, len(a.pending)-1)
	item := a.pending[a.pendingIdx]
	card, err := a.brainStore.ApprovePending(item, time.Now())
	if err != nil {
		a.statusMsg = "memory save failed: " + err.Error()
		return
	}
	a.pending = append(a.pending[:a.pendingIdx], a.pending[a.pendingIdx+1:]...)
	if len(a.pending) == 0 {
		a.pendingIdx = 0
	} else if a.pendingIdx >= len(a.pending) {
		a.pendingIdx = len(a.pending) - 1
	}
	a.savePendingQueueLocked()
	a.refreshBrainDrawerLocked()
	a.statusMsg = "saved memory " + card.ID
}

func (a *muxApp) discardPendingLocked() {
	if len(a.pending) == 0 {
		return
	}
	a.pendingIdx = clampInt(a.pendingIdx, 0, len(a.pending)-1)
	id := a.pending[a.pendingIdx].ID
	a.pending = append(a.pending[:a.pendingIdx], a.pending[a.pendingIdx+1:]...)
	if len(a.pending) == 0 {
		a.pendingIdx = 0
	} else if a.pendingIdx >= len(a.pending) {
		a.pendingIdx = len(a.pending) - 1
	}
	a.savePendingQueueLocked()
	a.statusMsg = "discarded pending memory " + id
}

func (a *muxApp) editPendingLocked() {
	if a.brainStore == nil || len(a.pending) == 0 {
		return
	}
	a.pendingIdx = clampInt(a.pendingIdx, 0, len(a.pending)-1)
	item := a.pending[a.pendingIdx]
	rendered, err := brain.RenderPendingCard(item)
	if err != nil {
		a.statusMsg = "edit pending: " + err.Error()
		return
	}
	tmp, err := os.CreateTemp("", "bean-pending-*.md")
	if err != nil {
		a.statusMsg = "edit pending: " + err.Error()
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0600); err == nil {
		_, _ = tmp.Write(rendered)
	}
	_ = tmp.Close()

	if err := a.runEditor(tmpPath); err != nil {
		a.statusMsg = "editor failed: " + err.Error()
		return
	}
	edited, err := os.ReadFile(tmpPath)
	if err != nil {
		a.statusMsg = "edit pending: " + err.Error()
		return
	}
	updated, err := brain.ParsePendingCard(edited)
	if err != nil {
		a.statusMsg = "edited memory invalid: " + err.Error()
		return
	}
	updated.CreatedAt = item.CreatedAt
	a.pending[a.pendingIdx] = updated
	a.savePendingQueueLocked()
	a.statusMsg = "updated pending memory " + updated.ID
}

func (a *muxApp) runEditor(path string) error {
	if a.editorHook != nil {
		return a.editorHook(path)
	}
	editor := strings.TrimSpace(os.Getenv("EDITOR"))
	if editor == "" {
		editor = strings.TrimSpace(os.Getenv("VISUAL"))
	}
	if editor == "" {
		editor = "vi"
	}
	parts := splitHarnessCommand(editor)
	if len(parts) == 0 {
		return errors.New("empty editor command")
	}
	cmd := exec.Command(parts[0], append(parts[1:], path)...)
	if a.in != nil {
		cmd.Stdin = a.in
	} else {
		cmd.Stdin = os.Stdin
	}
	if a.out != nil {
		cmd.Stdout = a.out
		cmd.Stderr = a.out
	} else {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}
	return cmd.Run()
}

// triggerExtractionLocked launches the "less is more" background extraction
// once per main session after it exits normally. Failures are silent.
func (a *muxApp) triggerExtractionLocked(sess *Session) {
	if a.brainStore == nil || sess == nil {
		return
	}
	runtime := strings.ToLower(strings.TrimSpace(a.mainProfileID))
	if runtime != "claude" && runtime != "codex" {
		return
	}
	if a.extractionTriggered == nil {
		a.extractionTriggered = make(map[string]bool)
	}
	if a.extractionTriggered[sess.ID] {
		return
	}
	a.extractionTriggered[sess.ID] = true
	store := a.brainStore
	repoDir := a.dir
	go func() {
		outcome, err := brain.ExtractMemory(context.Background(), brain.ExtractOptions{
			Store:   store,
			RepoDir: repoDir,
			Runtime: runtime,
			Timeout: brain.ExtractionTimeout,
		})
		if err != nil || outcome.Skipped || len(outcome.Pending) == 0 {
			return
		}
		a.mu.Lock()
		a.refreshPendingLocked()
		a.statusMsg = fmt.Sprintf("%d 条新记忆待确认 (prefix i)", len(a.pending))
		a.mu.Unlock()
		a.triggerRedraw()
	}()
}

// --- local directory write-session coordination ---

func (a *muxApp) hasActiveWriteSessionLocked() bool {
	for _, s := range a.sessions {
		if s != nil && !s.Exited() {
			return true
		}
	}
	return false
}

func (a *muxApp) acquireInitialDirLockLocked() {
	if a.dirLock != nil || strings.TrimSpace(a.dir) == "" {
		return
	}
	l, ok, err := workspace.TryLockDir(a.dir)
	if err == nil && ok {
		a.dirLock = l
	}
}

func (a *muxApp) releaseDirLockLocked() {
	if a.dirLock != nil {
		a.dirLock.Release()
		a.dirLock = nil
	}
}

func (a *muxApp) sessionIndexByIDLocked(id string) int {
	for i, s := range a.sessions {
		if s != nil && s.ID == id {
			return i
		}
	}
	return -1
}

func (a *muxApp) startSessionInDirLocked(id, name, dir, worktree string, cli DiscoveredCLI) (*Session, error) {
	_, _, _, pr, pc := a.paneGeometry()
	argv := append([]string{cli.Path}, cli.Args...)
	extra := append(append([]string(nil), cli.Env...), a.baseSessionEnv()...)
	sess, err := StartSessionWithEnv(id, name, "worker", dir, argv, extra, pr, pc, a.triggerRedraw)
	if err != nil {
		return nil, err
	}
	sess.Worktree = worktree
	a.sessions = append(a.sessions, sess)
	a.selected = len(a.sessions) - 1
	a.focus = focusTerminal
	a.mode = modeTerminal
	a.resizeAllLocked()
	return sess, nil
}

func (a *muxApp) handleDirPromptInputLocked(data []byte) bool {
	if a.dirPrompt == nil {
		return false
	}
	switch string(data) {
	case "W", "w":
		a.startWorktreeSessionLocked()
	case "\r", "\n":
		a.queueSameDirSessionLocked()
	case "\x1b":
		a.dirPrompt = nil
		a.focus = focusSidebar
		a.mode = modeNavigate
		a.statusMsg = "cancelled new session"
		a.resizeAllLocked()
	}
	return false
}

func (a *muxApp) startWorktreeSessionLocked() {
	p := a.dirPrompt
	a.dirPrompt = nil
	if p == nil {
		return
	}
	if strings.TrimSpace(a.dir) == "" {
		a.statusMsg = "worktree requires a repository directory"
		a.focus = focusSidebar
		a.mode = modeNavigate
		return
	}
	project := a.project
	if strings.TrimSpace(project) == "" {
		project = filepath.Base(a.dir)
	}
	root, err := workspace.WorktreeRoot(project)
	if err != nil {
		a.statusMsg = "worktree: " + err.Error()
		a.focus = focusSidebar
		a.mode = modeNavigate
		return
	}
	a.nextWorker++
	id := fmt.Sprintf("w-%d", a.nextWorker)
	name := fmt.Sprintf("%s-%d", p.cli.Label, a.nextWorker)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	wt, err := workspace.CreateWorktree(ctx, a.dir, root, id)
	if err != nil {
		a.statusMsg = "worktree failed: " + err.Error()
		a.focus = focusSidebar
		a.mode = modeNavigate
		a.resizeAllLocked()
		return
	}
	sess, err := a.startSessionInDirLocked(id, name, wt, wt, p.cli)
	if err != nil {
		_ = workspace.RemoveWorktree(ctx, a.dir, wt)
		a.statusMsg = "start failed: " + err.Error()
		a.focus = focusSidebar
		a.mode = modeNavigate
		a.resizeAllLocked()
		return
	}
	if head, herr := WorktreeHead(wt); herr == nil {
		sess.BaseCommit = head
	}
	a.statusMsg = "worktree session " + name + " · " + wt
}

func (a *muxApp) queueSameDirSessionLocked() {
	p := a.dirPrompt
	a.dirPrompt = nil
	if p == nil {
		return
	}
	dir := a.dir
	cli := p.cli
	a.nextWorker++
	id := fmt.Sprintf("w-%d", a.nextWorker)
	name := fmt.Sprintf("%s-%d", cli.Label, a.nextWorker)
	a.focus = focusSidebar
	a.mode = modeNavigate
	a.statusMsg = "waiting_local_directory: queued " + name + " (front session holds the directory)"
	a.resizeAllLocked()
	go func() {
		lock, err := workspace.AcquireDir(context.Background(), dir)
		if err != nil {
			a.mu.Lock()
			a.statusMsg = "waiting_local_directory failed: " + err.Error()
			a.mu.Unlock()
			a.triggerRedraw()
			return
		}
		a.mu.Lock()
		sess, startErr := a.startSessionInDirLocked(id, name, dir, "", cli)
		if startErr != nil {
			lock.Release()
			a.statusMsg = "queued session start failed: " + startErr.Error()
		} else {
			if a.dirLock != nil {
				a.dirLock.Release()
			}
			a.dirLock = lock
			sess.BaseCommit = ""
			a.statusMsg = "waiting_local_directory -> started " + name
		}
		a.mu.Unlock()
		a.triggerRedraw()
	}()
}

// --- worktree session exit guard ---

func (a *muxApp) requestCloseSessionLocked() {
	if a.selected <= 0 || a.selected >= len(a.sessions) {
		a.statusMsg = "main session stays open"
		return
	}
	target := a.sessions[a.selected]
	if target.Worktree != "" {
		dirty, unmerged, err := workspace.WorktreeExitStatus(context.Background(), target.Worktree, target.BaseCommit)
		if err != nil || dirty || unmerged {
			reason := "未提交改动或未合并提交"
			switch {
			case err != nil:
				reason = "worktree 状态检查失败"
			case dirty && unmerged:
				reason = "未提交改动 + 未合并提交"
			case dirty:
				reason = "未提交改动"
			case unmerged:
				reason = "未合并提交"
			}
			a.wtClosePrompt = &worktreeClosePrompt{
				SessionID:  target.ID,
				Worktree:   target.Worktree,
				RepoDir:    a.dir,
				BaseCommit: target.BaseCommit,
				Reason:     reason,
			}
			a.statusMsg = "worktree close requires confirmation"
			return
		}
	}
	a.closeSessionAtLocked(a.selected)
}

func (a *muxApp) closeSessionAtLocked(index int) {
	if index <= 0 || index >= len(a.sessions) {
		a.statusMsg = "main session stays open"
		return
	}
	target := a.sessions[index]
	a.sessions = append(a.sessions[:index], a.sessions[index+1:]...)
	if a.selected >= len(a.sessions) {
		a.selected = len(a.sessions) - 1
	}
	if a.selected >= 0 && a.selected < len(a.sessions) {
		a.sessions[a.selected].VT.ScrollToBottom()
	}
	worktree := target.Worktree
	repoDir := a.dir
	a.closeWG.Add(1)
	go func() {
		defer a.closeWG.Done()
		target.Close()
		if worktree != "" {
			_ = workspace.RemoveWorktree(context.Background(), repoDir, worktree)
		}
	}()
	a.statusMsg = "closed " + target.Name
}

func (a *muxApp) handleWorktreePromptInputLocked(data []byte) {
	p := a.wtClosePrompt
	if p == nil || len(data) != 1 {
		return
	}
	switch data[0] {
	case 'K', 'k':
		a.wtClosePrompt = nil
		idx := a.sessionIndexByIDLocked(p.SessionID)
		if idx > 0 {
			a.sessions[idx].Worktree = ""
			a.closeSessionAtLocked(idx)
		}
		a.statusMsg = "kept worktree " + p.Worktree + " · session closed"
	case 'D', 'd':
		if err := workspace.RemoveWorktree(context.Background(), p.RepoDir, p.Worktree); err != nil {
			a.statusMsg = "remove worktree failed: " + err.Error()
			return
		}
		a.wtClosePrompt = nil
		idx := a.sessionIndexByIDLocked(p.SessionID)
		if idx > 0 {
			a.sessions[idx].Worktree = ""
			a.closeSessionAtLocked(idx)
		}
		a.statusMsg = "force-deleted worktree " + p.Worktree
	case 0x1b:
		a.wtClosePrompt = nil
		a.statusMsg = "close cancelled · worktree kept"
	}
}

// --- independent reviewer (<Prefix> r) ---

func (a *muxApp) startReviewLocked() {
	if a.reviewRunning {
		return
	}
	cards := append([]brain.Card(nil), a.brainCards...)
	if a.brainStore != nil {
		if loaded, err := a.brainStore.ListCards(); err == nil {
			cards = loaded
			a.brainCards = loaded
		}
	}
	diff := collectReviewDiff(a.dir)
	prompt := buildReviewPrompt(a.dir, cards, diff)
	harness := strings.TrimSpace(a.reviewerHarness)
	if harness == "" {
		harness = "codex"
	}
	runner := a.reviewerRunner
	a.reviewRunning = true
	a.reviewOutput = ""
	a.reviewSeq++
	seq := a.reviewSeq
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var out string
		var err error
		if runner != nil {
			out, err = runner(ctx, prompt)
		} else {
			out, err = runReviewerCLI(ctx, harness, prompt)
		}
		a.mu.Lock()
		if a.reviewSeq == seq {
			a.reviewRunning = false
			if err != nil {
				a.reviewOutput = "review failed: " + err.Error()
			} else {
				a.reviewOutput = strings.TrimSpace(out)
			}
		}
		a.mu.Unlock()
		a.triggerRedraw()
	}()
}

func collectReviewDiff(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return "(no directory)"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "diff", "HEAD").Output()
	if err != nil {
		out, err = exec.CommandContext(ctx, "git", "-C", dir, "diff").Output()
	}
	if err != nil {
		return "(not a git repository)"
	}
	text := strings.TrimRight(string(out), "\n")
	if strings.TrimSpace(text) == "" {
		return "(no working tree diff)"
	}
	if len(text) > 16<<10 {
		text = truncateText(text, 16<<10) + "\n…[truncated]"
	}
	return text
}

func buildReviewPrompt(dir string, cards []brain.Card, diff string) string {
	var b strings.Builder
	b.WriteString("You are a read-only code reviewer. Do not modify files or run destructive commands.\n")
	b.WriteString("Review the current diff against the project memory cards below. Report concrete risks, bugs and missing tests.\n\n")
	b.WriteString("Repository: " + dir + "\n\nProject memory cards (title + kind + body excerpt):\n")
	if len(cards) == 0 {
		b.WriteString("(none)\n")
	}
	for _, c := range cards {
		body := strings.TrimSpace(c.Body)
		if len(body) > 400 {
			body = truncateText(body, 400)
		}
		fmt.Fprintf(&b, "- [%s] %s: %s\n", c.Kind, c.Title, sanitizeOneLine(body))
	}
	b.WriteString("\nGit diff:/n")
	b.WriteString(diff)
	b.WriteString("\n")
	return b.String()
}

func runReviewerCLI(ctx context.Context, harness, prompt string) (string, error) {
	var cmd *exec.Cmd
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "claude":
		cmd = exec.CommandContext(ctx, "claude", "-p", "--permission-mode", "plan", "--effort", "low")
	case "codex":
		cmd = exec.CommandContext(ctx, "codex", "exec", "--sandbox", "read-only", "--effort", "low", "-")
	default:
		return "", fmt.Errorf("unsupported reviewer CLI %q", harness)
	}
	cmd.Stdin = strings.NewReader(prompt)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("%s", sanitizeOneLine(msg))
	}
	return stdout.String(), nil
}

func truncateText(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}

// --- SGR mouse ---

func (a *muxApp) handleMouseLocked(button, col, row int, release bool) {
	if release {
		return
	}
	if button == mouseWheelUp || button == mouseWheelDown {
		if a.selected < 0 || a.selected >= len(a.sessions) {
			return
		}
		sess := a.sessions[a.selected]
		if sess.VT.InAltScreen() {
			return
		}
		_, _, _, paneRows, _ := a.paneGeometry()
		page := max(1, paneRows-1)
		if button == mouseWheelUp {
			sess.VT.ScrollBy(page)
		} else {
			sess.VT.ScrollBy(-page)
		}
		return
	}
	if button&3 != mouseButtonLeft {
		return
	}
	// Bottom-row three-zone capsule: left toggles sidebar, center memory, right inbox.
	if row == a.rows && row > 0 {
		third := max(1, a.cols/3)
		switch {
		case col <= third:
			a.toggleSidebarLocked()
		case col <= 2*third:
			a.toggleDrawerLocked(drawerBrain)
		default:
			a.toggleDrawerLocked(drawerInbox)
		}
		return
	}
	sidebarW, paneRow, _, paneRows, _ := a.paneGeometry()
	if sidebarW > 0 && col >= 1 && col <= sidebarW && row >= paneRow && row < paneRow+paneRows {
		local := row - paneRow
		base := 1 // " SESSIONS" label row
		if a.backend != nil {
			if _, ok := a.backend.PendingPlan(); ok {
				base++
			}
		}
		idx := local - base
		if idx >= 0 && idx < len(a.sessions) {
			a.selected = idx
			a.sessions[idx].VT.ScrollToBottom()
			if a.unread != nil {
				a.unread[a.sessions[idx].ID] = false
			}
			a.focus = focusTerminal
			a.mode = modeTerminal
			a.resizeAllLocked()
		}
	}
}

func (a *muxApp) observeStatesLocked(sessions []*Session) {
	if a.detectors == nil {
		a.detectors = make(map[string]*StateDetector)
	}
	if a.baseStates == nil {
		a.baseStates = make(map[string]AgentState)
	}
	if a.states == nil {
		a.states = make(map[string]AgentState)
	}
	if a.unread == nil {
		a.unread = make(map[string]bool)
	}
	for i, s := range sessions {
		if s == nil || s.VT == nil {
			continue
		}
		if s.Role == "main" && s.Exited() {
			a.triggerExtractionLocked(s)
		}
		det := a.detectors[s.ID]
		if det == nil {
			det = NewStateDetector()
			a.detectors[s.ID] = det
		}
		_, oscState, oscSummary := s.VT.Meta()
		res := det.Observe(DetectInput{
			Seq:        s.VT.ContentSeq(),
			OSCState:   oscState,
			OSCSummary: oscSummary,
			Bottom:     s.VT.BottomLines(8),
		})
		focused := i == a.selected
		prevBase := a.baseStates[s.ID]
		if prevBase == StateWorking && res.State == StateIdle && !focused {
			a.unread[s.ID] = true
		}
		if focused {
			a.unread[s.ID] = false
		}
		a.baseStates[s.ID] = res.State
		a.states[s.ID] = DisplayState(res.State, focused, a.unread[s.ID])
	}
	if a.dirLock != nil && !a.hasActiveWriteSessionLocked() {
		a.releaseDirLockLocked()
	}
}

func (a *muxApp) drawerWidth(cols int) int {
	if a.drawer == drawerNone || cols < 96 {
		return 0
	}
	return min(44, cols/3)
}

// injectBrainPrompt appends the assembled Project Brain fragment to a harness
// argv only when the profile supports system prompt flags. It never writes to
// the business repository; unsupported profiles receive the argv unchanged.
func (a *muxApp) injectBrainPrompt(argv []string) []string {
	if a.registry == nil || a.brainStore == nil || a.mainProfileID == "" {
		return argv
	}
	p, ok := a.registry.Lookup(a.mainProfileID)
	if !ok || !p.SupportsSystemPrompt() {
		return argv
	}
	res, err := brain.Assemble(brain.AssembleOptions{
		Store:                a.brainStore,
		RepoDir:              a.dir,
		Runtime:              p.ID,
		Branch:               a.branch,
		Now:                  time.Now(),
		SupportsSystemPrompt: true,
	})
	if err != nil || strings.TrimSpace(res.Fragment) == "" {
		return argv
	}
	return p.WithSystemPrompt(argv, res.Fragment)
}

func (a *muxApp) paneGeometry() (sidebarW, paneRow, paneCol, paneRows, paneCols int) {
	cols := max(20, a.cols)
	rows := max(6, a.rows)
	sidebarW = 26
	// Narrow terminals (<80 cols) always hide the sidebar and drawers so the
	// main pane spans the full width without wrapping or cursor overlap.
	if cols < 80 {
		sidebarW = 0
	}
	rightW := a.drawerWidth(cols)
	paneRow = 2 // 1-indexed (row 1 is header)
	paneRows = max(1, rows-1)
	if sidebarW > 0 {
		paneCol = sidebarW + 2 // 1-indexed after divider
		paneCols = max(1, cols-sidebarW-1-rightW)
	} else {
		paneCol = 1
		paneCols = max(1, cols-rightW)
	}
	return
}

func (a *muxApp) baseSessionEnv() []string {
	var env []string
	if a.bridge != nil {
		env = append(env, muxSocketEnv+"="+a.bridge.SocketPath())
	}
	if a.projectID != "" {
		env = append(env, "BEAN_PROJECT_ID="+a.projectID)
	}
	return env
}

func (a *muxApp) run(mainLabel string, mainArgv, mainEnv []string, workers []workerSpec) error {
	fd := int(a.in.Fd())
	cols, rows, err := term.GetSize(int(a.out.Fd()))
	if err != nil || cols <= 0 || rows <= 0 {
		cols, rows = 80, 24
	}
	a.rows, a.cols = rows, cols
	a.initLocalIdentity()
	a.startRemoteStatusPolling()
	a.startBrainStartupSync()
	a.mu.Lock()
	a.acquireInitialDirLockLocked()
	a.mu.Unlock()

	if a.localDispatch {
		bridge, err := StartBridgeServerWithCallbacks(a.backend, a.triggerRedraw, a.deliverCommentToSession)
		if err != nil {
			return fmt.Errorf("start dispatch bridge: %w", err)
		}
		a.bridge = bridge
		defer bridge.Close()
	} else if a.statusMsg == "" {
		a.statusMsg = "registered project: read the control plan with --plan-revision"
	}

	_, _, _, paneRows, paneCols := a.paneGeometry()
	baseEnv := a.baseSessionEnv()
	mainSessionEnv := append(append([]string(nil), mainEnv...), baseEnv...)
	mainArgv = a.injectBrainPrompt(mainArgv)
	mainSess, err := StartSessionWithEnv("main", "main ("+mainLabel+")", "main", a.dir, mainArgv, mainSessionEnv, paneRows, paneCols, a.triggerRedraw)
	if err != nil {
		return err
	}
	a.sessions = append(a.sessions, mainSess)
	for _, w := range workers {
		a.nextWorker++
		id := fmt.Sprintf("w-%d", a.nextWorker)
		workerEnv := append(append([]string(nil), w.env...), baseEnv...)
		ws, err := StartSessionWithEnv(id, w.name, "worker", a.dir, w.argv, workerEnv, paneRows, paneCols, a.triggerRedraw)
		if err != nil {
			a.closeAll()
			return err
		}
		a.sessions = append(a.sessions, ws)
	}
	defer a.closeAll()

	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	suspendTerminal := func() {
		_, _ = io.WriteString(a.out, "\x1b[?1006l\x1b[?1000l\x1b[?25h\x1b[0m\x1b[?1049l")
		_ = term.Restore(fd, oldState)
	}
	resumeTerminal := func() {
		if st, rawErr := term.MakeRaw(fd); rawErr == nil {
			oldState = st
		}
		_, _ = io.WriteString(a.out, "\x1b[?1049h\x1b[2J\x1b[?1000h\x1b[?1006h")
	}
	defer func() {
		_, _ = io.WriteString(a.out, "\x1b[?1006l\x1b[?1000l\x1b[?25h\x1b[0m\x1b[?1049l")
		_ = term.Restore(fd, oldState)
	}()
	_, _ = io.WriteString(a.out, "\x1b[?1049h\x1b[2J\x1b[?1000h\x1b[?1006h")

	winch := make(chan os.Signal, 2)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)

	quitSig := make(chan os.Signal, 1)
	signal.Notify(quitSig, syscall.SIGTERM)
	defer signal.Stop(quitSig)

	keyCh := make(chan []byte, 16)
	stopInput := make(chan struct{})
	defer close(stopInput)
	pump := newInputPump(a.in)
	defer pump.Close()
	go pump.Run(func(data []byte) {
		select {
		case keyCh <- data:
		case <-stopInput:
			return
		}
	}, func() {
		close(keyCh)
	})

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	a.render()

	for {
		select {
		case <-quitSig:
			return nil
		case <-winch:
			if c, r, err := term.GetSize(int(a.out.Fd())); err == nil && c > 0 && r > 0 {
				a.mu.Lock()
				a.rows, a.cols = r, c
				_, _, _, pr, pc := a.paneGeometry()
				for _, s := range a.sessions {
					_ = s.Resize(pr, pc)
				}
				a.mu.Unlock()
				a.render()
			}
		case <-a.redrawCh:
			a.render()
		case <-ticker.C:
			a.render()
		case chunk, ok := <-keyCh:
			if !ok {
				return nil
			}
			if a.handleInput(chunk) {
				return nil
			}
			if req := a.takePendingSSH(); req != nil {
				pump.Pause()
				suspendTerminal()
				runErr := runSSHTakeover(*req, a.in, a.out)
				resumeTerminal()
				pump.Resume()
				if runErr != nil {
					a.mu.Lock()
					a.statusMsg = "SSH attach failed: " + runErr.Error()
					a.mu.Unlock()
				}
			}
			a.render()
		}
	}
}

func (a *muxApp) deliverCommentToSession(taskID, text string) bool {
	a.mu.Lock()
	var target *Session
	for i := len(a.sessions) - 1; i >= 0; i-- {
		if a.sessions[i].ID == taskID {
			target = a.sessions[i]
			break
		}
	}
	a.mu.Unlock()
	if target == nil {
		return false
	}
	line := "# [Comment] " + sanitizeOneLine(text) + "\n"
	return target.WriteInput([]byte(line)) == nil
}

func (a *muxApp) closeAll() {
	a.closeWG.Wait()
	a.mu.Lock()
	if a.remoteStop != nil {
		close(a.remoteStop)
		a.remoteStop = nil
	}
	sessions := append([]*Session(nil), a.sessions...)
	a.sessions = nil
	a.releaseDirLockLocked()
	wtRoot := a.worktreeRoot
	a.worktreeRoot = ""
	a.mu.Unlock()
	preservedDirty := false
	for _, s := range sessions {
		s.Close()
		if s.Worktree == "" {
			continue
		}
		// Non-destructive exit: clean worktrees are removed automatically;
		// dirty/unmerged worktrees are preserved for explicit operator action.
		dirty, unmerged, err := workspace.WorktreeExitStatus(context.Background(), s.Worktree, s.BaseCommit)
		if err == nil && !dirty && !unmerged {
			if rmErr := workspace.RemoveWorktree(context.Background(), a.dir, s.Worktree); rmErr != nil {
				RemoveTaskWorktree(a.dir, s.Worktree)
			}
		} else {
			preservedDirty = true
		}
	}
	if wtRoot != "" && !preservedDirty {
		_ = os.RemoveAll(wtRoot)
	}
}

// handleInput returns true if the user requested to quit.
func (a *muxApp) handleInput(data []byte) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(data) == 0 {
		return false
	}
	a.statusMsg = ""
	wasArmed := a.quitArmed
	a.quitArmed = 0

	// Global quit/detach: Ctrl+Q (0x11). In persistent daemon mode this only
	// detaches the client; foreground mode requires a second consecutive press.
	if len(data) == 1 && data[0] == 0x11 {
		if a.daemonMode {
			a.detachRequested = true
			a.statusMsg = "detaching (background sessions kept running)"
			return false
		}
		if wasArmed == 0x11 {
			return true
		}
		a.quitArmed = 0x11
		a.statusMsg = fmt.Sprintf("press Ctrl+Q again to quit and close %d session(s) · any other key cancels", len(a.sessions))
		return false
	}
	// Second q confirming a prefix-q quit request from terminal focus.
	if wasArmed == 'q' && len(data) == 1 && data[0] == 'q' && a.focus == focusTerminal && a.mode == modeTerminal {
		return true
	}
	if a.wtClosePrompt != nil {
		a.handleWorktreePromptInputLocked(data)
		return false
	}
	if a.dirPrompt != nil {
		return a.handleDirPromptInputLocked(data)
	}
	if btn, col, row, release, ok := parseSGRMouse(data); ok {
		a.handleMouseLocked(btn, col, row, release)
		return false
	}

	if a.mode == modeCopy {
		if string(data) == "\x1b" || string(data) == "q" {
			a.mode = modeTerminal
		}
		return false
	}

	prefix := a.effectivePrefixKey()
	if a.focus == focusTerminal || a.focus == focusSidebar {
		if a.mode == modePrefix {
			return a.handlePrefixInputLocked(data, wasArmed)
		}
		if a.mode == modeTerminal || a.mode == modeNavigate {
			if data[0] == prefix {
				if len(data) == 1 {
					a.mode = modePrefix
					return false
				}
				a.mode = modePrefix
				return a.handlePrefixInputLocked(data[1:], wasArmed)
			}
		}
		// Inbox review drawer: Enter approves, E opens $EDITOR, Esc discards.
		if a.mode == modeTerminal && a.focus == focusTerminal && a.drawer == drawerInbox && len(data) == 1 {
			switch data[0] {
			case '\r', '\n':
				if len(a.pending) > 0 {
					a.approvePendingLocked()
					return false
				}
			case 'E':
				if len(a.pending) > 0 {
					a.editPendingLocked()
					return false
				}
			case 0x1b:
				if len(a.pending) > 0 {
					a.discardPendingLocked()
					return false
				}
			}
		}
		// Esc closes an open drawer before returning to the session.
		if a.mode == modeTerminal && a.focus == focusTerminal && a.drawer != drawerNone && string(data) == "\x1b" {
			a.drawer = drawerNone
			a.resizeAllLocked()
			return false
		}
	}

	quit := a.handleFocusInputLocked(data, wasArmed)
	a.syncModeLocked()
	return quit
}

// handlePrefixInputLocked handles keys pressed after <Prefix>. Any target key
// or Esc finishes prefix mode and returns to modeTerminal/modeNavigate.
func (a *muxApp) handlePrefixInputLocked(data []byte, wasArmed byte) bool {
	prefix := a.effectivePrefixKey()
	for i := 0; i < len(data); i++ {
		b := data[i]
		if a.mode != modePrefix {
			if a.focus == focusTerminal {
				a.writeTerminalInputLocked(data[i:])
			}
			return false
		}
		switch b {
		case prefix:
			// Pressing <Prefix> twice passes one literal prefix byte through.
			a.writeTerminalInputLocked([]byte{prefix})
			a.mode = modeTerminal
		case 0x1b:
			if a.drawer != drawerNone {
				a.drawer = drawerNone
				a.resizeAllLocked()
			}
			a.mode = modeTerminal
			if a.focus == focusSidebar {
				a.focus = focusTerminal
				a.resizeAllLocked()
			}
		case 'c':
			a.pickerIdx = 0
			a.focus = focusNewSession
			a.mode = modeNavigate
			a.resizeAllLocked()
		case '1', '2', '3', '4', '5', '6', '7', '8', '9':
			idx := int(b - '1')
			if idx < len(a.sessions) {
				a.selected = idx
				a.sessions[idx].VT.ScrollToBottom()
				if a.unread != nil {
					a.unread[a.sessions[idx].ID] = false
				}
			}
			a.focus = focusTerminal
			a.mode = modeTerminal
			a.resizeAllLocked()
		case 's':
			a.toggleSidebarLocked()
		case 'm':
			a.toggleDrawerLocked(drawerBrain)
			a.mode = modeTerminal
		case 'i':
			a.toggleDrawerLocked(drawerInbox)
			a.mode = modeTerminal
		case 'r':
			wasReview := a.drawer == drawerReview
			a.toggleDrawerLocked(drawerReview)
			if !wasReview && a.drawer == drawerReview {
				a.startReviewLocked()
			}
			a.mode = modeTerminal
		case 'q':
			a.mode = modeTerminal
			if a.daemonMode {
				a.detachRequested = true
				a.statusMsg = "detaching (background sessions kept running)"
				return false
			}
			if wasArmed == 'q' {
				return true
			}
			a.quitArmed = 'q'
			a.statusMsg = fmt.Sprintf("press q again to quit and close %d session(s) · any other key cancels", len(a.sessions))
			return false
		default:
			a.mode = modeTerminal
		}
	}
	a.syncModeLocked()
	return false
}

func (a *muxApp) toggleSidebarLocked() {
	if a.focus == focusSidebar {
		a.focus = focusTerminal
		a.mode = modeTerminal
	} else {
		if a.selected >= 0 && a.selected < len(a.sessions) {
			a.sessions[a.selected].VT.ScrollToBottom()
		}
		a.focus = focusSidebar
		a.mode = modeNavigate
	}
	a.resizeAllLocked()
}

func (a *muxApp) toggleDrawerLocked(kind drawerKind) {
	if a.drawer == kind {
		a.drawer = drawerNone
	} else {
		a.drawer = kind
		if kind == drawerBrain {
			a.refreshBrainDrawerLocked()
		}
		if kind == drawerInbox {
			a.refreshPendingLocked()
		}
	}
	a.resizeAllLocked()
}

func (a *muxApp) writeTerminalInputLocked(data []byte) {
	if a.selected >= 0 && a.selected < len(a.sessions) {
		sess := a.sessions[a.selected]
		if !a.handleTerminalScrollLocked(sess, data) {
			_ = sess.WriteInput(data)
		}
	}
}

func (a *muxApp) syncModeLocked() {
	if a.mode == modePrefix {
		return
	}
	if a.focus == focusTerminal {
		if a.mode == modeNavigate {
			a.mode = modeTerminal
		}
	} else if a.mode == modeTerminal {
		a.mode = modeNavigate
	}
}

func (a *muxApp) handleFocusInputLocked(data []byte, wasArmed byte) bool {
	switch a.focus {
	case focusTerminal:
		a.writeTerminalInputLocked(data)
		return false

	case focusSidebar:
		return a.handleSidebarInputLocked(data, wasArmed)

	case focusNewSession:
		a.handlePickerInputLocked(data)
		return false

	case focusConfirmPlan:
		a.handleConfirmPlanInputLocked(data)
		return false

	case focusCommentTask:
		a.handleCommentTaskInputLocked(data)
		return false

	case focusInspectTask:
		a.handleInspectTaskInputLocked(data)
		return false
	}
	return false
}

// handleTerminalScrollLocked consumes scrollback navigation keys when the
// active session has scrolled-up history. Any other key exits scrollback and
// falls through to the session so typing resumes live output.
func (a *muxApp) handleTerminalScrollLocked(sess *Session, data []byte) bool {
	s := string(data)
	vt := sess.VT
	_, _, _, paneRows, _ := a.paneGeometry()
	page := max(1, paneRows-1)
	if s == seqPageUp || s == seqShiftPageUp {
		if vt.InAltScreen() || vt.ScrollbackLen() == 0 {
			return false
		}
		vt.ScrollBy(page)
		return true
	}
	if vt.ScrollOffset() == 0 {
		return false
	}
	switch s {
	case seqPageDown, seqShiftPageDown:
		vt.ScrollBy(-page)
	case seqArrowUp:
		vt.ScrollBy(1)
	case seqArrowDown:
		vt.ScrollBy(-1)
	case seqHome, "\x1b[1~", "\x1b[7~":
		vt.ScrollToTop()
	case seqEnd, "\x1b[4~", "\x1b[8~":
		vt.ScrollToBottom()
	case "\x1b", "q", "\r", "\n":
		vt.ScrollToBottom()
	default:
		vt.ScrollToBottom()
		return false
	}
	return true
}

func (a *muxApp) handleSidebarInputLocked(data []byte, quitArmed byte) bool {
	s := string(data)
	switch s {
	case "q":
		if quitArmed == 'q' {
			return true
		}
		a.quitArmed = 'q'
		a.statusMsg = fmt.Sprintf("press q again to quit and close %d session(s) · any other key cancels", len(a.sessions))
		return false
	case "D":
		if a.daemonMode {
			a.detachRequested = true
			return false
		}
		a.statusMsg = "detach is only available in daemon mode (`bean mux daemon`)"
	case "\r", "\n", "\x1b":
		if a.selected >= 0 && a.selected < len(a.sessions) {
			a.sessions[a.selected].VT.ScrollToBottom()
		}
		a.focus = focusTerminal
		a.resizeAllLocked()
	case "j", seqArrowDown:
		if a.selected < len(a.sessions)-1 {
			a.selected++
			a.sessions[a.selected].VT.ScrollToBottom()
		}
	case "k", seqArrowUp:
		if a.selected > 0 {
			a.selected--
			a.sessions[a.selected].VT.ScrollToBottom()
		}
	case "m":
		a.selected = 0
		if len(a.sessions) > 0 {
			a.sessions[0].VT.ScrollToBottom()
		}
		a.focus = focusTerminal
		a.resizeAllLocked()
	case "c":
		if _, ok := a.backend.PendingPlan(); ok {
			a.confirmIdx = 0
			a.focus = focusConfirmPlan
		} else {
			a.statusMsg = "no pending dispatch plan"
		}
	case "i":
		if a.selected > 0 && a.selected < len(a.sessions) {
			sess := a.sessions[a.selected]
			if _, ok := a.backend.TaskRecord(sess.ID); ok {
				a.commentTaskID = sess.ID
				a.commentBuf = ""
				a.focus = focusCommentTask
			} else {
				a.statusMsg = "select a dispatched task to comment"
			}
		} else {
			a.statusMsg = "select a worker task to comment"
		}
	case "d":
		if a.selected > 0 && a.selected < len(a.sessions) {
			sess := a.sessions[a.selected]
			if _, ok := a.backend.TaskRecord(sess.ID); ok {
				a.openTaskInspectLocked(sess)
			} else {
				a.statusMsg = "select a dispatched task to inspect/accept"
			}
		} else {
			a.statusMsg = "select a worker task to inspect/accept"
		}
	case "n":
		a.pickerIdx = 0
		a.focus = focusNewSession
	case "x":
		a.requestCloseSessionLocked()
	case "t":
		a.requestRemoteTakeoverLocked()
	}
	return false
}

func (a *muxApp) openTaskInspectLocked(sess *Session) {
	a.inspectTaskID = sess.ID
	a.inspectSession = sess
	a.inspectDiffStat = ""
	a.inspectPatch = ""
	a.inspectReady = false
	a.inspectScroll = 0
	a.focus = focusInspectTask
	if task, ok := a.backend.TaskRecord(sess.ID); !ok || task.PlanID != sess.PlanID || sess.Worktree == "" || sess.BaseCommit == "" {
		a.inspectDiffStat = "no patch from the current task attempt"
	} else {
		if stat, patch, err := WorktreeDiffFrom(sess.Worktree, sess.BaseCommit); err == nil {
			a.inspectDiffStat = stat
			a.inspectPatch = patch
			a.inspectReady = true
		} else {
			a.inspectDiffStat = "diff error: " + err.Error()
		}
	}
}

func (a *muxApp) handleCommentTaskInputLocked(data []byte) {
	for _, r := range string(data) {
		switch r {
		case 0x1b: // Esc
			a.focus = focusSidebar
			return
		case '\r', '\n':
			text := strings.TrimSpace(a.commentBuf)
			if text == "" {
				a.statusMsg = "comment cannot be empty"
				a.focus = focusSidebar
				return
			}
			delivered := false
			for i := len(a.sessions) - 1; i >= 0; i-- {
				if a.sessions[i].ID == a.commentTaskID {
					line := "# [Comment] " + sanitizeOneLine(text) + "\n"
					delivered = a.sessions[i].WriteInput([]byte(line)) == nil
					break
				}
			}
			if _, err := a.backend.AddComment(a.commentTaskID, "user", text, delivered); err != nil {
				a.statusMsg = err.Error()
			} else if delivered {
				a.statusMsg = "comment delivered to " + a.commentTaskID
			} else {
				a.statusMsg = "comment saved for " + a.commentTaskID
			}
			a.commentBuf = ""
			a.focus = focusTerminal
			a.resizeAllLocked()
			return
		case 0x7f, 0x08: // Backspace
			if len(a.commentBuf) > 0 {
				runes := []rune(a.commentBuf)
				a.commentBuf = string(runes[:len(runes)-1])
			}
		default:
			if r >= 0x20 {
				a.commentBuf += string(r)
			}
		}
	}
}

func (a *muxApp) handleInspectTaskInputLocked(data []byte) {
	rec, ok := a.backend.TaskRecord(a.inspectTaskID)
	if !ok || a.inspectSession == nil || a.inspectSession.PlanID != rec.PlanID {
		a.statusMsg = "task changed; reopen its current delivery"
		a.focus = focusSidebar
		return
	}
	_, _, _, paneRows, _ := a.paneGeometry()
	body := inspectDiffLines(a.inspectDiffStat, a.inspectPatch)
	bodyRows := inspectBodyRows(rec, paneRows)
	maxScroll := max(0, len(body)-bodyRows)
	a.inspectScroll = clampInt(a.inspectScroll, 0, maxScroll)
	page := max(1, bodyRows-1)
	switch string(data) {
	case seqPageDown, seqShiftPageDown:
		a.inspectScroll = min(maxScroll, a.inspectScroll+page)
		return
	case seqPageUp, seqShiftPageUp:
		a.inspectScroll = max(0, a.inspectScroll-page)
		return
	case "j", seqArrowDown:
		a.inspectScroll = min(maxScroll, a.inspectScroll+1)
		return
	case "k", seqArrowUp:
		a.inspectScroll = max(0, a.inspectScroll-1)
		return
	case "g", seqHome, "\x1b[1~", "\x1b[7~":
		a.inspectScroll = 0
		return
	case "G", seqEnd, "\x1b[4~", "\x1b[8~":
		a.inspectScroll = maxScroll
		return
	}
	switch string(data) {
	case "\x1b", "q":
		a.focus = focusSidebar
	case "i":
		a.commentTaskID = rec.Task.ID
		a.commentBuf = ""
		a.focus = focusCommentTask
	case "r":
		req, err := a.backend.ToggleActiveTaskReview(rec.Task.ID)
		if err != nil {
			a.statusMsg = err.Error()
		} else if req {
			a.statusMsg = rec.Task.ID + ": review enabled"
		} else {
			a.statusMsg = rec.Task.ID + ": review-free"
		}
	case "v":
		if err := a.verifyInspectedPatchLocked(); err != nil {
			a.statusMsg = err.Error()
			return
		}
		if err := a.backend.MarkReviewed(rec.PlanID, rec.Task.ID, a.inspectPatch, "operator reviewed"); err != nil {
			a.statusMsg = err.Error()
		} else {
			a.statusMsg = rec.Task.ID + ": marked reviewed"
		}
	case "y", "a":
		if err := a.verifyInspectedPatchLocked(); err != nil {
			a.statusMsg = err.Error()
			return
		}
		var receipt DeliveryReceipt
		downstream, err := a.backend.AcceptTask(rec.PlanID, rec.Task.ID, a.inspectDiffStat, a.inspectPatch, func(upstreamPatches []string) error {
			landed, err := DeliverPatchSafely(a.dir, rec.PlanID, rec.Task.ID, upstreamPatches, a.inspectPatch)
			if err != nil {
				return fmt.Errorf("delivery error: %w", err)
			}
			receipt = landed
			return nil
		})
		if err != nil {
			a.statusMsg = err.Error()
			return
		}

		receipt.DiffStat = a.inspectDiffStat
		if len(a.sessions) > 0 {
			summary := FormatMainDeliverySummary(receipt)
			receipt.SummarySent = a.sessions[0].WriteInput([]byte(summary)) == nil
		}
		_ = a.backend.RecordDelivery(receipt)
		deliveryNote := "no file changes"
		switch receipt.Mode {
		case DeliveryWorkingTree:
			deliveryNote = "applied to working tree"
		case DeliveryBranch:
			deliveryNote = "saved to branch " + receipt.Branch
		}

		if len(downstream) > 0 {
			launched, launchErr := a.launchTasksLocked(rec.PlanID, downstream)
			if launchErr != nil {
				a.statusMsg = fmt.Sprintf("accepted %s (%s); downstream error: %v", rec.Task.ID, deliveryNote, launchErr)
			} else {
				a.statusMsg = fmt.Sprintf("accepted %s (%s); started %d next task(s)", rec.Task.ID, deliveryNote, launched)
			}
		} else {
			a.statusMsg = fmt.Sprintf("accepted %s (%s)", rec.Task.ID, deliveryNote)
		}
		a.focus = focusTerminal
		a.resizeAllLocked()
	}
}

func (a *muxApp) verifyInspectedPatchLocked() error {
	if !a.inspectReady {
		return errors.New("reopen the delivery to load an inspected patch")
	}
	sess := a.inspectSession
	_, patch, err := WorktreeDiffFrom(sess.Worktree, sess.BaseCommit)
	if err != nil {
		return fmt.Errorf("verify inspected patch: %w", err)
	}
	if patch != a.inspectPatch {
		return errors.New("delivery changed; reopen and inspect the new patch")
	}
	return nil
}

func (a *muxApp) handleConfirmPlanInputLocked(data []byte) {
	plan, ok := a.backend.PendingPlan()
	if !ok {
		a.focus = focusSidebar
		return
	}
	switch string(data) {
	case "\x1b", "q":
		a.focus = focusSidebar
	case "j", "\x1b[B":
		if a.confirmIdx < len(plan.Tasks)-1 {
			a.confirmIdx++
		}
	case "k", "\x1b[A":
		if a.confirmIdx > 0 {
			a.confirmIdx--
		}
	case "r":
		if a.confirmIdx >= 0 && a.confirmIdx < len(plan.Tasks) {
			if _, err := a.backend.ToggleTaskReview(plan.ID, plan.Tasks[a.confirmIdx].ID); err != nil {
				a.statusMsg = err.Error()
			}
		}
	case "n":
		if _, err := a.backend.RejectPlan(plan.ID); err != nil {
			a.statusMsg = err.Error()
		} else {
			a.statusMsg = "rejected " + plan.ID
		}
		a.focus = focusTerminal
		a.resizeAllLocked()
	case "y":
		approved, err := a.backend.ApprovePlan(plan.ID)
		if err != nil {
			a.statusMsg = err.Error()
			a.focus = focusSidebar
			return
		}
		launched, launchErr := a.launchTasksLocked(approved.ID, approved.ReadyTasks(nil))
		if launchErr != nil {
			a.statusMsg = "dispatch error: " + launchErr.Error()
		} else {
			a.statusMsg = fmt.Sprintf("approved %s: launched %d worker(s)", approved.ID, launched)
		}
		a.focus = focusTerminal
		a.resizeAllLocked()
	}
}

func (a *muxApp) launchTasksLocked(planID string, tasks []DispatchTask) (int, error) {
	if len(tasks) == 0 {
		return 0, nil
	}
	if a.worktreeRoot == "" {
		root, err := os.MkdirTemp("", "bean-mux-wt-")
		if err != nil {
			return 0, err
		}
		_ = os.Chmod(root, 0700)
		a.worktreeRoot = root
	}
	planDir := filepath.Join(a.worktreeRoot, planID)
	if err := os.MkdirAll(planDir, 0700); err != nil {
		return 0, err
	}
	_, _, _, pr, pc := a.paneGeometry()
	baseEnv := a.baseSessionEnv()
	launched := 0
	for _, task := range tasks {
		wtPath, err := CreateTaskWorktree(a.dir, planDir, task.ID)
		if err != nil {
			return launched, err
		}
		upstreamPatches := a.backend.UpstreamPatchesFor(task.ID)
		if err := CommitUpstreamPatches(wtPath, upstreamPatches); err != nil {
			RemoveTaskWorktree(a.dir, wtPath)
			return launched, err
		}
		baseCommit, err := WorktreeHead(wtPath)
		if err != nil {
			RemoveTaskWorktree(a.dir, wtPath)
			return launched, err
		}
		reg := a.registry
		if reg == nil {
			reg = NewHarnessRegistry()
		}
		workerLabel, argv, harnessEnv, err := reg.Resolve(task.Worker, exec.LookPath)
		if err != nil {
			RemoveTaskWorktree(a.dir, wtPath)
			return launched, err
		}
		reviewVal := "0"
		if task.RequireReview {
			reviewVal = "1"
		}
		extra := append(append([]string(nil), harnessEnv...), baseEnv...)
		extra = append(extra,
			"BEAN_TASK_ID="+task.ID,
			"BEAN_TASK_TITLE="+task.Title,
			"BEAN_TASK_BRIEF="+task.Brief,
			"BEAN_WORKTREE_DIR="+wtPath,
			"BEAN_REQUIRE_REVIEW="+reviewVal,
		)
		a.nextWorker++
		sess, err := StartSessionWithEnv(task.ID, task.ID+" ("+workerLabel+")", "worker", wtPath, argv, extra, pr, pc, a.triggerRedraw)
		if err != nil {
			RemoveTaskWorktree(a.dir, wtPath)
			return launched, err
		}
		sess.Worktree = wtPath
		sess.PlanID = planID
		sess.BaseCommit = baseCommit
		a.sessions = append(a.sessions, sess)
		_ = a.backend.MarkTaskRunning(task.ID)
		if launched == 0 {
			a.selected = len(a.sessions) - 1
		}
		launched++
	}
	return launched, nil
}

func (a *muxApp) handlePickerInputLocked(data []byte) {
	s := string(data)
	switch s {
	case "\x1b", "q":
		a.focus = focusSidebar
	case "j", "\x1b[B":
		if a.pickerIdx < len(a.discovered)-1 {
			a.pickerIdx++
		}
	case "k", "\x1b[A":
		if a.pickerIdx > 0 {
			a.pickerIdx--
		}
	case "\r", "\n":
		if a.pickerIdx >= 0 && a.pickerIdx < len(a.discovered) {
			cli := a.discovered[a.pickerIdx]
			if strings.TrimSpace(a.dir) != "" && a.hasActiveWriteSessionLocked() {
				a.dirPrompt = &dirConflictPrompt{cli: cli}
				a.statusMsg = "directory already has an active write session"
				return
			}
			a.nextWorker++
			id := fmt.Sprintf("w-%d", a.nextWorker)
			name := fmt.Sprintf("%s-%d", cli.Label, a.nextWorker)
			if _, err := a.startSessionInDirLocked(id, name, a.dir, "", cli); err != nil {
				a.statusMsg = "start failed: " + err.Error()
				a.focus = focusSidebar
			}
		}
	}
}

func (a *muxApp) resizeAllLocked() {
	_, _, _, pr, pc := a.paneGeometry()
	for _, s := range a.sessions {
		_ = s.Resize(pr, pc)
	}
}

func (a *muxApp) render() {
	if a.out == nil {
		return
	}
	_, _ = io.WriteString(a.out, a.renderFrame())
}

func (a *muxApp) renderFrame() string {
	a.mu.Lock()
	rows, cols := a.rows, a.cols
	sidebarW, paneRow, paneCol, paneRows, paneCols := a.paneGeometry()
	focus := a.focus
	mode := a.mode
	drawer := a.drawer
	rightW := a.drawerWidth(cols)
	selected := a.selected
	pickerIdx := a.pickerIdx
	confirmIdx := a.confirmIdx
	commentTaskID := a.commentTaskID
	commentBuf := a.commentBuf
	inspectTaskID := a.inspectTaskID
	inspectDiffStat := a.inspectDiffStat
	inspectPatch := a.inspectPatch
	inspectScroll := a.inspectScroll
	statusMsg := a.statusMsg
	daemonMode := a.daemonMode
	remoteStatuses := append([]domain.WorkflowRunStatusView(nil), a.remoteStatuses...)
	remoteBell := a.remoteBell
	a.remoteBell = false
	sessions := append([]*Session(nil), a.sessions...)
	discovered := append([]DiscoveredCLI(nil), a.discovered...)
	a.observeStatesLocked(sessions)
	states := make(map[string]AgentState, len(a.states))
	for id, st := range a.states {
		states[id] = st
	}
	brainCards := append([]brain.Card(nil), a.brainCards...)
	pending := append([]brain.PendingCard(nil), a.pending...)
	pendingIdx := a.pendingIdx
	reviewOutput := a.reviewOutput
	reviewRunning := a.reviewRunning
	dirPrompt := a.dirPrompt
	wtPrompt := a.wtClosePrompt
	var brainReceipt *brain.ContextReceipt
	if a.brainReceipt != nil {
		r := *a.brainReceipt
		brainReceipt = &r
	}
	projectName := a.project
	a.mu.Unlock()

	pendingPlan, hasPending := a.backend.PendingPlan()
	allTasks := a.backend.ListTasks()

	var active *Session
	if selected >= 0 && selected < len(sessions) {
		active = sessions[selected]
	}
	scrollOffset, scrollback := 0, 0
	if focus == focusTerminal && active != nil {
		scrollOffset = active.VT.ScrollOffset()
		scrollback = active.VT.ScrollbackLen()
	}

	var b strings.Builder
	b.Grow(rows * cols * 2)
	b.WriteString("\x1b[?25l") // hide cursor during paint

	// Row 1: Minimalist Header Bar
	b.WriteString("\x1b[1;1H\x1b[0m\x1b[7m")
	activeLabel := "none"
	if active != nil {
		st, sum := active.Status()
		if sum != "" {
			activeLabel = fmt.Sprintf("%s (%s: %s)", active.Name, st, sum)
		} else {
			activeLabel = fmt.Sprintf("%s (%s)", active.Name, st)
		}
	}
	focusTag := "TERM"
	switch focus {
	case focusSidebar, focusNewSession:
		focusTag = "SIDEBAR"
	case focusConfirmPlan:
		focusTag = "CONFIRM"
	case focusCommentTask:
		focusTag = "COMMENT"
	case focusInspectTask:
		focusTag = "INSPECT"
	}
	quitHint := "^Q quit"
	if daemonMode {
		quitHint = "^Q detach"
	}
	header := fmt.Sprintf(" bean · %s  │  %s  │  [%s]  ^G sidebar · %s", a.project, activeLabel, focusTag, quitHint)
	if scrollOffset > 0 {
		header = fmt.Sprintf(" bean · %s  │  SCROLL %d/%d  │  PgUp more · PgDn/End live · %s", a.project, scrollOffset, scrollback, quitHint)
	}
	if hasPending && focus != focusConfirmPlan {
		header = fmt.Sprintf(" bean · %s  │  ! PLAN PENDING (%d)  │  ^G then c to confirm", a.project, len(pendingPlan.Tasks))
	}
	if statusMsg != "" {
		header = fmt.Sprintf(" bean · %s  │  %s", a.project, sanitizeOneLine(statusMsg))
	}
	b.WriteString(padClipASCII(header, cols))
	b.WriteString("\x1b[0m")

	// Prepare sidebar lines
	var sidebarLines []string
	if sidebarW > 0 {
		sidebarLines = buildSidebar(sidebarW, paneRows, sessions, allTasks, selected, focus, pickerIdx, discovered, a.branch, hasPending, quitHint, states, remoteStatuses)
	}

	// Render right pane: modal card or active terminal snapshot
	var rightLines []string
	var snap VTSnapshot
	switch focus {
	case focusConfirmPlan:
		if hasPending {
			rightLines = renderConfirmPlanLines(pendingPlan, confirmIdx, paneRows, paneCols)
		}
	case focusCommentTask:
		rec, _ := a.backend.TaskRecord(commentTaskID)
		rightLines = renderCommentTaskLines(rec, commentBuf, paneRows, paneCols)
	case focusInspectTask:
		rec, _ := a.backend.TaskRecord(inspectTaskID)
		rightLines = renderInspectTaskLines(rec, inspectDiffStat, inspectPatch, inspectScroll, paneRows, paneCols)
	default:
		if active != nil {
			snap = active.VT.SnapshotView()
			rightLines = snap.Lines
		}
	}

	for r := 0; r < paneRows; r++ {
		termRow := paneRow + r
		if sidebarW > 0 {
			fmt.Fprintf(&b, "\x1b[%d;1H\x1b[0m", termRow)
			if r < len(sidebarLines) {
				b.WriteString(sidebarLines[r])
			} else {
				b.WriteString(strings.Repeat(" ", sidebarW))
			}
			if focus != focusTerminal {
				b.WriteString("\x1b[0;36m│\x1b[0m")
			} else {
				b.WriteString("\x1b[0;90m│\x1b[0m")
			}
		}
		fmt.Fprintf(&b, "\x1b[%d;%dH\x1b[0m", termRow, paneCol)
		if r < len(rightLines) {
			b.WriteString(rightLines[r])
		} else {
			b.WriteString(strings.Repeat(" ", paneCols))
		}
		b.WriteString("\x1b[0m\x1b[K")
	}

	// Optional right-side drawer (only when wide enough).
	if rightW > 0 && drawer != drawerNone {
		drawerCol := cols - rightW + 1
		contentW := max(1, rightW-1)
		drawerLines := buildDrawerLines(drawer, contentW, paneRows, projectName, brainCards, brainReceipt, pending, pendingIdx, reviewOutput, reviewRunning)
		for r := 0; r < paneRows; r++ {
			termRow := paneRow + r
			fmt.Fprintf(&b, "\x1b[%d;%dH\x1b[0m\x1b[90m│\x1b[0m", termRow, drawerCol)
			if r < len(drawerLines) {
				b.WriteString(drawerLines[r])
			} else {
				b.WriteString(strings.Repeat(" ", contentW))
			}
			b.WriteString("\x1b[0m\x1b[K")
		}
	}

	// Bottom row overlays: worktree close confirmation > directory conflict >
	// prefix key hint. The terminal grid itself remains intact.
	switch {
	case wtPrompt != nil:
		hint := " ⚠ Worktree " + wtPrompt.Reason + "：[K] 保留 / [D] 强制删除 / [Esc] 取消"
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[0m\x1b[1;33m%s\x1b[0m\x1b[K", rows, padClipASCII(hint, cols))
	case dirPrompt != nil:
		hint := " " + workspace.FormatDirConflictPrompt()
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[0m\x1b[1;33m%s\x1b[0m\x1b[K", rows, padClipASCII(hint, cols))
	case mode == modePrefix:
		hint := " PREFIX  c 新建 · 1-9 切会话 · s 侧栏 · m 记忆 · i 待收 · r 审查 · q 分离 · esc 取消"
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[0m\x1b[7m%s\x1b[0m\x1b[K", rows, padClipASCII(hint, cols))
	}

	// Restore real cursor inside right pane when terminal is focused
	if focus == focusTerminal && active != nil && snap.ShowCursor && snap.ScrollOffset == 0 {
		curR := paneRow + clampInt(snap.CursorRow, 0, paneRows-1)
		curC := paneCol + clampInt(snap.CursorCol, 0, paneCols-1)
		fmt.Fprintf(&b, "\x1b[%d;%dH\x1b[?25h", curR, curC)
	}
	if remoteBell {
		b.WriteByte('\a')
	}

	return b.String()
}

func renderConfirmPlanLines(plan DispatchPlan, selected, rows, cols int) []string {
	lines := make([]string, 0, rows)
	add := func(styled string) {
		if len(lines) < rows {
			lines = append(lines, styled)
		}
	}
	add("\x1b[1;33m" + padClipASCII(" CONFIRM DISPATCH PLAN · "+plan.ID, cols) + "\x1b[0m")
	add(padClipASCII(" Goal: "+sanitizeOneLine(plan.Goal), cols))
	add("\x1b[90m" + strings.Repeat("─", cols) + "\x1b[0m")
	for i, t := range plan.Tasks {
		deps := "parallel"
		if len(t.DependsOn) > 0 {
			deps = "after " + strings.Join(t.DependsOn, ",")
		}
		review := "review:off"
		if t.RequireReview {
			review = "review:on"
		}
		prefix := "  "
		if i == selected {
			prefix = "▸ "
		}
		row := fmt.Sprintf("%s%s → %s  [%s · %s]  %s", prefix, t.ID, t.Worker, deps, review, sanitizeOneLine(t.Title))
		if i == selected {
			add("\x1b[7m" + padClipASCII(row, cols) + "\x1b[0m")
		} else {
			add(padClipASCII(row, cols))
		}
	}
	for len(lines) < rows-2 {
		add(strings.Repeat(" ", cols))
	}
	add("\x1b[90m" + strings.Repeat("─", cols) + "\x1b[0m")
	add("\x1b[1;36m" + padClipASCII(" [y] Approve & Launch  [r] Toggle Review  [n] Reject  [Esc] Back", cols) + "\x1b[0m")
	return lines
}

func renderCommentTaskLines(rec TaskRuntime, buf string, rows, cols int) []string {
	lines := make([]string, 0, rows)
	add := func(styled string) {
		if len(lines) < rows {
			lines = append(lines, styled)
		}
	}
	add("\x1b[1;36m" + padClipASCII(" COMMENT ON TASK · "+rec.Task.ID, cols) + "\x1b[0m")
	add(padClipASCII(" Title: "+sanitizeOneLine(rec.Task.Title), cols))
	add("\x1b[90m" + strings.Repeat("─", cols) + "\x1b[0m")
	if len(rec.Comments) == 0 {
		add("\x1b[90m" + padClipASCII(" (no comments yet)", cols) + "\x1b[0m")
	} else {
		for _, c := range rec.Comments {
			add(padClipASCII(fmt.Sprintf(" [%s] %s", c.Author, sanitizeOneLine(c.Text)), cols))
		}
	}
	for len(lines) < rows-3 {
		add(strings.Repeat(" ", cols))
	}
	add("\x1b[90m" + strings.Repeat("─", cols) + "\x1b[0m")
	add("\x1b[7m" + padClipASCII(" > "+sanitizeOneLine(buf)+"_", cols) + "\x1b[0m")
	add("\x1b[90m" + padClipASCII(" [Enter] Send Comment to Worker   [Esc] Cancel", cols) + "\x1b[0m")
	return lines
}

// inspectBodyRows returns how many scrollable body lines fit in the inspect
// view. The header is title, task title, optional last comment, and divider;
// the footer is divider and key hints.
func inspectBodyRows(rec TaskRuntime, rows int) int {
	header := 3
	if len(rec.Comments) > 0 {
		header++
	}
	return max(1, rows-header-2)
}

// inspectDiffLines builds the scrollable diffstat + patch preview body.
func inspectDiffLines(diffStat, patch string) []string {
	lines := make([]string, 0, 8)
	if strings.TrimSpace(diffStat) == "" {
		lines = append(lines, " (no file changes in worktree yet)")
	} else {
		for _, dl := range strings.Split(diffStat, "\n") {
			lines = append(lines, " "+sanitizeOneLine(dl))
		}
	}
	if strings.TrimSpace(patch) != "" {
		lines = append(lines, " --- diff preview ---")
		trimmed := strings.TrimSuffix(patch, "\n")
		for _, pl := range strings.Split(trimmed, "\n") {
			lines = append(lines, " "+sanitizeOneLine(pl))
		}
	}
	return lines
}

func renderInspectTaskLines(rec TaskRuntime, diffStat, patch string, scroll, rows, cols int) []string {
	lines := make([]string, 0, rows)
	add := func(styled string) {
		if len(lines) < rows {
			lines = append(lines, styled)
		}
	}
	reviewLabel := "review:off"
	if rec.Task.RequireReview {
		if rec.Reviewed && rec.reviewedPatchDigest == domain.Hash([]byte(patch)) {
			reviewLabel = "review:done"
		} else {
			reviewLabel = "review:required"
		}
	}
	body := inspectDiffLines(diffStat, patch)
	bodyRows := inspectBodyRows(rec, rows)
	maxScroll := max(0, len(body)-bodyRows)
	scroll = clampInt(scroll, 0, maxScroll)
	title := fmt.Sprintf(" INSPECT & ACCEPT · %s [%s · %s]", rec.Task.ID, rec.Phase, reviewLabel)
	if len(body) > bodyRows {
		title += fmt.Sprintf("  · lines %d-%d/%d (PgUp/PgDn)", scroll+1, min(len(body), scroll+bodyRows), len(body))
	}
	add("\x1b[1;32m" + padClipASCII(title, cols) + "\x1b[0m")
	add(padClipASCII(" Title: "+sanitizeOneLine(rec.Task.Title), cols))
	if len(rec.Comments) > 0 {
		last := rec.Comments[len(rec.Comments)-1]
		add("\x1b[36m" + padClipASCII(" Last comment: "+sanitizeOneLine(last.Text), cols) + "\x1b[0m")
	}
	add("\x1b[90m" + strings.Repeat("─", cols) + "\x1b[0m")
	for i := 0; i < bodyRows; i++ {
		idx := scroll + i
		if idx >= len(body) {
			add(strings.Repeat(" ", cols))
			continue
		}
		line := body[idx]
		styled := padClipASCII(line, cols)
		if line == " (no file changes in worktree yet)" || line == " --- diff preview ---" {
			styled = "\x1b[90m" + styled + "\x1b[0m"
		}
		add(styled)
	}
	for len(lines) < rows-2 {
		add(strings.Repeat(" ", cols))
	}
	add("\x1b[90m" + strings.Repeat("─", cols) + "\x1b[0m")
	add("\x1b[1;36m" + padClipASCII(" [y] Accept & Advance  [i] Comment  [r] Toggle Review  [v] Reviewed  [Esc] Back", cols) + "\x1b[0m")
	return lines
}

func buildSidebar(width, height int, sessions []*Session, allTasks []TaskRuntime, selected int, focus focusMode, pickerIdx int, discovered []DiscoveredCLI, branch string, hasPending bool, quitHint string, states map[string]AgentState, remote []domain.WorkflowRunStatusView) []string {
	lines := make([]string, 0, height)
	add := func(styled string) {
		if len(lines) < height {
			lines = append(lines, styled)
		}
	}

	if focus == focusNewSession {
		add("\x1b[1;36m" + padClipASCII(" NEW WORKER SESSION", width) + "\x1b[0m")
		add("\x1b[90m" + padClipASCII(" Pick a CLI (Enter):", width) + "\x1b[0m")
		for i, cli := range discovered {
			prefix := "  "
			if i == pickerIdx {
				prefix = "▸ "
				add("\x1b[7m" + padClipASCII(prefix+cli.Label, width) + "\x1b[0m")
			} else {
				add(padClipASCII(prefix+cli.Label, width))
			}
		}
		for len(lines) < height-1 {
			add(strings.Repeat(" ", width))
		}
		add("\x1b[90m" + padClipASCII(" j/k move · Esc back", width) + "\x1b[0m")
		return lines
	}

	if hasPending {
		add("\x1b[1;33m" + padClipASCII(" ! PLAN PENDING (c)", width) + "\x1b[0m")
	}
	add("\x1b[90m" + padClipASCII(" SESSIONS", width) + "\x1b[0m")
	taskState := make(map[string]TaskPhase, len(allTasks))
	for _, tr := range allTasks {
		taskState[tr.Task.ID] = tr.Phase
	}
	for i, s := range sessions {
		st, _ := s.Status()
		if taskState[s.ID] == TaskAccepted {
			st = "done"
		}
		var glyph, color string
		if detected, ok := states[s.ID]; ok && detected != "" {
			glyph, color = agentStateGlyph(detected)
		} else {
			glyph, color = statusGlyph(st)
		}
		tree := " "
		if i > 0 {
			if i == len(sessions)-1 {
				tree = "└ "
			} else {
				tree = "├ "
			}
		}
		marker := " "
		if i == selected {
			marker = "▸"
		}
		raw := fmt.Sprintf("%s%s%s %s", marker, tree, glyph, s.Name)
		clipped := padClipASCII(raw, width)
		if i == selected && focus == focusSidebar {
			add("\x1b[7m" + clipped + "\x1b[0m")
		} else if i == selected {
			add("\x1b[1m" + color + clipped + "\x1b[0m")
		} else {
			add(color + clipped + "\x1b[0m")
		}
	}
	for _, tr := range allTasks {
		if tr.Phase == TaskWaitingDeps {
			add("\x1b[90m" + padClipASCII("   ◌ [wait] "+tr.Task.ID, width) + "\x1b[0m")
		} else if tr.Phase == TaskWaitingLocalDir {
			add("\x1b[33m" + padClipASCII("   ◌ [wait-dir] "+tr.Task.ID, width) + "\x1b[0m")
		}
	}
	if len(remote) > 0 {
		add("\x1b[90m" + padClipASCII(" REMOTE", width) + "\x1b[0m")
		shown := min(len(remote), 5)
		for i := 0; i < shown; i++ {
			st := remote[i]
			glyph, color := statusGlyph(st.AgentState)
			label := fmt.Sprintf("  %s %s", glyph, st.AgentState)
			if st.Device != "" {
				label += " " + shortenDevice(st.Device)
			}
			line := color + padClipASCII(label, width) + "\x1b[0m"
			if st.AgentState == "blocked" {
				line = "\x1b[1;33m" + padClipASCII(label, width) + "\x1b[0m"
			}
			add(line)
		}
	}

	footerRows := 4
	for len(lines) < height-footerRows {
		add(strings.Repeat(" ", width))
	}
	if len(lines) < height {
		add("\x1b[90m" + strings.Repeat("─", width) + "\x1b[0m")
	}
	if len(lines) < height {
		ctxLine := " git: (none)"
		if branch != "" {
			ctxLine = " git: " + branch
		}
		add("\x1b[90m" + padClipASCII(ctxLine, width) + "\x1b[0m")
	}
	if len(lines) < height {
		if focus == focusSidebar {
			add("\x1b[36m" + padClipASCII(" i comment · d accept", width) + "\x1b[0m")
		} else {
			add("\x1b[90m" + padClipASCII(" ^G sidebar · "+quitHint, width) + "\x1b[0m")
		}
	}
	if len(lines) < height {
		if focus == focusSidebar {
			add("\x1b[36m" + padClipASCII(" n new · x close · t ssh", width) + "\x1b[0m")
		} else {
			add(strings.Repeat(" ", width))
		}
	}
	return lines
}

func shortenDevice(device string) string {
	if len(device) <= 8 {
		return device
	}
	return device[:8]
}

func statusGlyph(st string) (string, string) {
	switch st {
	case "working":
		return "●", "\x1b[36m"
	case "blocked":
		return "!", "\x1b[33m"
	case "done":
		return "✓", "\x1b[32m"
	case "error", "exited":
		return "×", "\x1b[31m"
	default:
		return "○", "\x1b[90m"
	}
}

// agentStateGlyph maps the layered AgentState to its TUI symbol and color.
func agentStateGlyph(st AgentState) (string, string) {
	switch st {
	case StateWorking:
		return "●", "\x1b[32m"
	case StateBlocked:
		return "▲", "\x1b[33m"
	case StateDone:
		return "◆", "\x1b[94m"
	case StateIdle:
		return "○", "\x1b[90m"
	default:
		return "?", "\x1b[90m"
	}
}

// buildDrawerLines renders the right-side drawer content. Every returned line
// is exactly contentWidth display columns wide (styles are wrapped around
// pre-padded plain text, consistent with the sidebar renderer).
func buildDrawerLines(kind drawerKind, contentWidth, height int, project string, cards []brain.Card, receipt *brain.ContextReceipt, pending []brain.PendingCard, pendingIdx int, reviewOutput string, reviewRunning bool) []string {
	lines := make([]string, 0, height)
	if contentWidth <= 0 || height <= 0 {
		return lines
	}
	add := func(styled string) {
		if len(lines) < height {
			lines = append(lines, styled)
		}
	}
	addPlain := func(plain string) {
		add(strings.TrimRight(padClipASCII(plain, contentWidth), " "))
	}
	addStyled := func(style, plain string) {
		add(style + padClipASCII(plain, contentWidth) + "\x1b[0m")
	}
	divider := func() {
		add("\x1b[90m" + strings.Repeat("─", contentWidth) + "\x1b[0m")
	}
	fill := func() {
		for len(lines) < height {
			add(strings.Repeat(" ", contentWidth))
		}
	}

	switch kind {
	case drawerBrain:
		addStyled("\x1b[1;36m", " Project Brain · "+project)
		addStyled("\x1b[2;37m", " [Esc 关]")
		if receipt != nil {
			for _, src := range receipt.Sources {
				if src.Kind != "repo_agents_md" {
					continue
				}
				addPlain(fmt.Sprintf(" 仓库契约: %s (%s · %s)", src.Name, src.Load, humanBytes(src.Bytes)))
			}
		}
		divider()
		shown := 0
		for _, card := range cards {
			if len(lines) >= height-3 {
				break
			}
			mark := "[x]"
			status := "delivered"
			if card.Stale {
				mark = "[ ]"
				status = "旧"
			}
			age := ""
			if time.Since(card.UpdatedAt) > brain.StaleAfter {
				age = fmt.Sprintf(" · %dd", int(time.Since(card.UpdatedAt).Hours()/24))
			}
			titleLine := fmt.Sprintf(" %s %s (%s)", mark, card.Title, card.Kind)
			addStyled("\x1b[36m", titleLine)
			detail := fmt.Sprintf("     %d B · %s%s", len(card.Body), status, age)
			if len(card.Files) > 0 {
				detail += " · " + card.Files[0]
			}
			addStyled("\x1b[90m", detail)
			shown++
		}
		if shown == 0 {
			addStyled("\x1b[90m", " (暂无记忆卡片)")
		}
		fill()
		return lines

	case drawerInbox:
		addStyled("\x1b[1;36m", " Inbox · 待收记忆 · "+project)
		addStyled("\x1b[2;37m", " [Esc 关]")
		divider()
		if len(pending) == 0 {
			addPlain(" 暂无待收卡片")
			addStyled("\x1b[90m", " 后台记忆提炼将在会话正常结束后触发")
			fill()
			return lines
		}
		for i, p := range pending {
			if len(lines) >= height-3 {
				break
			}
			marker := "  "
			if i == pendingIdx {
				marker = "▸ "
			}
			head := fmt.Sprintf(" %s[%s] %s (%s)", marker, p.ActionLabel(), p.ID, p.Kind)
			if i == pendingIdx {
				add("\x1b[7;36m" + padClipASCII(head, contentWidth) + "\x1b[0m")
			} else {
				addStyled("\x1b[36m", head)
			}
			addPlain("    " + sanitizeOneLine(p.Title))
		}
		fill()
		if height >= 4 && len(lines) >= 1 {
			// Replace the last row with the review key hints.
			lines[height-1] = "\x1b[90m" + padClipASCII(" [Enter] 保存 · [E] 编辑 · [Esc] 丢弃", contentWidth) + "\x1b[0m"
		}
		return lines

	case drawerReview:
		addStyled("\x1b[1;36m", " Review · 独立审查 · "+project)
		addStyled("\x1b[2;37m", " [Esc 关]")
		divider()
		if reviewRunning {
			addPlain(" 审查中…（只读 CLI，超时 30s）")
			fill()
			return lines
		}
		if strings.TrimSpace(reviewOutput) == "" {
			addPlain(" 尚未触发独立审查")
			addStyled("\x1b[90m", " <Prefix> r 抓取 git diff + 预挂 brain 卡片")
			fill()
			return lines
		}
		for _, line := range strings.Split(reviewOutput, "\n") {
			if len(lines) >= height {
				break
			}
			addPlain(" " + sanitizeOneLine(line))
		}
		fill()
		return lines
	}
	fill()
	return lines
}

func humanBytes(n int) string {
	if n >= 1024 {
		return fmt.Sprintf("%.1fKB", float64(n)/1024)
	}
	return fmt.Sprintf("%dB", n)
}

func padClipASCII(s string, width int) string {
	if width <= 0 {
		return ""
	}
	var out strings.Builder
	w := 0
	for _, r := range s {
		rw := runeWidth(r)
		if w+rw > width {
			break
		}
		out.WriteRune(r)
		w += rw
	}
	if w < width {
		out.WriteString(strings.Repeat(" ", width-w))
	}
	return out.String()
}

func splitCommand(s string) []string {
	return strings.Fields(s)
}

func gitBranch(dir string) string {
	cmd := exec.Command("git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

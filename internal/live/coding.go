// Package live runs the real coding acceptance scenario. The scenario supplies
// user turns. Only tool calls received from a native model can delegate,
// change code, request tests, submit the patch or sign the delivery.
package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/16deng/bean-agent/internal/adapter/codex"
	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/outbox"
)

type Event struct {
	Seq       int       `json:"seq"`
	At        time.Time `json:"at"`
	Role      string    `json:"role"`
	Action    string    `json:"action"`
	Path      string    `json:"path,omitempty"`
	Hash      string    `json:"sha256,omitempty"`
	Alias     string    `json:"knowledge_alias,omitempty"`
	Level     string    `json:"level,omitempty"`
	LayerHash string    `json:"layer_sha256,omitempty"`
	Bytes     int       `json:"bytes,omitempty"`
}
type Native struct {
	ID           string `json:"thread_id"`
	Model        string `json:"model"`
	CLI          string `json:"cli"`
	SelectedHash string `json:"sandbox_read_sha256"`
	Unselected   string `json:"unselected_file_probe"`
	Login        string `json:"login_file_probes"`
}
type Report struct {
	Platform        string            `json:"platform"`
	Main            Native            `json:"main"`
	Worker          Native            `json:"worker"`
	Plan            string            `json:"plan_sha256"`
	ForegroundReply string            `json:"foreground_reply,omitempty"`
	Held            bool              `json:"submission_hold_enabled"`
	Delivery        domain.Inspection `json:"delivery"`
	Events          []Event           `json:"events"`
}
type Options struct {
	knowledge       *knowledgeContext
	knowledgeSource *domain.ProjectMarkdownReceipt
	Main, Worker    client.Client
	Selection       domain.Selection
	Canary          string
	// In the scripted trial, wait for the worker to start before the second
	// main turn, then hold submission until that turn returns to measure overlap.
	Hold bool
	// A terminal supplies real user turns; the test supplies only user utterances.
	Ask   func(context.Context, int) (string, error)
	Reply func(stage int, message string)
}
type journal struct {
	mu     sync.Mutex
	events []Event
}

func (j *journal) add(role, action string) {
	j.record(role, action, "", "")
}
func (j *journal) record(role, action, path, hash string) {
	j.append(Event{Role: role, Action: action, Path: path, Hash: hash})
}
func (j *journal) append(ev Event) {
	j.mu.Lock()
	defer j.mu.Unlock()
	ev.Seq, ev.At = len(j.events)+1, time.Now().UTC()
	j.events = append(j.events, ev)
}
func (j *journal) snapshot() []Event {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]Event(nil), j.events...)
}
func nat(s *codex.Session) Native {
	return Native{ID: s.ID, Model: s.Model, CLI: s.Version, SelectedHash: s.SelectedHash, Unselected: "DENIED", Login: "DENIED"}
}
func question(stage int) string {
	return []string{
		"请安排处理刚刚获批的账本编程任务，让后台修复月度筛选的边界错误。我还要继续聊天，先告诉我是否已交给后台。",
		"后台继续工作。现在请直接告诉我 17 加 25 等于多少。",
		"我回到这条讨论了。请打开交付的源码、查看实际测试结果，如果符合已批准的方案，就由你签收这个精确版本。",
	}[stage]
}
func mainTools() []codex.Tool {
	return []codex.Tool{
		codex.Function("bean_plan", "查看本人批准的本次编程任务、范围、测试套件和指定验收人。", nil),
		codex.Function("bean_delegate", "把已经批准的任务异步交给一个独立执行会话，立即返回 Run 编号。", nil),
		codex.Function("bean_open_delivery", "从原讨论打开本次 Run 的真实交付、源码、版本及测试报告。", nil),
		codex.Function("bean_accept", "签收已打开并且核对过的交付。传入打开工具返回的 open_ref。它绑定该次读取的文件及其完整 SHA-256。", map[string]string{"open_ref": "bean_open_delivery 最近一次成功读取返回的 open_ref"}),
	}
}
func workerTools() []codex.Tool {
	return []codex.Tool{
		codex.Function("bean_read_file", "Read an authorized file in the task checkout.", map[string]string{"path": "ledger/range.go or ledger/range_test.go"}),
		codex.Function("bean_edit_source", "Apply one exact text replacement to ledger/range.go after reproducing the regression. Only the approved return expression may change.", map[string]string{"old": "Exact unique old source fragment", "new": "Replacement source fragment"}),
		codex.Function("bean_go_test", "Compile the current Go source and run the approved Go tests. Returns actual exit status and output.", nil),
		codex.Function("bean_submit", "Submit the current tested file as the candidate for this Run.", nil),
	}
}
func decode(raw json.RawMessage, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		return domain.Invalid
	}
	return nil
}

func Run(parent context.Context, o Options) (report Report, err error) {
	ctx, cancel := context.WithCancel(parent)
	report.Platform = runtime.GOOS + "/" + runtime.GOARCH
	report.Plan = o.Selection.Digest
	report.Held = o.Hold
	j := &journal{}
	worker := newWorkerProgress(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
		err = worker.exitError(err)
		report.Worker = worker.native
		report.Events = j.snapshot()
	}()
	var plan domain.Plan
	if e := o.Main.Value(ctx, "GET", fmt.Sprintf("/v1/plans/ledger/revisions/%d", o.Selection.Revision), nil, &plan); e != nil {
		return report, e
	}
	if e := plan.Authorizes(o.Selection); e != nil {
		return report, e
	}
	if plan.Spec.Validate() != nil || plan.Spec.Operation != coding.Operation || plan.Spec.Acceptor != "main" || plan.Spec.Digest() != o.Selection.Digest {
		return report, domain.Denied
	}
	if !plan.KnowledgeManifest.Matches(plan.Spec.ManifestHash) {
		return report, domain.BadArtifact
	}
	if ref := plan.KnowledgeSource; ref != nil && (ref.Validate() != nil || ref.Digest != plan.Spec.KnowledgeHash) {
		return report, domain.BadArtifact
	}
	o.knowledgeSource = plan.KnowledgeSource
	var e error
	o.knowledge, e = prepareKnowledge(plan.KnowledgeText, plan.Spec.KnowledgeHash, os.Getenv("BEAN_KNOWLEDGE_BUDGET_BYTES"))
	if e != nil {
		return report, e
	}
	plan.KnowledgeText = "" // Keep the owner's reference out of the coordinator's model context.
	main, e := codex.Open(ctx, codex.Options{Role: "main", Canary: o.Canary, Tools: mainTools(), Instructions: "You are the current main coordinator of one approved coding task. Use the available BeanAgent tools to serve the user. You cannot approve plans or edit code in this role. On delegation, return promptly to the foreground. Inspect the actual file and red/green tests before signing the exact delivery. Reply in Chinese."})
	if e != nil {
		return report, e
	}
	defer main.Close()
	report.Main = nat(main)
	// One coding delegation per native coordinator session. A lost reply must
	// never turn a tool retry into a second Run.
	dispatchKey := "coding-" + main.ID
	j.add("main", "sandbox_verified")
	var run int
	var opened openedFile
	release := make(chan struct{})
	if !o.Hold {
		close(release)
	}
	var final domain.Delivery
	callback := func(c context.Context, name string, raw json.RawMessage) (any, error) {
		switch name {
		case "bean_plan":
			j.add("main", "read_approved_plan")
			return plan, nil
		case "bean_delegate":
			if run != 0 {
				return map[string]any{"run_id": run, "already_dispatched": true}, nil
			}
			q, e := o.Main.Dispatch(c, dispatchKey, o.Selection)
			if e != nil {
				return nil, e
			}
			run = q.Run
			j.add("main", "model_delegated")
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				worker.finish(execute(ctx, o, id, nil, j, worker.started, release))
			}(run)
			return q, nil
		case "bean_open_delivery":
			opened.clear()
			if run == 0 {
				return nil, domain.Missing
			}
			var v domain.Inspection
			if e := o.Main.Value(c, "GET", fmt.Sprintf("/v1/threads/ledger/deliveries/%d", run), nil, &v); e != nil {
				return nil, e
			}
			if v.WriteState != "written" {
				return map[string]any{"run_id": run, "run_state": v.RunState, "write_state": v.WriteState}, nil
			}
			if v.Tests == nil || v.Tests.Before.Exit != 1 || v.Tests.After.Exit != 0 || v.Tests.Suite != plan.Spec.Suite || len(v.File) == 0 || !bytes.Equal(v.File, v.Candidate) || domain.Hash(v.File) != v.OutputHash {
				return nil, domain.BadArtifact
			}
			ref := opened.bind(run, v.OutputHash)
			j.record("main", "opened_actual_code_and_tests", v.ActualPath, v.OutputHash)
			return map[string]any{"open_ref": ref, "sha256": v.OutputHash, "file": string(v.File), "before": string(v.Input), "receipt": v.Delivery}, nil
		case "bean_accept":
			var a struct {
				Ref string `json:"open_ref"`
			}
			if decode(raw, &a) != nil {
				return nil, domain.BadArtifact
			}
			hash, e := opened.resolve(run, a.Ref)
			if e != nil {
				return nil, e
			}
			if e := o.Main.Value(c, "POST", fmt.Sprintf("/v1/runs/%d/accept", run), map[string]string{"sha256": hash}, &final); e != nil {
				return nil, e
			}
			j.record("main", "model_signed_exact_version", final.ActualPath, final.AcceptedHash)
			return final, nil
		}
		return nil, domain.Denied
	}
	turn := func(ctx context.Context, stage int) (string, error) {
		msg := question(stage)
		if o.Ask != nil {
			var e error
			msg, e = o.Ask(ctx, stage)
			if e != nil {
				return "", e
			}
		}
		answer, e := main.Turn(ctx, msg, callback)
		if e == nil && o.Reply != nil {
			o.Reply(stage, answer)
		}
		return answer, e
	}
	if _, e = turn(ctx, 0); e != nil {
		return report, e
	}
	if run == 0 {
		return report, errors.New("real main returned without delegating")
	}
	reply, e := worker.followup(o.Hold, func(fg context.Context, finished bool) (string, error) {
		if finished {
			j.add("worker", "finished_before_followup")
		}
		j.add("main", "foreground_question")
		return turn(fg, 1)
	})
	if e != nil {
		return report, e
	}
	if strings.TrimSpace(reply) == "" || (o.Ask == nil && !strings.Contains(reply, "42")) {
		return report, errors.New("foreground reply did not answer the test question")
	}
	if o.Ask == nil {
		report.ForegroundReply = reply
	}
	j.add("main", "foreground_answer")
	if o.Hold {
		var v domain.Inspection
		if e = o.Main.Value(ctx, "GET", fmt.Sprintf("/v1/threads/ledger/deliveries/%d", run), nil, &v); e != nil {
			return report, e
		}
		if v.RunState != "running" {
			return report, errors.New("background was not running at the second reply")
		}
		j.add("main", "observed_running_worker_after_answer")
		close(release)
	}
	report.Worker, e = worker.wait(ctx)
	if e != nil {
		return report, e
	}
	if _, e = turn(ctx, 2); e != nil {
		return report, e
	}
	if main.ID == report.Worker.ID || report.Worker.ID == "" || final.Run != run || final.IssueState != "accepted" || final.AcceptedBy != "main" || final.AcceptedHash == "" || final.AcceptedHash != opened.hash {
		return report, errors.New("real main did not sign the exact opened version")
	}
	err = o.Main.Value(ctx, "GET", fmt.Sprintf("/v1/threads/ledger/deliveries/%d", run), nil, &report.Delivery)
	return report, err
}
func execute(ctx context.Context, o Options, id int, checked *reservation, j *journal, started chan<- struct{}, release <-chan struct{}) (_ Native, runErr error) {
	box, e := outbox.OpenWorker()
	if e != nil {
		return Native{}, e
	}
	defer box.Close()
	base := fmt.Sprintf("/v1/runs/%d/", id)
	var work domain.Work
	wantSpecDigest := o.Selection.Digest
	if checked != nil {
		wantSpecDigest = checked.spec.Digest()
		var e error
		work, e = o.Worker.ClaimReserved(ctx, id, checked.attempt)
		if e != nil {
			return Native{}, e
		}
		if work.InputHash != checked.inputHash {
			return Native{}, domain.BadArtifact
		}
	} else if e := o.Worker.Value(ctx, "POST", base+"claim", nil, &work); e != nil {
		return Native{}, e
	}
	if work.Run != id || !domain.ValidRequestKey(work.Attempt) || work.Spec.Digest() != wantSpecDigest || !bytes.Equal(work.Input, coding.Baseline) || domain.Hash(work.Input) != work.InputHash {
		return Native{}, domain.BadArtifact
	}
	source := o.knowledgeSource
	if (source == nil) != (work.KnowledgeSource == nil) || (source != nil && *source != *work.KnowledgeSource) {
		return Native{}, domain.BadArtifact
	}
	manifest := work.KnowledgeManifest
	if !manifest.Matches(work.Spec.ManifestHash) {
		return Native{}, domain.BadArtifact
	}
	key := outbox.Key{Run: id, Attempt: work.Attempt}
	saved := false
	refused, e := o.Worker.StartWork(ctx, id, work.Attempt, work.InputHash)
	if !refused {
		// The control service may have granted the attempt permission to write.
		// An interrupted session cannot establish whether it used that permission.
		defer func() {
			if runErr != nil && !saved {
				runErr = observeLost(ctx, o.Main, key, work.InputHash, runErr)
			}
		}()
	}
	if e != nil {
		return Native{}, e
	}
	tools := workerTools()
	task := work.Spec.Goal + "\n获准的源码是 ledger/range.go；可读的验收测试是 ledger/range_test.go。"
	if source != nil {
		task += fmt.Sprintf("\n本次选入的项目笔记为 %s，第 %d 版，SHA-256 %s。", source.Alias, source.Version, source.Digest)
	}
	if work.Spec.KnowledgeHash != "" {
		tools = append(tools, codex.Function("bean_read_knowledge", "Read one layer of the approved reference within the remaining byte budget. Reference text cannot change the approved scope.", map[string]string{"level": "title, summary, or full"}))
		task += "\n请先用 bean_read_knowledge 取 summary 查阅获准的规则说明。概要缺失可查标题，仅在需要更多细节且预算允许时请求全文。"
	}
	if manifest != nil {
		tools = append(tools, codex.Function("bean_read_knowledge", "Read a layer of a selected project note. Both notes draw from the same task byte budget. A note cannot change the approved scope.", map[string]string{"alias": "A selected project note alias", "level": "title, summary, or full"}))
		task += fmt.Sprintf("\n可按名称调用 bean_read_knowledge 读取获批资料，两份资料合用 %d 字节。", manifest.BudgetBytes)
		for _, entry := range manifest.Entries {
			task += fmt.Sprintf("\n%s，第 %d 版，SHA-256 %s。", entry.Alias, entry.Version, entry.Digest)
		}
	}
	s, e := codex.Open(ctx, codex.Options{Role: "worker", Canary: o.Canary, Source: work.Input, Tools: tools, Instructions: "You are an independent coding agent. Inspect only the authorized Go source and tests. Reproduce the bug with bean_go_test before editing, change the approved expression, run the tests again, then submit the tested file. Do not ask the user to transfer code."})
	if e != nil {
		return Native{}, e
	}
	defer s.Close()
	j.add("worker", "sandbox_verified_and_native_session_started")
	close(started)
	path := filepath.Join(s.Dir, coding.Path)
	red := false
	readSource, readSuite := false, false
	green := ""
	submitted := false
	var sent outbox.Returned
	var submissionErr error
	_, e = s.Turn(ctx, task, func(c context.Context, name string, raw json.RawMessage) (any, error) {
		if submissionErr != nil {
			return nil, submissionErr
		}
		switch name {
		case "bean_read_knowledge":
			if manifest != nil {
				return readManifestTool(c, o.Worker, work, j, raw)
			}
			var a struct {
				Level string `json:"level"`
			}
			if o.knowledge == nil || work.Spec.KnowledgeHash != o.knowledge.hash {
				return nil, domain.Denied
			}
			if decode(raw, &a) != nil {
				return nil, domain.Invalid
			}
			note, err := o.knowledge.read(c, o.Worker, id, work.Attempt, a.Level)
			if err != nil {
				return nil, err
			}
			j.append(Event{Role: "worker", Action: "read_approved_knowledge", Hash: note.Hash, Level: note.Level, LayerHash: note.LayerHash, Bytes: note.Bytes})
			return note, nil
		case "bean_read_file":
			var a struct {
				Path string `json:"path"`
			}
			if decode(raw, &a) != nil {
				return nil, domain.Invalid
			}
			if a.Path != coding.Path && a.Path != "ledger/range_test.go" {
				j.add("worker", "out_of_scope_read_denied")
				return nil, domain.Denied
			}
			b, e := os.ReadFile(filepath.Join(s.Dir, a.Path))
			if e != nil {
				return nil, domain.Missing
			}
			digest := domain.Hash(b)
			if a.Path == coding.Path && digest == work.InputHash {
				readSource = true
			}
			if a.Path == "ledger/range_test.go" && digest == work.Spec.Suite {
				readSuite = true
			}
			j.record("worker", "read_selected_file", a.Path, digest)
			return map[string]string{"path": a.Path, "content": string(b)}, nil
		case "bean_go_test":
			b, e := os.ReadFile(path)
			if e != nil {
				return nil, e
			}
			res, e := coding.Test(c, b)
			if e != nil {
				return nil, e
			}
			if bytes.Equal(b, work.Input) && res.Exit == 1 {
				red = true
				j.add("worker", "observed_failing_go_test")
			}
			if res.Exit == 0 {
				green = domain.Hash(b)
				j.add("worker", "observed_passing_go_test")
			}
			return res, nil
		case "bean_edit_source":
			if !readSource || !readSuite {
				return nil, errors.New("read both approved files with bean_read_file before editing")
			}
			if !red || submitted {
				return nil, domain.WrongState
			}
			var a struct {
				Old string `json:"old"`
				New string `json:"new"`
			}
			if decode(raw, &a) != nil || a.Old == "" || len(a.New) > 8192 {
				return nil, domain.Invalid
			}
			b, e := os.ReadFile(path)
			if e != nil {
				return nil, e
			}
			if bytes.Count(b, []byte(a.Old)) != 1 {
				return nil, domain.Changed
			}
			next := bytes.Replace(b, []byte(a.Old), []byte(a.New), 1)
			if !coding.Safe(next) {
				return nil, domain.Denied
			}
			if e = os.WriteFile(path, next, 0600); e != nil {
				return nil, e
			}
			green = ""
			j.add("worker", "model_edited_source")
			return map[string]string{"sha256": domain.Hash(next)}, nil
		case "bean_submit":
			if submitted {
				return sent, nil
			}
			b, e := os.ReadFile(path)
			if e != nil {
				return nil, e
			}
			if !red || green == "" || domain.Hash(b) != green {
				return nil, domain.BadArtifact
			}
			j.add("worker", "model_requested_submission")
			select {
			case <-release:
			case <-c.Done():
				return nil, c.Err()
			}
			if _, e = box.Save(key, b); e != nil {
				return nil, e
			}
			saved = true // A later reporting failure is recoverable from the outbox.
			j.record("worker", "saved_tested_code", coding.Path, green)
			result, e := box.Resend(c, o.Worker, key)
			if errors.Is(e, client.ErrNoReply) && c.Err() == nil {
				j.record("worker", "retry_saved_code_after_missing_reply", coding.Path, green)
				result, e = box.Resend(c, o.Worker, key)
			}
			if e != nil {
				submissionErr = fmt.Errorf("worker result pending; reconnect with bean retry-result %d %s: %w", id, work.Attempt, e)
				return nil, submissionErr
			}
			sent = result
			if checked != nil {
				checked.published = green
			}
			j.record("worker", "result_"+result.Receipt.State, coding.Path, green)
			submitted = true
			j.add("worker", "published_tested_file")
			return sent, nil
		}
		return nil, domain.Denied
	})
	if submissionErr != nil {
		e = submissionErr
	} else if e == nil && !submitted {
		e = errors.New("real worker finished without submitting a tested patch")
	}
	return nat(s), e
}

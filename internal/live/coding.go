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
)

type Event struct {
	Seq    int       `json:"seq"`
	At     time.Time `json:"at"`
	Role   string    `json:"role"`
	Action string    `json:"action"`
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
	Main, Worker client.Client
	Selection    domain.Selection
	Canary       string
	// In the repeatable test a worker can prepare its patch immediately. Hold
	// its submission until the second main turn returns to measure overlap.
	Hold bool
	// A terminal supplies real user turns; the test supplies only user utterances.
	Ask   func(stage int) (string, error)
	Reply func(stage int, message string)
}
type journal struct {
	mu     sync.Mutex
	events []Event
}

func (j *journal) add(role, action string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.events = append(j.events, Event{len(j.events) + 1, time.Now().UTC(), role, action})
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
		codex.Function("bean_accept", "签收上一次已打开且核对的实际交付，必须填写该文件的 SHA-256。", map[string]string{"sha256": "实际交付文件的完整摘要"}),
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

type workerResult struct {
	id  Native
	err error
}

func Run(parent context.Context, o Options) (report Report, err error) {
	ctx, cancel := context.WithCancel(parent)
	report.Platform = runtime.GOOS + "/" + runtime.GOARCH
	report.Plan = o.Selection.Digest
	report.Held = o.Hold
	j := &journal{}
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait(); report.Events = j.snapshot() }()
	var plan domain.Plan
	if e := o.Main.Value(ctx, "GET", fmt.Sprintf("/v1/plans/ledger/revisions/%d", o.Selection.Revision), nil, &plan); e != nil {
		return report, e
	}
	if e := plan.Authorizes(o.Selection); e != nil {
		return report, e
	}
	if plan.Spec != domain.CodingSpec("main") || plan.Spec.Digest() != o.Selection.Digest {
		return report, domain.Denied
	}
	main, e := codex.Open(ctx, codex.Options{Role: "main", Canary: o.Canary, Tools: mainTools(), Instructions: "You are the current main coordinator of one approved coding task. Use the available BeanAgent tools to serve the user. You cannot approve plans or edit code in this role. On delegation, return promptly to the foreground. Inspect the actual file and red/green tests before signing the exact delivery. Reply in Chinese."})
	if e != nil {
		return report, e
	}
	defer main.Close()
	report.Main = nat(main)
	j.add("main", "sandbox_verified")
	var run int
	var opened string
	started := make(chan struct{})
	done := make(chan workerResult, 1)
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
			var q domain.Delivery
			if e := o.Main.Value(c, "POST", "/v1/runs", o.Selection, &q); e != nil {
				return nil, e
			}
			run = q.Run
			j.add("main", "model_delegated")
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				w, e := execute(ctx, o, id, j, started, release)
				done <- workerResult{w, e}
			}(run)
			return q, nil
		case "bean_open_delivery":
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
			opened = v.OutputHash
			j.add("main", "opened_actual_code_and_tests")
			return map[string]any{"file": string(v.File), "before": string(v.Input), "receipt": v.Delivery}, nil
		case "bean_accept":
			var a struct {
				SHA string `json:"sha256"`
			}
			if decode(raw, &a) != nil || opened == "" || a.SHA != opened {
				return nil, domain.BadArtifact
			}
			if e := o.Main.Value(c, "POST", fmt.Sprintf("/v1/runs/%d/accept", run), map[string]string{"sha256": a.SHA}, &final); e != nil {
				return nil, e
			}
			j.add("main", "model_signed_exact_version")
			return final, nil
		}
		return nil, domain.Denied
	}
	turn := func(stage int) (string, error) {
		msg := question(stage)
		if o.Ask != nil {
			var e error
			msg, e = o.Ask(stage)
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
	if _, e = turn(0); e != nil {
		return report, e
	}
	if run == 0 {
		return report, errors.New("real main returned without delegating")
	}
	select {
	case <-started:
	case r := <-done:
		report.Worker = r.id
		if r.err != nil {
			return report, r.err
		}
		return report, errors.New("worker finished before foreground check")
	case <-ctx.Done():
		return report, ctx.Err()
	}
	j.add("main", "foreground_question")
	reply, e := turn(1)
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
		close(release)
	}
	select {
	case r := <-done:
		report.Worker = r.id
		if r.err != nil {
			return report, r.err
		}
	case <-ctx.Done():
		return report, ctx.Err()
	}
	if _, e = turn(2); e != nil {
		return report, e
	}
	if main.ID == report.Worker.ID || report.Worker.ID == "" || final.Run != run || final.IssueState != "accepted" || final.AcceptedBy != "main" || final.AcceptedHash != opened {
		return report, errors.New("real main did not sign the exact opened version")
	}
	err = o.Main.Value(ctx, "GET", fmt.Sprintf("/v1/threads/ledger/deliveries/%d", run), nil, &report.Delivery)
	return report, err
}
func execute(ctx context.Context, o Options, id int, j *journal, started chan<- struct{}, release <-chan struct{}) (Native, error) {
	base := fmt.Sprintf("/v1/runs/%d/", id)
	var work domain.Work
	var d domain.Delivery
	if e := o.Worker.Value(ctx, "POST", base+"claim", nil, &work); e != nil {
		return Native{}, e
	}
	if work.Run != id || work.Spec != domain.CodingSpec("main") || !bytes.Equal(work.Input, coding.Baseline) || domain.Hash(work.Input) != work.InputHash {
		return Native{}, domain.BadArtifact
	}
	if e := o.Worker.Value(ctx, "POST", base+"start", map[string]string{"sha256": work.InputHash}, &d); e != nil {
		return Native{}, e
	}
	s, e := codex.Open(ctx, codex.Options{Role: "worker", Canary: o.Canary, Source: work.Input, Tools: workerTools(), Instructions: "You are an independent coding agent. Inspect only the authorized Go source and tests. Reproduce the bug with bean_go_test before editing, change the approved expression, run the tests again, then submit the tested file. Do not ask the user to transfer code."})
	if e != nil {
		return Native{}, e
	}
	defer s.Close()
	j.add("worker", "sandbox_verified_and_native_session_started")
	close(started)
	path := filepath.Join(s.Dir, coding.Path)
	red := false
	green := ""
	submitted := false
	_, e = s.Turn(ctx, work.Spec.Goal+"\n获准的源码是 ledger/range.go；可读的验收测试是 ledger/range_test.go。", func(c context.Context, name string, raw json.RawMessage) (any, error) {
		switch name {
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
			j.add("worker", "read_selected_file")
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
				return d, nil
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
			if e = o.Worker.Value(c, "POST", base+"complete", map[string][]byte{"candidate": b}, &d); e != nil {
				return nil, e
			}
			if e = o.Worker.Value(c, "POST", base+"publish", nil, &d); e != nil {
				return nil, e
			}
			submitted = true
			j.add("worker", "published_tested_file")
			return d, nil
		}
		return nil, domain.Denied
	})
	if e == nil && !submitted {
		e = errors.New("real worker finished without submitting a tested patch")
	}
	return nat(s), e
}

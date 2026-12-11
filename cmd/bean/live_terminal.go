package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/outbox"
	"github.com/chzyer/readline"
	"golang.org/x/term"
)

// A live-code discussion has a single delegated Run. Its notification is a
// read-only view of the worker's receipts, separate from model turns and sign-off.
type liveTerminal struct {
	main     client.Client
	out      io.Writer
	readLine func(context.Context) (string, error)
	mu       sync.Mutex
	received bool
	written  domain.WriteReceipt
	notices  chan string
}

func newLiveTerminal(main client.Client, out io.Writer) *liveTerminal {
	// One approved Run can produce one saved and one published notice.
	return &liveTerminal{main: main, out: out, notices: make(chan string, 2)}
}

// Only this goroutine writes notices. A stalled display must never hold up
// publication, removal of the confirmed outbox entry, or worker shutdown.
func (t *liveTerminal) showNotices(ctx context.Context) func() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for notice := range t.notices {
			fmt.Fprintln(t.out, notice)
		}
	}()
	return func() {
		close(t.notices)
		select {
		case <-ctx.Done():
		case <-done:
		}
	}
}

func (t *liveTerminal) connectInput(ctx context.Context, in, out *os.File) (func(), error) {
	if term.IsTerminal(int(in.Fd())) && term.IsTerminal(int(out.Fd())) {
		fd := int(in.Fd())
		state, err := term.GetState(fd)
		if err != nil {
			return nil, err
		}
		input := readline.NewCancelableStdin(in)
		editor, err := readline.NewEx(&readline.Config{
			Prompt: "> ", Stdin: input, Stdout: out, Stderr: out, HistoryLimit: -1,
			FuncMakeRaw: func() error {
				_, err := readline.MakeRaw(fd) // Keep the terminal's normal newline processing.
				return err
			},
			FuncExitRaw: func() error { return term.Restore(fd, state) },
		})
		if err != nil {
			input.Close()
			return nil, err
		}
		closeEditor := sync.OnceFunc(func() {
			input.Close()
			editor.Close()
		})
		t.out = editor.Stderr()
		t.readLine = func(turn context.Context) (string, error) {
			stop := context.AfterFunc(turn, closeEditor)
			defer stop()
			line, err := editor.Readline()
			if cause := context.Cause(turn); cause != nil {
				return "", cause
			}
			return line, err
		}
		return closeEditor, nil
	}

	// Pipes retain their existing line-oriented interface.
	scan := bufio.NewScanner(in)
	lines := make(chan string)
	go func() {
		defer close(lines)
		for scan.Scan() {
			select {
			case lines <- scan.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	t.readLine = func(turn context.Context) (string, error) {
		select {
		case <-turn.Done():
			return "", context.Cause(turn)
		case line, ok := <-lines:
			if !ok {
				if err := scan.Err(); err != nil {
					return "", err
				}
				return "", io.EOF
			}
			return line, nil
		}
	}
	return func() {}, nil
}

func (t *liveTerminal) reply(_ int, text string) {
	fmt.Fprintln(t.out, text)
}

func (t *liveTerminal) progress(result outbox.Returned) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if result.Write.Run == 0 {
		if !t.received {
			t.received = true
			t.notices <- fmt.Sprintf("任务 #%d · 结果已收到，等待写回。", result.Receipt.Run)
		}
		return
	}
	if t.written.Run != 0 {
		return
	}
	t.received = true
	t.written = result.Write
	open := fmt.Sprintf("bean open %d", result.Write.Run)
	if t.readLine != nil {
		open = "/open"
	}
	t.notices <- fmt.Sprintf("任务 #%d · 可验收 · Go 回归测试通过\n%s\n输入 %s 查看本次交付。", result.Write.Run, result.Write.Path, open)
}

func (t *liveTerminal) preview(ctx context.Context) error {
	t.mu.Lock()
	want := t.written
	t.mu.Unlock()
	if want.Run == 0 {
		return domain.Pending
	}
	v, err := t.main.InspectRun(ctx, want.Run)
	if err != nil {
		return err
	}
	if v.Attempt != want.Attempt || v.WriteState != "written" || v.ActualPath != want.Path ||
		v.OutputHash != want.Hash || domain.Hash(v.File) != want.Hash || !coding.Safe(v.File) {
		return domain.BadArtifact
	}
	fmt.Fprintf(t.out, "%s · SHA-256 %s\n%s", want.Path, want.Hash, v.File)
	return nil
}

func (t *liveTerminal) ask(ctx context.Context, stage int) (string, error) {
	fmt.Fprintln(t.out, []string{"请输入获批的代码修复目标。", "请继续在原讨论输入问题。", "请按已批准方案决定是否签收。"}[stage])
	for {
		line, err := t.readLine(ctx)
		if errors.Is(err, io.EOF) {
			return "", errors.New("terminal closed")
		}
		if err != nil {
			return "", err
		}
		line = strings.TrimSpace(line)
		switch line {
		case "":
			return "", errors.New("empty user input")
		case "/open":
			if err := t.preview(ctx); err != nil {
				fmt.Fprintf(t.out, "暂时无法打开本次交付（%v）。\n", err)
			}
		default:
			return line, nil
		}
	}
}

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
	"github.com/ergochat/readline"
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
}

func (t *liveTerminal) connectInput(ctx context.Context, in, out *os.File) (func(), error) {
	if term.IsTerminal(int(in.Fd())) && term.IsTerminal(int(out.Fd())) {
		editor, err := readline.NewFromConfig(&readline.Config{
			Prompt: "> ", Stdin: in, Stdout: out, Stderr: out, HistoryLimit: -1,
		})
		if err != nil {
			return nil, err
		}
		closeEditor := func() { _ = editor.Close() }
		t.out = editor.Stderr()
		t.readLine = func(turn context.Context) (string, error) {
			stop := context.AfterFunc(turn, closeEditor)
			defer stop()
			line, err := editor.ReadLine()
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
			fmt.Fprintf(t.out, "任务 #%d · 结果已收到，等待写回。\n", result.Receipt.Run)
		}
		return
	}
	if t.written == result.Write {
		return
	}
	t.received = true
	t.written = result.Write
	open := fmt.Sprintf("bean open %d", result.Write.Run)
	if t.readLine != nil {
		open = "/open"
	}
	fmt.Fprintf(t.out, "任务 #%d · 可验收 · Go 回归测试通过\n%s\n输入 %s 查看本次交付。\n", result.Write.Run, result.Write.Path, open)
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

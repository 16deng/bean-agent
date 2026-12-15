// bean-antigravity-main adapts Antigravity CLI to Workspace's main role
// (discussion, planning, and delivery summary).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"time"
)

const (
	maxWorkspaceBytes = 2 << 20
	maxEventBytes     = 8 << 20
	maxReplyBytes     = 32768
	adapterTimeout    = 7 * time.Minute // Workspace's caller has an eight-minute deadline.
	settings          = `{"toolPermission":"request-review","allowNonWorkspaceAccess":false,"permissions":{"allow":[],"ask":[],"deny":["command(*)","unsandboxed(*)","read_file(*)","write_file(*)","read_url(*)","execute_url(*)","download_url(*)","mcp(*)"]}}`
)

var (
	modelSlug     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
	errUsage      = errors.New("usage: bean-antigravity-main --agy /absolute/path/to/agy [--model MODEL]")
	errEventLimit = errors.New("Antigravity event stream exceeds 8 MiB")
	cliEnvNames   = []string{"PATH", "HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "SystemRoot",
		"WINDIR", "TEMP", "TMP", "TMPDIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "LANG", "LC_ALL"}
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(parent context.Context, args []string, input io.Reader, output io.Writer) error {
	flags := flag.NewFlagSet("bean-antigravity-main", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	agy := flags.String("agy", "", "direct executable path to Antigravity CLI")
	model := flags.String("model", "", "optional Antigravity model slug")
	if flags.Parse(args) != nil || flags.NArg() != 0 || !filepath.IsAbs(*agy) || (*model != "" && !modelSlug.MatchString(*model)) {
		return errUsage
	}
	ctx, cancel := context.WithTimeout(parent, adapterTimeout)
	defer cancel()
	request, role, err := mainPrompt(ctx, input)
	if err != nil {
		return err
	}
	temp, err := filepath.Abs(os.TempDir())
	if err == nil {
		// The CLI reports its physical working directory, even with a symlinked TMPDIR.
		temp, err = filepath.EvalSymlinks(temp)
	}
	if err != nil {
		return errors.New("cannot resolve the Antigravity temporary directory")
	}
	root, err := os.MkdirTemp(temp, "bean-antigravity-main-")
	if err != nil {
		return errors.New("cannot create private Antigravity directory")
	}
	defer os.RemoveAll(root)
	work, settingsPath := filepath.Join(root, "work"), filepath.Join(root, "settings.json")
	if os.Mkdir(work, 0700) != nil || os.WriteFile(settingsPath, []byte(settings), 0600) != nil {
		return errors.New("cannot create private Antigravity settings")
	}
	argv := []string{"--print", "", "--input-format", "stream-json", "--output-format", "stream-json", "--mode", "plan",
		"--sandbox", "--disable-slash-commands", "--settings", settingsPath,
		"--print-timeout", "390s", "--log-file", filepath.Join(root, "agy.log")}
	if *model != "" {
		argv = append(argv, "--model", *model)
	}
	cmd := exec.CommandContext(ctx, *agy, argv...)
	cmd.Dir = work
	cmd.Env = cliEnv()
	cmd.WaitDelay = 2 * time.Second
	stream := &eventBuffer{cancel: cancel}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(request), stream, io.Discard
	err = cmd.Run()
	if stream.exceeded {
		return errEventLimit
	}
	if ctx.Err() != nil {
		return errors.New("Antigravity invocation timed out or was canceled")
	}
	if err != nil {
		return errors.New("Antigravity did not exit successfully")
	}
	answer, err := parseEvents(stream.buffer.Bytes(), work, *model, role)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(answer)
	if err != nil || len(encoded)+1 > maxWorkspaceBytes {
		return errors.New("Antigravity reply exceeds Workspace's 2 MiB limit")
	}
	if n, err := output.Write(append(encoded, '\n')); err != nil || n != len(encoded)+1 {
		return errors.New("cannot write Workspace main reply")
	}
	return nil
}

func cliEnv() []string {
	env := make([]string, 0, len(cliEnvNames)) // A nil Cmd.Env would inherit unrelated credentials.
	for _, name := range cliEnvNames {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

type eventBuffer struct {
	buffer   bytes.Buffer
	cancel   context.CancelFunc
	exceeded bool
}

func (b *eventBuffer) Write(p []byte) (int, error) {
	if len(p) > maxEventBytes-b.buffer.Len() {
		b.exceeded = true
		b.cancel()
		return 0, errEventLimit
	}
	return b.buffer.Write(p)
}

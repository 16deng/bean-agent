package workspace

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/term"
)

func bootstrapProject(ctx context.Context, repo, dir string, input *os.File, output io.Writer) error {
	root, err := repository(ctx, repo)
	if err != nil {
		return fmt.Errorf("open bean in a Git working tree: %w", err)
	}
	base, err := head(ctx, root)
	if err != nil {
		return fmt.Errorf("workspace initialization requires an existing Git commit: %w", err)
	}
	out, ok := output.(*os.File)
	if input == nil || !ok || !term.IsTerminal(int(input.Fd())) || !term.IsTerminal(int(out.Fd())) {
		return fmt.Errorf("automatic setup requires an interactive terminal: %w", errProjectNotInitialized)
	}
	c, err := discoverWorkspaceConfig(ctx, root, base)
	if err != nil {
		return err
	}
	var summary strings.Builder
	fmt.Fprintf(&summary, "Set up BeanAgent for %q\nDetected Agent CLIs and suggested roles:\n", root)
	for _, name := range []string{c.Main, c.Reviewer} {
		if name == "" {
			continue
		}
		agent := c.Agents[name]
		fmt.Fprintf(&summary, "  %s: %s (%q)\n", name, agent.Kind, agent.Command)
	}
	if len(c.Context) == 0 {
		fmt.Fprintln(&summary, "Context: (none)")
	} else {
		fmt.Fprintln(&summary, "Context:", strings.Join(c.Context, ", "))
	}
	fmt.Fprintln(&summary, "Checks:")
	if len(c.Checks) == 0 {
		fmt.Fprintln(&summary, "  (none detected)")
	}
	for _, name := range sortedKeys(c.Checks) {
		fmt.Fprintln(&summary, " ", strings.Join(c.Checks[name].Argv, " "))
	}
	fmt.Fprintln(&summary, "Initialize this project? [y/N]")
	if _, err := io.WriteString(out, summary.String()); err != nil {
		return err
	}
	confirmed, err := confirmWorkspaceSetup(ctx, input)
	if err != nil {
		return err
	}
	if !confirmed || ctx.Err() != nil {
		_, err := fmt.Fprintln(out, "Initialization canceled.")
		return err
	}
	current, err := head(ctx, root)
	if err != nil {
		return err
	}
	if current != base {
		return errors.New("Git HEAD changed during setup; run the initialization again")
	}
	s, err := createStore(ctx, root, dir, base, c)
	if err != nil {
		return err
	}
	return s.desk(ctx, input, out)
}

func confirmWorkspaceSetup(ctx context.Context, input *os.File) (bool, error) {
	type answer struct {
		y   bool
		err error
	}
	answers := make(chan answer, 1)
	go func() {
		// Leave any type-ahead in the terminal for the workbench.
		line, err := bufio.NewReader(deskTerminalReader{input}).ReadSlice('\n')
		if errors.Is(err, io.EOF) || errors.Is(err, bufio.ErrBufferFull) {
			answers <- answer{}
			return
		}
		answers <- answer{strings.EqualFold(strings.TrimSpace(string(line)), "y"), err}
	}()
	select {
	case <-ctx.Done():
		return false, nil
	case a := <-answers:
		return a.y, a.err
	}
}

func discoverWorkspaceConfig(ctx context.Context, root, base string) (Config, error) {
	var agents []Agent
	for _, kind := range []string{"codex", "claude"} {
		if executable := findBootstrapAgent(root, kind); executable != "" {
			agents = append(agents, Agent{Kind: kind, Command: executable})
		}
	}
	if len(agents) == 0 {
		return Config{}, errors.New("no supported Agent CLI found in PATH (codex or claude); use bean workspace init . /path/to/config.json to configure one manually")
	}
	// Values come from fixed roles and command lists. Unknown project types
	// can start with no checks, while explicit JSON keeps its usual validation.
	c := Config{
		Main: "lead", Reviewer: "reviewer",
		Agents: map[string]Agent{"lead": agents[0], "reviewer": agents[len(agents)-1]},
		Checks: make(map[string]Check), Parallelism: 2, Revisions: 2,
	}
	if _, err := committed(ctx, root, base, "README.md"); err == nil {
		c.Context = []string{"README.md"}
	}
	if _, err := committed(ctx, root, base, "go.mod"); err == nil {
		c.Checks["go-test"] = Check{Argv: []string{"go", "test", "./..."}}
	}
	if manifest, err := committed(ctx, root, base, "package.json"); err == nil {
		var pkg, scripts map[string]json.RawMessage
		var test string
		if json.Unmarshal([]byte(manifest), &pkg) == nil &&
			json.Unmarshal(pkg["scripts"], &scripts) == nil &&
			json.Unmarshal(scripts["test"], &test) == nil && strings.TrimSpace(test) != "" {
			c.Checks["npm-test"] = Check{Argv: []string{"npm", "test"}}
		}
	}
	return c, ctx.Err()
}

func findBootstrapAgent(root, kind string) string {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(dir) || !outsideRepository(root, dir) {
			continue
		}
		executable, err := exec.LookPath(filepath.Join(dir, kind))
		if err != nil {
			continue
		}
		resolved, err := filepath.EvalSymlinks(executable)
		if err != nil || !outsideRepository(root, resolved) {
			continue
		}
		info, err := os.Stat(resolved)
		if err == nil && info.Mode().IsRegular() {
			return resolved
		}
	}
	return ""
}

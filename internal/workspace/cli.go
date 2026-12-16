package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/16deng/bean-agent/internal/domain"
)

const usage = `bean workspace [--state DIR] COMMAND
  init REPOSITORY [CONFIG.json] | --state DIR bind-project
  attach | desk | status | run [--watch]
  set-agent AGENT PROFILE.json | remove-agent AGENT
  models AGENT | use-model AGENT (MODEL | --default)
  use-main AGENT | use-reviewer (AGENT | --none)
  discuss MESSAGE | plan MESSAGE | approve PLAN_SHA256 | close
  comment ISSUE TASK|- MESSAGE | retry TASK EVIDENCE
  receipt ISSUE [TASK ATTEMPT] | patch ISSUE [TASK ATTEMPT] | accept ISSUE SHA256
  apply ISSUE [--branch NAME]`

func Command(args []string, input *os.File, output, diagnostics io.Writer) error {
	return command(args, input, output, diagnostics, false)
}

func OpenProject(input *os.File, output, diagnostics io.Writer) error {
	return command([]string{"desk"}, input, output, diagnostics, true)
}

func command(args []string, input *os.File, output, diagnostics io.Writer, currentProject bool) error {
	flags := flag.NewFlagSet("bean workspace", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	dir := flags.String("state", os.Getenv("BEAN_WORKSPACE"), "private workspace state directory")
	flags.Usage = func() { fmt.Fprintln(diagnostics, usage) }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	args = flags.Args()
	if len(args) == 0 {
		fmt.Fprintln(output, usage)
		return nil
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	encode := func(value any) error {
		e := json.NewEncoder(output)
		e.SetIndent("", "  ")
		return e.Encode(value)
	}
	if args[0] == "init" {
		if len(args) == 2 {
			return bootstrapProject(ctx, args[1], *dir, input, output)
		}
		if len(args) != 3 {
			return errors.New("usage: bean workspace [--state DIR] init REPOSITORY [CONFIG.json]")
		}
		b, err := os.ReadFile(args[2])
		if err != nil {
			return err
		}
		var config Config
		if err = decodeInitConfig(b, &config); err != nil {
			return fmt.Errorf("invalid workspace configuration: %w", err)
		}
		s, err := initStore(ctx, args[1], *dir, config)
		if err != nil {
			return err
		}
		return encode(map[string]string{"workspace": s.Dir})
	}
	var s Store
	var err error
	if currentProject || *dir == "" {
		s, err = currentProjectStore(ctx, *dir)
	} else {
		s, err = openStore(*dir)
	}
	if currentProject && errors.Is(err, errProjectNotInitialized) {
		return bootstrapProject(ctx, ".", *dir, input, output)
	}
	if err != nil {
		return err
	}
	switch args[0] {
	case "bind-project":
		if len(args) == 1 && *dir != "" {
			return s.bindProject(ctx)
		}
	case "status":
		if len(args) == 1 {
			state, err := s.read()
			if err != nil {
				return err
			}
			return encode(state)
		}
	case "run":
		if len(args) == 1 || (len(args) == 2 && args[1] == "--watch") {
			return s.run(ctx, len(args) == 1)
		}
	case "desk":
		if len(args) == 1 {
			out, ok := output.(*os.File)
			if !ok {
				return errors.New("desk requires a terminal")
			}
			return s.desk(ctx, input, out)
		}
	case "attach":
		if len(args) == 1 {
			return s.attach(ctx, input, output, diagnostics)
		}
	case "use-main":
		if len(args) == 2 {
			return s.switchMain(args[1])
		}
	case "use-reviewer":
		if len(args) == 2 {
			reviewer := args[1]
			if reviewer == "--none" {
				reviewer = ""
			}
			return s.useReviewer(reviewer)
		}
	case "set-agent":
		if len(args) == 3 {
			data, err := os.ReadFile(args[2])
			if err != nil {
				return err
			}
			var agent Agent
			if err := decode(data, &agent); err != nil {
				return fmt.Errorf("read Agent profile: %w", err)
			}
			return s.setAgent(args[1], agent)
		}
	case "remove-agent":
		if len(args) == 2 {
			return s.removeAgent(args[1])
		}
	case "models":
		if len(args) == 2 {
			catalog, err := s.models(ctx, args[1])
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(output, catalog)
			return err
		}
	case "use-model":
		if len(args) == 3 {
			model := args[2]
			if model == "--default" {
				model = ""
			}
			return s.useModel(args[1], model)
		}
	case "discuss", "plan":
		if len(args) >= 2 {
			result, err := s.discuss(ctx, strings.Join(args[1:], " "), args[0] == "plan")
			if err != nil {
				return err
			}
			return encode(result)
		}
	case "approve":
		if len(args) == 2 {
			return s.approve(ctx, args[1])
		}
	case "close":
		if len(args) == 1 {
			return s.closeIssue()
		}
	case "comment":
		if len(args) >= 4 {
			i, err := positive(args[1])
			if err != nil {
				return err
			}
			task := args[2]
			if task == "-" {
				task = ""
			}
			return s.comment(i, task, strings.Join(args[3:], " "))
		}
	case "retry":
		if len(args) >= 3 {
			return s.retry(args[1], strings.Join(args[2:], " "))
		}
	case "patch", "receipt":
		if len(args) == 2 || len(args) == 4 {
			i, err := positive(args[1])
			if err != nil {
				return err
			}
			task, attempt := "integration", 1
			if len(args) == 4 {
				task = args[2]
				attempt, err = positive(args[3])
				if err != nil {
					return err
				}
			}
			c, err := s.openCandidate(i, task, attempt)
			if err != nil {
				return err
			}
			if args[0] == "patch" {
				_, err = output.Write(c.Patch)
				return err
			}
			return encode(c)
		}
	case "accept":
		if len(args) == 3 {
			i, err := positive(args[1])
			if err != nil {
				return err
			}
			return s.accept(i, args[2])
		}
	case "apply":
		if len(args) == 2 || (len(args) == 4 && args[2] == "--branch") {
			i, err := positive(args[1])
			if err != nil {
				return err
			}
			branch := ""
			if len(args) == 4 {
				branch = args[3]
				if branch == "" {
					return errors.New("branch name must not be empty")
				}
			}
			res, err := s.ApplyAcceptedPatch(ctx, i, "", branch)
			if err != nil {
				return err
			}
			return encode(res)
		}
	}
	return errors.New(usage)
}

func (s Store) switchMain(agent string) error {
	return s.switchMainDiscussionCommand(agent, "")
}

func (s Store) switchMainDiscussionCommand(agent, id string) error {
	return s.updateDiscussionCommand(id, func(st *State) error {
		if _, ok := st.Config.Agents[agent]; !ok {
			return errors.New("unknown main Agent")
		}
		st.Config.Main = agent
		return nil
	})
}

func (s Store) openCandidate(issue int, task string, number int) (Candidate, error) {
	state, err := s.read()
	if err != nil {
		return Candidate{}, err
	}
	i, err := state.issue(issue)
	if err != nil {
		return Candidate{}, err
	}
	sha := ""
	if task == "integration" && number == 1 {
		sha = i.Final
	} else if run, ok := i.Runs[task]; ok && number <= len(run.Attempts) && number > 0 {
		sha = run.Attempts[number-1].Candidate
	}
	if sha == "" {
		return Candidate{}, errors.New("the requested version has no registered delivery")
	}
	return s.candidate(i, task, number, sha)
}

func positive(arg string) (int, error) {
	number, err := strconv.Atoi(arg)
	if err != nil || number < 1 {
		return 0, fmt.Errorf("expected a positive ID, got %q", arg)
	}
	return number, nil
}

func (s Store) attach(ctx context.Context, input io.Reader, out, diagnostics io.Writer) error {
	if err := s.verifyExecutionProject(ctx); err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	// This tmux session is scoped to the project state and run by its owner.
	// Multiple command arguments make tmux use exec instead of a shell string.
	name := "bean-" + domain.Hash([]byte(s.Dir))[:16]
	cmd := exec.CommandContext(ctx, "tmux", "new-session", "-A", "-s", name,
		executable, "workspace", "--state", s.Dir, "desk")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, out, diagnostics
	return cmd.Run()
}

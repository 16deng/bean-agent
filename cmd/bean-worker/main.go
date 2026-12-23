// Command bean-worker is the cross-machine execution role. It carries the
// headless single-run worker and the background claim daemon entrypoint.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/16deng/bean-agent/internal/workercli"
)

const usage = `bean-worker - BeanAgent execution role

Usage:
  bean-worker pair --url URL --state NEW_DIRECTORY < pairing-envelope.json
  bean-worker run-once --url URL --state DIRECTORY --repo ROOT --project PROJECT --harness command --role ROLE --run RUN --attempt N --completion-key KEY [--warm-pool=1] -- /absolute/command [args...]
  bean-worker run-pty --url URL --state DIRECTORY --repo ROOT --project PROJECT --harness command --role ROLE --run RUN --attempt N --completion-key KEY [--warm-pool=1] -- /absolute/command [args...]
  bean-worker attach <session>
  bean-worker eligible-runs --url URL --state DIRECTORY --project PROJECT --harness HARNESS --role ROLE --kind execute|review
  bean-worker daemon --url URL --state DIRECTORY --project PROJECT --harness HARNESS --role ROLE --kind execute|review [--interval 15s]
  bean-worker version`

const daemonUsage = "usage: bean-worker daemon --url URL --state DIRECTORY --project PROJECT --harness HARNESS --role ROLE --kind execute|review [--interval 15s]"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		if len(args) == 0 {
			return errors.New(usage)
		}
		fmt.Fprintln(os.Stdout, usage)
		return nil
	}
	if args[0] == "worker" {
		args = args[1:]
		if len(args) == 0 {
			return errors.New(usage)
		}
	}
	switch args[0] {
	case "version", "--version":
		_, err := fmt.Fprintln(os.Stdout, "bean-worker")
		return err
	case "pair":
		return workercli.Pair(context.Background(), args[1:], os.Stdin, os.Stdout)
	case "eligible-runs":
		return workercli.ListEligibleRuns(context.Background(), args[1:], os.Stdout)
	case "run-once":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runWorkerOnce(ctx, args[1:], os.Stdout)
	case "run-pty":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runWorkerPTY(ctx, args[1:], os.Stdout)
	case "attach":
		return workercli.Attach(context.Background(), args[1:], os.Stdin, os.Stdout)
	case "daemon":
		return runDaemon(args[1:])
	default:
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
}

func runDaemon(args []string) error {
	const selectorCount = 12
	if len(args) < selectorCount {
		return errors.New(daemonUsage)
	}
	interval := 15 * time.Second
	selector := append([]string(nil), args[:selectorCount]...)
	if len(args) == selectorCount+2 && args[selectorCount] == "--interval" {
		parsed, err := time.ParseDuration(args[selectorCount+1])
		if err != nil || parsed < time.Second {
			return errors.New("--interval must be at least 1s")
		}
		interval = parsed
	} else if len(args) != selectorCount {
		return errors.New(daemonUsage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := workercli.ListEligibleRuns(ctx, selector, os.Stdout); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "eligible-runs scan failed:", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

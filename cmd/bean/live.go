package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/live"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func liveCode(args []string, mainClient client.Client) error {
	resume := args[0] == "resume-code"
	scripted := !resume && len(args) == 4 && args[3] == "--scripted"
	if len(args) != 3 && !scripted {
		return errors.New(clientUsage)
	}
	rev, e := postgres.Revision(args[1])
	if e != nil {
		return e
	}
	worker := os.Getenv("BEAN_EXECUTOR_TOKEN")
	if worker == "" || worker == mainClient.Token {
		return errors.New("supply the separate worker credential in BEAN_EXECUTOR_TOKEN to the trusted local launcher")
	}
	signalCtx, end := signal.NotifyContext(context.Background(), os.Interrupt)
	defer end()
	ctx, cancel := context.WithTimeout(signalCtx, 10*time.Minute)
	defer cancel()
	o := live.Options{Main: mainClient, Worker: client.Client{Addr: mainClient.Addr, Token: worker}, Canary: os.Getenv("BEAN_TEST_CANARY"), Hold: scripted}
	if resume {
		result, err := live.Resume(ctx, o, rev, args[2])
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	}
	o.Selection = domain.Selection{Revision: rev, Digest: args[2]}
	if !scripted {
		scan := bufio.NewScanner(os.Stdin)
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
		o.Ask = func(turnCtx context.Context, stage int) (string, error) {
			fmt.Fprintln(os.Stderr, []string{"请输入获批的代码修复目标。", "请继续在原讨论输入问题。", "后台已返回，请在原讨论检查交付并决定是否签收。"}[stage])
			var input string
			var ok bool
			select {
			case <-turnCtx.Done():
				return "", context.Cause(turnCtx)
			case input, ok = <-lines:
			}
			if !ok {
				return "", errors.New("terminal closed")
			}
			v := strings.TrimSpace(input)
			if v == "" {
				return "", errors.New("empty user input")
			}
			return v, nil
		}
	}
	o.Reply = func(_ int, text string) { fmt.Fprintln(os.Stderr, text) }
	result, e := live.Run(ctx, o)
	if e != nil {
		return e
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}

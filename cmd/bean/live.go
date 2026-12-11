package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/signal"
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
	terminal := newLiveTerminal(mainClient, os.Stderr)
	if !scripted {
		closeInput, err := terminal.connectInput(ctx, os.Stdin, os.Stderr)
		if err != nil {
			return err
		}
		defer closeInput()
		o.Ask = terminal.ask
	}
	o.DeliveryProgress = terminal.progress
	o.Reply = terminal.reply
	defer terminal.showNotices(ctx)()
	result, e := live.Run(ctx, o)
	if e != nil {
		return e
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/outbox"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func retryResult(c client.Client, args []string, out io.Writer) error {
	wait := len(args) == 3 && args[2] == "--wait"
	if len(args) != 2 && !wait {
		return errors.New(clientUsage)
	}
	if wait && (os.Getenv("BEAN_ADDR") == "" || os.Getenv("BEAN_OUTBOX") == "") {
		return errors.New("set BEAN_ADDR and BEAN_OUTBOX for a waiting result retry")
	}
	id, err := postgres.Revision(args[0])
	if err != nil {
		return err
	}
	box, err := outbox.OpenWorker()
	if err != nil {
		return err
	}
	defer box.Close()

	var ctx context.Context
	var stop context.CancelFunc
	resend := box.Resend
	if wait {
		ctx, stop = signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		resend = box.WaitResend
	} else {
		ctx, stop = context.WithTimeout(context.Background(), 3*time.Minute)
	}
	defer stop()

	key := outbox.Key{Run: id, Attempt: args[1]}
	v, err := resend(ctx, c, key)
	if err == nil {
		return json.NewEncoder(out).Encode(v)
	}
	if wait && ctx.Err() != nil {
		return nil
	}
	return err
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/signal"
	"strconv"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

const followUsage = "bean follow-watch REV RUN EPOCH"

func followWatch(c client.Client, args []string, out io.Writer) error {
	if len(args) != 3 {
		return errors.New("usage: " + followUsage)
	}
	revision, err := postgres.Revision(args[0])
	if err != nil {
		return err
	}
	run, err := strconv.Atoi(args[1])
	if err != nil || run < 1 {
		return domain.Invalid
	}
	epoch, err := postgres.Revision(args[2])
	if err != nil {
		return err
	}
	signals, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(signals, 300*time.Second)
	defer cancel()
	result, err := c.WaitForFollow(ctx, domain.FollowClaimInput{Revision: revision, ExpectedRun: run, ExpectedEpoch: epoch})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}

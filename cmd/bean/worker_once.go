package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"

	"github.com/16deng/bean-agent/internal/workerengine"
)

const workerOnceUsage = "bean worker run-once --url URL --state DIRECTORY --repo ROOT --project PROJECT --harness command --role ROLE --run RUN --attempt N --completion-key KEY -- /absolute/command [args...]"

func runWorkerOnce(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 20 || args[0] != "--url" || args[2] != "--state" || args[4] != "--repo" ||
		args[6] != "--project" || args[8] != "--harness" || args[9] != "command" || args[10] != "--role" ||
		args[12] != "--run" || args[14] != "--attempt" || args[16] != "--completion-key" || args[18] != "--" {
		return errors.New(workerOnceUsage)
	}
	attempt, err := strconv.Atoi(args[15])
	if err != nil || strconv.Itoa(attempt) != args[15] || attempt < 1 {
		return errors.New(workerOnceUsage)
	}
	receipt, err := workerengine.RunOnce(ctx, workerengine.OnceOptions{
		URL: args[1], State: args[3], Repository: args[5], ProjectID: args[7], Role: args[11],
		RunID: args[13], Attempt: attempt, CompletionKey: args[17], Command: args[19:],
	})
	if receipt.DeliveryID != "" {
		if writeErr := json.NewEncoder(out).Encode(receipt); writeErr != nil {
			return errors.Join(err, errors.New("completion acknowledged but could not write receipt"))
		}
	}
	return err
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/inputbundle"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func codingInputs(ctx context.Context, c client.Client, args []string, in io.Reader, out io.Writer) error {
	if len(args) != 3 {
		return errors.New(clientUsage)
	}
	run, err := postgres.Revision(args[1])
	attempt := args[2]
	if err != nil || !domain.ValidRequestKey(attempt) {
		return domain.Invalid
	}
	var payload inputbundle.CodingPayload
	if args[0] == "send-inputs" {
		payload, err = c.CodingInputs(ctx, run, attempt)
	} else {
		payload, err = receiveCodingInputs(ctx, c, in, run, attempt)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(payload)
}

func receiveCodingInputs(ctx context.Context, c client.Client, in io.Reader, run int, attempt string) (inputbundle.CodingPayload, error) {
	payload, err := client.ReadCodingInputs(in, run, attempt)
	if err != nil {
		return inputbundle.CodingPayload{}, err
	}
	manifest, err := c.CodingInputManifest(ctx, run, attempt)
	if err != nil {
		return inputbundle.CodingPayload{}, err
	}
	return manifest.Verify(payload)
}

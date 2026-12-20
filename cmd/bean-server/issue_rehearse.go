//go:build linux

package main

import (
	"context"
	"encoding/json"
	"io"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

func rehearseIssue(ctx context.Context, c client.Client, args []string, output io.Writer) error {
	if len(args) != 8 {
		return domain.Invalid
	}
	s, err := parseIssueSelection(args[:5])
	if err != nil {
		// Rehearse reports invalid selections without export's field prefix.
		return domain.Invalid
	}
	v, err := openDelivery(ctx, c, s.Run)
	if err != nil {
		return err
	}
	result, err := project.RehearseReport(args[5], args[6], args[7], s, v)
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(result)
}

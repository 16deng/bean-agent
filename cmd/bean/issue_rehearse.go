//go:build linux

package main

import (
	"context"
	"encoding/json"
	"io"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func rehearseIssue(ctx context.Context, c client.Client, args []string, output io.Writer) error {
	if len(args) != 8 {
		return domain.Invalid
	}
	var s project.IssueExportSelection
	for i, dst := range map[int]*int{0: &s.Run, 1: &s.Issue, 3: &s.Revision} {
		n, err := postgres.Revision(args[i])
		if err != nil {
			return err
		}
		*dst = n
	}
	s.Attempt, s.SHA256 = args[2], args[4]
	if err := s.Validate(); err != nil {
		return err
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

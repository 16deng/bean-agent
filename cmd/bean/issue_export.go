//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

// parseIssueSelection validates the RUN ISSUE ATTEMPT REV SHA256 prefix shared by export and rehearse.
func parseIssueSelection(args []string) (project.IssueExportSelection, error) {
	var s project.IssueExportSelection
	if len(args) != 5 {
		return s, domain.Invalid
	}
	for _, field := range []struct {
		name string
		arg  string
		id   *int
	}{{"run_id", args[0], &s.Run}, {"issue_id", args[1], &s.Issue}, {"revision", args[3], &s.Revision}} {
		n, err := postgres.Revision(field.arg)
		if err != nil || n <= 0 {
			return s, fmt.Errorf("%s: %w", field.name, domain.Invalid)
		}
		*field.id = n
	}
	s.Attempt, s.SHA256 = args[2], args[4]
	return s, s.Validate()
}

func exportIssue(ctx context.Context, c client.Client, args []string, output io.Writer) error {
	if len(args) != 6 || args[5] == "" {
		return domain.Invalid
	}
	s, err := parseIssueSelection(args[:5])
	if err != nil {
		return err
	}
	v, err := openDelivery(ctx, c, s.Run)
	if err != nil {
		return err
	}
	result, err := project.ExportIssueFiles(args[5], s, v)
	if result.File == "" {
		return err
	}
	if writeErr := json.NewEncoder(output).Encode(result); writeErr != nil {
		if err != nil {
			return errors.Join(err, writeErr)
		}
		return writeErr
	}
	return err
}

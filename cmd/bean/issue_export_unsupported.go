//go:build !linux && !darwin

package main

import (
	"context"
	"io"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func exportIssue(context.Context, client.Client, []string, io.Writer) error {
	return domain.Unavailable
}

//go:build !linux

package main

import (
	"context"
	"errors"
	"io"

	"github.com/16deng/bean-agent/internal/client"
)

func rehearseIssue(context.Context, client.Client, []string, io.Writer) error {
	return errors.New("report rehearsal is supported only on Linux")
}

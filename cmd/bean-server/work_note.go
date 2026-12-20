package main

import (
	"context"
	"errors"
	"io"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

const workNoteUsage = "work-note accepted PROJECT DELIVERY SHA256"

func workNotes(ctx context.Context, c client.Client, args []string, _ io.Reader, out io.Writer) error {
	if len(args) != 4 || args[0] != "accepted" {
		return errors.New("usage: bean-server " + workNoteUsage)
	}
	if !domain.ValidProjectID(args[1]) || !domain.ValidRequestKey(args[2]) || !domain.ValidDigest(args[3]) {
		return domain.Invalid
	}
	note, err := c.AcceptedWorkflowWorkNote(ctx, args[1], args[2], args[3])
	if err != nil {
		return err
	}
	n, err := out.Write([]byte(note.Body))
	if err == nil && n != len(note.Body) {
		return io.ErrShortWrite
	}
	return err
}

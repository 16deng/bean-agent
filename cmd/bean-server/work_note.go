package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

const workNoteUsage = "work-note append RUN ATTEMPT INPUT_SHA256 KEY | work-note list ISSUE [AFTER_ID] | work-note open ISSUE NOTE_ID SHA256 | work-note accepted PROJECT DELIVERY SHA256"

func workNotes(ctx context.Context, c client.Client, args []string, in io.Reader, out io.Writer) error {
	if len(args) < 2 {
		return errors.New("usage: bean " + workNoteUsage)
	}
	if args[0] == "accepted" {
		if len(args) != 4 {
			return errors.New("usage: bean " + workNoteUsage)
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
	number, err := postgres.Revision(args[1])
	if err != nil {
		return err
	}
	switch {
	case args[0] == "append" && len(args) == 5:
		if !domain.ValidRequestKey(args[2]) || !domain.ValidDigest(args[3]) || !domain.ValidRequestKey(args[4]) {
			return domain.Invalid
		}
		b, err := io.ReadAll(io.LimitReader(in, domain.MaxProjectMarkdownBytes+1))
		if err != nil {
			return err
		}
		v := domain.WorkNoteInput{InputDigest: args[3], Digest: domain.Hash(b), Markdown: b}
		note, err := c.AppendWorkNote(ctx, number, args[2], args[4], v)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(note)
	case args[0] == "list" && (len(args) == 2 || len(args) == 3):
		var after int64
		if len(args) == 3 {
			after, err = domain.ParseEventCursor(args[2])
			if err != nil {
				return err
			}
		}
		page, err := c.ListWorkNotes(ctx, number, after)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(page)
	case args[0] == "open" && len(args) == 4:
		id, err := domain.ParseEventCursor(args[2])
		if err != nil {
			return err
		}
		note, err := c.ReadWorkNote(ctx, number, id, args[3])
		if err != nil {
			return err
		}
		n, err := out.Write(note.Markdown)
		if err == nil && n != len(note.Markdown) {
			return io.ErrShortWrite
		}
		return err
	default:
		return errors.New("usage: bean " + workNoteUsage)
	}
}

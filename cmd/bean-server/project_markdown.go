package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

const projectMarkdownUsage = "knowledge save NAME EXPECTED_VERSION | knowledge history NAME [BEFORE_VERSION] | knowledge read NAME VERSION SHA256 | knowledge search [QUERY [AFTER_ALIAS]] | knowledge prepare TITLE ISSUE NOTE_ID WORK_SHA256 [ISSUE NOTE_ID WORK_SHA256 ...] | knowledge curate NAME EXPECTED_VERSION ISSUE NOTE_ID WORK_SHA256 [ISSUE NOTE_ID WORK_SHA256 ...] | knowledge source NAME VERSION SHA256 | knowledge sources NAME VERSION SHA256 | knowledge export NAME VERSION SHA256 [START END] | knowledge import NAME EXPECTED_VERSION EXPORT_SHA256 | knowledge origin NAME VERSION SHA256"

const knowledgePairUsage = "draft-code main|owner --knowledge-pair BYTES NAME VERSION SHA256 REASON NAME VERSION SHA256 REASON [--review-owner]"

func knowledgePairDraft(args []string) (domain.KnowledgePairDraft, error) {
	var req domain.KnowledgePairDraft
	if len(args) != 12 && len(args) != 13 {
		return req, errors.New("usage: bean " + knowledgePairUsage)
	}
	budget, err := strconv.Atoi(args[3])
	if err != nil {
		return req, domain.Invalid
	}
	req.Acceptor, req.BudgetBytes = args[1], budget
	if len(args) == 13 {
		if args[12] != "--review-owner" {
			return req, domain.Invalid
		}
		req.Reviewer = "owner"
	}
	for _, i := range []int{4, 8} {
		version, err := postgres.Revision(args[i+1])
		if err != nil {
			return req, err
		}
		req.Choices = append(req.Choices, domain.KnowledgeChoice{
			ProjectMarkdownReceipt: domain.ProjectMarkdownReceipt{Alias: args[i], Version: version, Digest: args[i+2]}, Reason: args[i+3],
		})
	}
	return req, req.Validate()
}

func projectMarkdown(ctx context.Context, c client.Client, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) >= 2 && args[0] == "prepare" {
		return prepareProjectMarkdown(ctx, c, args[1], args[2:], stdout)
	}
	if len(args) > 0 && args[0] == "search" {
		var req domain.ProjectMarkdownSearch
		switch len(args) {
		case 3:
			req.After = args[2]
			fallthrough
		case 2:
			req.Query = args[1]
		case 1:
		default:
			return errors.New("usage: bean knowledge search [QUERY [AFTER_ALIAS]]")
		}
		page, err := c.SearchProjectMarkdown(ctx, req)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(page)
	}
	if len(args) < 2 || !domain.ValidProjectMarkdownAlias(args[1]) {
		return errors.New("usage: bean " + projectMarkdownUsage + " (NAME: lowercase ASCII letter followed by up to 63 lowercase letters, digits, underscores or hyphens)")
	}
	alias := args[1]
	path := "/v1/threads/ledger/project-markdown/" + alias
	switch {
	case args[0] == "history" && (len(args) == 2 || len(args) == 3):
		path += "/history"
		var before int
		if len(args) == 3 {
			var err error
			before, err = postgres.Revision(args[2])
			if err != nil {
				return err
			}
			path += "?before=" + strconv.Itoa(before)
		}
		var page domain.ProjectMarkdownHistory
		if err := c.Value(ctx, "GET", path, nil, &page); err != nil {
			return err
		}
		if page.Versions == nil || len(page.Versions) > domain.ProjectMarkdownPageSize {
			return errors.New("invalid Markdown history page")
		}
		for _, receipt := range page.Versions {
			if receipt.Validate() != nil || receipt.Alias != alias || (before != 0 && receipt.Version >= before) {
				return errors.New("invalid Markdown history receipt")
			}
			before = receipt.Version
		}
		if page.NextBefore != 0 && (len(page.Versions) != domain.ProjectMarkdownPageSize || page.NextBefore != before) {
			return errors.New("invalid Markdown history cursor")
		}
		return json.NewEncoder(stdout).Encode(page)
	case args[0] == "save" && len(args) == 3:
		req, err := readProjectMarkdownSave(alias, args[2], stdin)
		if err != nil {
			return err
		}
		expected := *req.Expected
		var receipt domain.ProjectMarkdownReceipt
		if err := c.Value(ctx, "POST", path, req, &receipt); err != nil {
			if errors.Is(err, domain.Stale) {
				return fmt.Errorf("save %s at expected version %d: %w; confirm the current version before trying again", alias, expected, err)
			}
			return fmt.Errorf("save %s: %w", alias, err)
		}
		if receipt != (domain.ProjectMarkdownReceipt{Alias: alias, Version: expected + 1, Digest: req.Digest}) {
			return errors.New("save returned an unexpected Markdown receipt")
		}
		return json.NewEncoder(stdout).Encode(receipt)
	case args[0] == "curate" && len(args) >= 6 && (len(args)-3)%3 == 0:
		return curateProjectMarkdown(ctx, c, args, stdin, stdout)
	case args[0] == "import" && len(args) == 4:
		return importProjectMarkdown(ctx, c, alias, args[2], args[3], stdin, stdout)
	case (args[0] == "export" && (len(args) == 4 || len(args) == 6)) ||
		((args[0] == "read" || args[0] == "source" || args[0] == "sources" || args[0] == "origin") && len(args) == 4):
		version, err := postgres.Revision(args[2])
		selected := domain.ProjectMarkdownReceipt{Alias: alias, Version: version, Digest: args[3]}
		if err != nil || selected.Validate() != nil {
			return errors.New(args[0] + " requires a positive bounded VERSION and lowercase SHA256 from a save receipt")
		}
		if args[0] == "export" {
			return exportProjectMarkdown(ctx, c, selected, args[4:], stdout)
		}
		if args[0] == "origin" {
			receipt, err := c.ProjectMarkdownImportOrigin(ctx, selected)
			if err != nil {
				return fmt.Errorf("import origin of %s version %d: %w", alias, version, err)
			}
			return json.NewEncoder(stdout).Encode(receipt)
		}
		if args[0] == "source" {
			receipt, err := c.ProjectMarkdownProvenance(ctx, selected)
			if err != nil {
				return fmt.Errorf("source of %s version %d: %w", alias, version, err)
			}
			return json.NewEncoder(stdout).Encode(receipt)
		}
		if args[0] == "sources" {
			receipt, err := c.ProjectMarkdownSources(ctx, selected)
			if err != nil {
				return fmt.Errorf("sources of %s version %d: %w", alias, version, err)
			}
			return json.NewEncoder(stdout).Encode(receipt)
		}
		var doc domain.ProjectMarkdown
		path += "/" + strconv.Itoa(version) + "/" + selected.Digest
		if err := c.Value(ctx, "GET", path, nil, &doc); err != nil {
			return fmt.Errorf("read %s version %d: %w", alias, version, err)
		}
		if doc.ProjectMarkdownReceipt != selected || doc.Validate() != nil {
			return errors.New("read returned Markdown that does not match the selected receipt")
		}
		n, err := stdout.Write(doc.Content)
		if err == nil && n != len(doc.Content) {
			return io.ErrShortWrite
		}
		return err
	default:
		return errors.New("usage: bean " + projectMarkdownUsage)
	}
}

func curateProjectMarkdown(ctx context.Context, c client.Client, args []string, stdin io.Reader, stdout io.Writer) error {
	alias := args[1]
	sources, err := parseWorkNoteSelections(args[3:])
	if err != nil {
		return fmt.Errorf("curate: %w", err)
	}
	req, err := readProjectMarkdownSave(alias, args[2], stdin)
	if err != nil {
		return err
	}
	if len(sources) == 1 {
		receipt, err := c.CurateProjectMarkdown(ctx, alias, domain.ProjectMarkdownCuration{ProjectMarkdownSave: req, Source: sources[0]})
		if err != nil {
			return fmt.Errorf("curate %s at expected version %d: %w", alias, *req.Expected, err)
		}
		return json.NewEncoder(stdout).Encode(receipt)
	}
	receipt, err := c.CurateProjectMarkdownMany(ctx, alias, domain.ProjectMarkdownMultiCuration{ProjectMarkdownSave: req, Sources: sources})
	if err != nil {
		return fmt.Errorf("curate %s at expected version %d: %w", alias, *req.Expected, err)
	}
	return json.NewEncoder(stdout).Encode(receipt)
}

func prepareProjectMarkdown(ctx context.Context, c client.Client, title string, args []string, out io.Writer) error {
	sources, err := parseWorkNoteSelections(args)
	if err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	draft, err := c.PrepareProjectMarkdown(ctx, domain.ProjectMarkdownPreparation{Title: title, Sources: sources})
	if err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	n, err := out.Write(draft.Content)
	if err == nil && n != len(draft.Content) {
		return io.ErrShortWrite
	}
	return err
}

func parseWorkNoteSelections(args []string) ([]domain.WorkNoteSelection, error) {
	if len(args) == 0 || len(args)%3 != 0 {
		return nil, errors.New("provide ISSUE NOTE_ID WORK_SHA256 for each work-note receipt")
	}
	count := len(args) / 3
	if count > domain.MaxProjectMarkdownSources {
		return nil, fmt.Errorf("provide up to %d work-note receipts", domain.MaxProjectMarkdownSources)
	}
	sources := make([]domain.WorkNoteSelection, 0, count)
	for i := 0; i < len(args); i += 3 {
		issue, err := postgres.Revision(args[i])
		if err != nil {
			return nil, err
		}
		id, err := domain.ParseEventCursor(args[i+1])
		source := domain.WorkNoteSelection{Issue: issue, ID: id, Digest: args[i+2]}
		if err != nil || source.Validate() != nil {
			return nil, errors.New("provide ISSUE NOTE_ID WORK_SHA256 from each work-note receipt")
		}
		sources = append(sources, source)
	}
	if err := domain.ValidateProjectMarkdownSources(sources); err != nil {
		return nil, errors.New("provide distinct work-note receipts")
	}
	return sources, nil
}

func readProjectMarkdownSave(alias, version string, stdin io.Reader) (domain.ProjectMarkdownSave, error) {
	var req domain.ProjectMarkdownSave
	expected, err := strconv.Atoi(version)
	if err != nil || expected < 0 || expected >= domain.MaxProjectMarkdownVersion {
		return req, errors.New("EXPECTED_VERSION must be 0 through 2147483646; use 0 for a new alias")
	}
	// Read one sentinel byte beyond the limit to reject, not truncate.
	b, err := io.ReadAll(io.LimitReader(stdin, domain.MaxProjectMarkdownBytes+1))
	if err != nil {
		return req, fmt.Errorf("read Markdown stdin: %w", err)
	}
	req = domain.ProjectMarkdownSave{Expected: &expected, Digest: domain.Hash(b), Content: b}
	if err := req.Validate(alias); err != nil {
		return domain.ProjectMarkdownSave{}, errors.New("stdin must contain nonblank UTF-8 Markdown of at most 8192 bytes")
	}
	return req, nil
}

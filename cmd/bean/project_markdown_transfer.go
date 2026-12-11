package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func exportProjectMarkdown(ctx context.Context, c client.Client, selected domain.ProjectMarkdownReceipt, offsets []string, out io.Writer) error {
	var span *domain.ProjectMarkdownSpan
	if len(offsets) == 2 {
		start, startErr := strconv.Atoi(offsets[0])
		end, endErr := strconv.Atoi(offsets[1])
		span = &domain.ProjectMarkdownSpan{Start: start, End: end}
		if startErr != nil || endErr != nil || span.Validate() != nil {
			return errors.New("START and END must select a nonempty UTF-8 byte range within 0 through 8192")
		}
	}
	bundle, err := c.ExportProjectMarkdown(ctx, selected, span)
	if err != nil {
		return fmt.Errorf("export %s version %d: %w", selected.Alias, selected.Version, err)
	}
	return json.NewEncoder(out).Encode(bundle)
}

func importProjectMarkdown(ctx context.Context, c client.Client, alias, version, digest string, in io.Reader, out io.Writer) error {
	expected, err := strconv.Atoi(version)
	if err != nil || expected < 0 || expected >= domain.MaxProjectMarkdownVersion || !domain.ValidDigest(digest) {
		return errors.New("provide EXPECTED_VERSION from 0 through 2147483646 and the recorded lowercase EXPORT_SHA256")
	}
	const maxExportJSONBytes = 16384
	b, err := io.ReadAll(io.LimitReader(in, maxExportJSONBytes+1))
	if err != nil {
		return fmt.Errorf("read export stdin: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var bundle domain.ProjectMarkdownExport
	if len(b) > maxExportJSONBytes || dec.Decode(&bundle) != nil || dec.Decode(new(any)) != io.EOF || bundle.Digest != digest || bundle.Validate() != nil {
		return errors.New("stdin must contain one intact Markdown export matching EXPORT_SHA256")
	}
	receipt, err := c.ImportProjectMarkdown(ctx, alias, domain.ProjectMarkdownImport{Expected: &expected, Export: bundle})
	if err != nil {
		return fmt.Errorf("import %s at expected version %d: %w", alias, expected, err)
	}
	return json.NewEncoder(out).Encode(receipt)
}

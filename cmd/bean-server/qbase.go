package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/qbase"
)

const (
	qbaseInspectUsage        = "usage: bean qbase inspect --vault DIR --project-dir REL [--source REL] [--source-dir REL]"
	qbaseExportWorkNoteUsage = "usage: bean qbase export-work-note PROJECT DELIVERY SHA256 --vault DIR --project-dir REL [--name FILE]"
	qbaseImportNoteUsage     = "usage: bean qbase import-note PROJECT ALIAS EXPECTED_VERSION --vault DIR --path REL [--project-dir REL] [--start N --end M]"
	qbaseNoteSourceUsage     = "usage: bean qbase note-source PROJECT ALIAS VERSION"
	qbaseUsage               = qbaseInspectUsage + " | " + qbaseExportWorkNoteUsage + " | " + qbaseImportNoteUsage + " | " + qbaseNoteSourceUsage
)

func runQBase(args []string, out io.Writer, controlFactory func() (client.Client, error)) error {
	if len(args) < 1 {
		return errors.New(qbaseUsage)
	}
	switch args[0] {
	case "inspect":
		return runQBaseInspect(args[1:], out)
	case "export-work-note":
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		return runQBaseExportWorkNote(ctx, controlFactory, args[1:], out)
	case "import-note":
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		return runQBaseImportNote(ctx, controlFactory, args[1:], out)
	case "note-source":
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		return runQBaseNoteSource(ctx, controlFactory, args[1:], out)
	default:
		return errors.New(qbaseUsage)
	}
}

func parseStrictNonNegInt(raw string) (int, error) {
	n, err := strconv.Atoi(raw)
	if err != nil || strconv.Itoa(n) != raw || n < 0 {
		return 0, domain.Invalid
	}
	return n, nil
}

func runQBaseInspect(args []string, out io.Writer) error {
	var vaultDir, projectDir, sourceFile, sourceDir string
	var hasVault, hasProject, hasSource, hasSourceDir bool

	for i := 0; i < len(args); i++ {
		if i+1 >= len(args) {
			return errors.New(qbaseInspectUsage)
		}
		flag, val := args[i], args[i+1]
		i++
		switch flag {
		case "--vault":
			if hasVault {
				return errors.New(qbaseInspectUsage)
			}
			hasVault, vaultDir = true, val
		case "--project-dir":
			if hasProject {
				return errors.New(qbaseInspectUsage)
			}
			hasProject, projectDir = true, val
		case "--source":
			if hasSource {
				return errors.New(qbaseInspectUsage)
			}
			hasSource, sourceFile = true, val
		case "--source-dir":
			if hasSourceDir {
				return errors.New(qbaseInspectUsage)
			}
			hasSourceDir, sourceDir = true, val
		default:
			return errors.New(qbaseInspectUsage)
		}
	}

	if !hasVault || !hasProject {
		return errors.New(qbaseInspectUsage)
	}
	if vaultDir == "" || strings.IndexByte(vaultDir, 0) >= 0 {
		return domain.Invalid
	}
	if hasSource && sourceFile == "" {
		return domain.Invalid
	}
	if hasSourceDir && sourceDir == "" {
		return domain.Invalid
	}

	absVault, err := filepath.Abs(vaultDir)
	if err != nil {
		return err
	}
	vault, err := qbase.Open(absVault)
	if err != nil {
		return err
	}
	defer vault.Close()

	report, err := vault.Inspect(projectDir, sourceDir, sourceFile)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}

func runQBaseExportWorkNote(ctx context.Context, controlFactory func() (client.Client, error), args []string, out io.Writer) error {
	if len(args) < 3 {
		return errors.New(qbaseExportWorkNoteUsage)
	}
	projectID, deliveryID, digest := args[0], args[1], args[2]

	var vaultDir, projectDir, filename string
	var hasVault, hasProject, hasName bool
	for i := 3; i < len(args); i++ {
		if i+1 >= len(args) {
			return errors.New(qbaseExportWorkNoteUsage)
		}
		flag, val := args[i], args[i+1]
		i++
		switch flag {
		case "--vault":
			if hasVault {
				return errors.New(qbaseExportWorkNoteUsage)
			}
			hasVault, vaultDir = true, val
		case "--project-dir":
			if hasProject {
				return errors.New(qbaseExportWorkNoteUsage)
			}
			hasProject, projectDir = true, val
		case "--name":
			if hasName {
				return errors.New(qbaseExportWorkNoteUsage)
			}
			hasName, filename = true, val
		default:
			return errors.New(qbaseExportWorkNoteUsage)
		}
	}

	if !hasVault || !hasProject {
		return errors.New(qbaseExportWorkNoteUsage)
	}
	if !domain.ValidProjectID(projectID) || !domain.ValidRequestKey(deliveryID) || !domain.ValidDigest(digest) {
		return domain.Invalid
	}
	if vaultDir == "" || strings.IndexByte(vaultDir, 0) >= 0 {
		return domain.Invalid
	}
	if hasName {
		if _, err := qbase.ValidateMarkdownFilename(filename); err != nil {
			return err
		}
	} else {
		if _, err := qbase.DefaultWorkNoteFilename(deliveryID); err != nil {
			return err
		}
	}

	// Verify local vault and output directory boundaries read-only before any control request.
	absVault, err := filepath.Abs(vaultDir)
	if err != nil {
		return err
	}
	vault, err := qbase.Open(absVault)
	if err != nil {
		return err
	}
	defer vault.Close()

	if err := vault.CheckOutputSubdir(projectDir, qbase.NotesSubdir); err != nil {
		return err
	}

	if controlFactory == nil {
		return domain.Unavailable
	}
	c, err := controlFactory()
	if err != nil {
		return err
	}
	// Enforce owner credentials on the control plane before fetching or writing anything.
	if _, err := c.ProjectRegistrationReceipt(ctx, projectID); err != nil {
		return err
	}
	note, err := c.AcceptedWorkflowWorkNote(ctx, projectID, deliveryID, digest)
	if err != nil {
		return err
	}

	receipt, err := vault.ExportWorkNote(projectDir, filename, note)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(receipt)
}

func runQBaseImportNote(ctx context.Context, controlFactory func() (client.Client, error), args []string, out io.Writer) error {
	if len(args) < 3 {
		return errors.New(qbaseImportNoteUsage)
	}
	projectID, alias, rawExpected := args[0], args[1], args[2]

	var vaultDir, sourcePath, projectDir, rawStart, rawEnd string
	var hasVault, hasPath, hasProjectDir, hasStart, hasEnd bool
	for i := 3; i < len(args); i++ {
		if i+1 >= len(args) {
			return errors.New(qbaseImportNoteUsage)
		}
		flag, val := args[i], args[i+1]
		i++
		switch flag {
		case "--vault":
			if hasVault {
				return errors.New(qbaseImportNoteUsage)
			}
			hasVault, vaultDir = true, val
		case "--path":
			if hasPath {
				return errors.New(qbaseImportNoteUsage)
			}
			hasPath, sourcePath = true, val
		case "--project-dir":
			if hasProjectDir {
				return errors.New(qbaseImportNoteUsage)
			}
			hasProjectDir, projectDir = true, val
		case "--start":
			if hasStart {
				return errors.New(qbaseImportNoteUsage)
			}
			hasStart, rawStart = true, val
		case "--end":
			if hasEnd {
				return errors.New(qbaseImportNoteUsage)
			}
			hasEnd, rawEnd = true, val
		default:
			return errors.New(qbaseImportNoteUsage)
		}
	}

	if !hasVault || !hasPath || hasStart != hasEnd {
		return errors.New(qbaseImportNoteUsage)
	}
	expectedVersion, err := parseStrictNonNegInt(rawExpected)
	if err != nil || expectedVersion >= domain.MaxProjectMarkdownVersion {
		return domain.Invalid
	}
	if !domain.ValidProjectID(projectID) || !domain.ValidProjectMarkdownAlias(alias) {
		return domain.Invalid
	}
	if vaultDir == "" || strings.IndexByte(vaultDir, 0) >= 0 || sourcePath == "" {
		return domain.Invalid
	}
	if hasProjectDir && projectDir == "" {
		return domain.Invalid
	}

	var byteRange *[2]int
	if hasStart {
		start, err := parseStrictNonNegInt(rawStart)
		if err != nil {
			return domain.Invalid
		}
		end, err := parseStrictNonNegInt(rawEnd)
		if err != nil || start >= end || end > qbase.MaxInspectSourceBytes || end-start > domain.MaxProjectMarkdownBytes {
			return domain.Invalid
		}
		r := [2]int{start, end}
		byteRange = &r
	}

	absVault, err := filepath.Abs(vaultDir)
	if err != nil {
		return err
	}
	vault, err := qbase.Open(absVault)
	if err != nil {
		return err
	}
	defer vault.Close()

	req, err := vault.PrepareNoteImport(alias, expectedVersion, sourcePath, projectDir, byteRange)
	if err != nil {
		return err
	}

	if controlFactory == nil {
		return domain.Unavailable
	}
	c, err := controlFactory()
	if err != nil {
		return err
	}
	origin, err := c.ImportWorkflowQBaseNote(ctx, projectID, alias, req)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(origin)
}

func runQBaseNoteSource(ctx context.Context, controlFactory func() (client.Client, error), args []string, out io.Writer) error {
	if len(args) != 3 {
		return errors.New(qbaseNoteSourceUsage)
	}
	projectID, alias := args[0], args[1]
	version, err := parseStrictNonNegInt(args[2])
	if err != nil || version < 1 || version > domain.MaxProjectMarkdownVersion {
		return domain.Invalid
	}
	if !domain.ValidProjectID(projectID) || !domain.ValidProjectMarkdownAlias(alias) {
		return domain.Invalid
	}
	if controlFactory == nil {
		return domain.Unavailable
	}
	c, err := controlFactory()
	if err != nil {
		return err
	}
	origin, err := c.WorkflowNoteQBaseSource(ctx, projectID, alias, version)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(origin)
}

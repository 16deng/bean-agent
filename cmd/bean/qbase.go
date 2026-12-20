package main

import (
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/qbase"
)

const qbaseUsage = "usage: bean qbase inspect --vault DIR --project-dir REL [--source REL] [--source-dir REL]"

func runQBase(args []string, out io.Writer) error {
	if len(args) < 1 || args[0] != "inspect" {
		return errors.New(qbaseUsage)
	}
	return runQBaseInspect(args[1:], out)
}

func runQBaseInspect(args []string, out io.Writer) error {
	var vaultDir, projectDir, sourceFile, sourceDir string
	var hasVault, hasProject, hasSource, hasSourceDir bool

	for i := 0; i < len(args); i++ {
		if i+1 >= len(args) {
			return errors.New(qbaseUsage)
		}
		flag, val := args[i], args[i+1]
		i++
		switch flag {
		case "--vault":
			if hasVault {
				return errors.New(qbaseUsage)
			}
			hasVault, vaultDir = true, val
		case "--project-dir":
			if hasProject {
				return errors.New(qbaseUsage)
			}
			hasProject, projectDir = true, val
		case "--source":
			if hasSource {
				return errors.New(qbaseUsage)
			}
			hasSource, sourceFile = true, val
		case "--source-dir":
			if hasSourceDir {
				return errors.New(qbaseUsage)
			}
			hasSourceDir, sourceDir = true, val
		default:
			return errors.New(qbaseUsage)
		}
	}

	if !hasVault || !hasProject {
		return errors.New(qbaseUsage)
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

//go:build linux || darwin

package project

import (
	"bytes"
	"context"
	"os"
	"path/filepath"

	"github.com/16deng/bean-agent/internal/domain"
)

// WorkflowPatchPaths returns the paths Git would touch in either direction with
// the normal a/ and b/ prefixes. The reverse scan also exposes rename sources.
func WorkflowPatchPaths(ctx context.Context, patch string) ([]string, error) {
	return workflowPatchPaths(ctx, "", patch)
}

func workflowPatchPaths(ctx context.Context, parent, patch string) ([]string, error) {
	if patch == "" {
		return nil, nil
	}
	dir, err := os.MkdirTemp(parent, "bean-patch-paths-")
	if err != nil {
		return nil, domain.Unavailable
	}
	defer os.Remove(dir)
	scratch, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, domain.Unavailable
	}

	input := []byte(patch)
	var paths []string
	for _, args := range [][]string{
		{"apply", "--numstat", "-z", "-p1", "-"},
		{"apply", "--numstat", "-z", "-p1", "--reverse", "-"},
	} {
		// Run in a scratch directory outside Git discovery. Numstat inspects
		// the patch without writing files, an index, or Git objects.
		output, err := gitWTRunContext(ctx, scratch, filepath.Dir(scratch), input, args...)
		if err != nil {
			if ctx.Err() != nil {
				return nil, domain.Unavailable
			}
			return nil, domain.BadArtifact
		}
		if len(output) == 0 {
			return nil, domain.BadArtifact
		}
		for len(output) > 0 {
			row, rest, terminated := bytes.Cut(output, []byte{0})
			fields := bytes.SplitN(row, []byte{'\t'}, 3)
			if !terminated || len(fields) != 3 || len(fields[2]) == 0 {
				return nil, domain.BadArtifact
			}
			paths = append(paths, string(fields[2]))
			output = rest
		}
	}
	return paths, nil
}

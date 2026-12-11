//go:build linux || darwin

package project

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

// CombineWorkflowPatches applies the supplied order to the exact source commit.
// It copies the commit and its tree into a private temporary repository, where
// the index and all object writes are isolated from the source.
func CombineWorkflowPatches(ctx context.Context, root, base string, patches []WorkflowPatchInput) (result WorkflowCombinedPatch, err error) {
	if !filepath.IsAbs(root) || !domain.ValidGitCommit(base) {
		return WorkflowCombinedPatch{}, domain.Invalid
	}
	format := "sha1"
	if len(base) == 64 {
		format = "sha256"
	}
	root, parent, err := workflowAssemblyPaths(ctx, root, format)
	if err != nil {
		return WorkflowCombinedPatch{}, err
	}
	scratch, err := os.MkdirTemp(parent, "bean-combined-patch-")
	if err != nil {
		return WorkflowCombinedPatch{}, domain.Unavailable
	}
	defer func() {
		if cleanupErr := os.RemoveAll(scratch); cleanupErr != nil && err == nil {
			result, err = WorkflowCombinedPatch{}, domain.Unavailable
		}
	}()
	if gitWTPrivateParent(scratch) != nil {
		return WorkflowCombinedPatch{}, domain.Unavailable
	}
	git := func(input []byte, args ...string) ([]byte, error) {
		return gitWTRunContext(ctx, scratch, parent, input, args...)
	}
	if _, err := git(nil, "init", "--bare", "--template=", "--object-format="+format, "."); err != nil {
		return WorkflowCombinedPatch{}, domain.Unavailable
	}
	if err := importWorkflowPatchBase(ctx, root, scratch, parent, base); err != nil {
		return WorkflowCombinedPatch{}, err
	}
	if _, err := git(nil, "read-tree", base); err != nil {
		return WorkflowCombinedPatch{}, workflowAssemblyArtifact(ctx)
	}
	for _, patch := range patches {
		if domain.Hash([]byte(patch.Text)) != patch.SHA256 {
			return WorkflowCombinedPatch{}, domain.BadArtifact
		}
		paths, err := WorkflowPatchPaths(ctx, patch.Text)
		if err != nil {
			return WorkflowCombinedPatch{}, err
		}
		if err := domain.CheckWorkflowWritePaths(patch.WritePaths, paths); err != nil {
			return WorkflowCombinedPatch{}, err
		}
		if patch.Text != "" {
			if _, err := git([]byte(patch.Text), "apply", "--cached", "--whitespace=nowarn", "-p1", "-"); err != nil {
				return WorkflowCombinedPatch{}, workflowAssemblyArtifact(ctx)
			}
		}
	}
	combined, err := git(nil, "diff", "--cached", "--binary", "--full-index", "--no-renames", "--no-ext-diff", "--no-textconv",
		"--no-color", "--src-prefix=a/", "--dst-prefix=b/", "--diff-algorithm=myers", "--no-indent-heuristic", base, "--")
	if err != nil {
		return WorkflowCombinedPatch{}, workflowAssemblyArtifact(ctx)
	}
	return WorkflowCombinedPatch{Text: string(combined), SHA256: domain.Hash(combined)}, nil
}

func workflowAssemblyPaths(ctx context.Context, root, format string) (source, parent string, err error) {
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", "", domain.Invalid
	}
	top, err := gitWTRunContext(ctx, root, "", nil, "rev-parse", "--show-toplevel")
	if ctx.Err() != nil {
		return "", "", domain.Unavailable
	}
	if err != nil || string(top) != root+"\n" {
		return "", "", domain.Invalid
	}
	objectFormat, err := gitWTRunContext(ctx, root, "", nil, "rev-parse", "--show-object-format")
	if err != nil || string(objectFormat) != format+"\n" {
		return "", "", workflowAssemblyArtifact(ctx)
	}
	parent, err = filepath.EvalSymlinks(os.TempDir())
	if err != nil || !filepath.IsAbs(parent) {
		return "", "", domain.Unavailable
	}
	if !gitWTOutside(root, parent) {
		return "", "", domain.Denied
	}
	for _, args := range [][]string{{"--absolute-git-dir"}, {"--git-common-dir"}, {"--git-path", "objects"}} {
		path, err := gitWTRunContext(ctx, root, "", nil, append([]string{"rev-parse", "--path-format=absolute"}, args...)...)
		if err != nil {
			return "", "", domain.Unavailable
		}
		dir, err := filepath.EvalSymlinks(strings.TrimSuffix(string(path), "\n"))
		if err != nil || !filepath.IsAbs(dir) {
			return "", "", domain.Unavailable
		}
		if !gitWTOutside(dir, parent) {
			return "", "", domain.Denied
		}
	}
	return root, parent, nil
}

func importWorkflowPatchBase(ctx context.Context, source, scratch, ceiling, base string) error {
	actual, err := gitWTRunContext(ctx, source, "", nil, "rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if err != nil || string(actual) != base+"\n" {
		return workflowAssemblyArtifact(ctx)
	}
	objects, err := gitWTRunContext(ctx, source, "", nil, "rev-list", "--objects", "--no-object-names", "--max-count=1", base, "--")
	if err != nil {
		return workflowAssemblyArtifact(ctx)
	}
	pack, err := os.CreateTemp(scratch, ".base-pack-")
	if err != nil {
		return domain.Unavailable
	}
	defer os.Remove(pack.Name())
	defer pack.Close()
	// Even an alternate can have its source timestamps refreshed by git
	// apply. Copy only the objects in the approved commit and tree instead.
	export, err := gitWTCommandContext(ctx, source, "", "pack-objects", "--stdout", "--no-reuse-delta")
	if err != nil {
		return domain.Unavailable
	}
	export.Stdin, export.Stdout = bytes.NewReader(objects), pack
	if err := export.Run(); err != nil {
		return workflowAssemblyArtifact(ctx)
	}
	if _, err := pack.Seek(0, io.SeekStart); err != nil {
		return domain.Unavailable
	}
	index, err := gitWTCommandContext(ctx, scratch, ceiling, "index-pack", "--stdin")
	if err != nil {
		return domain.Unavailable
	}
	index.Stdin = pack
	if err := index.Run(); err != nil {
		return workflowAssemblyArtifact(ctx)
	}
	return nil
}

func workflowAssemblyArtifact(ctx context.Context) error {
	if ctx.Err() != nil {
		return domain.Unavailable
	}
	return domain.BadArtifact
}

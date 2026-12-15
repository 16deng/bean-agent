//go:build linux || darwin

package project

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

// CombineWorkflowPatches applies the supplied order to the exact source commit.
// It copies the commit and its tree into a private temporary repository, where
// the index and all object writes are isolated from the source.
func CombineWorkflowPatches(ctx context.Context, root, base string, patches []WorkflowPatchInput) (WorkflowCombinedPatch, error) {
	return assembleWorkflowPatches(ctx, root, base, patches, nil)
}

// WithWorkflowCombinedCheckout makes the combined content available only for
// the duration of use. It contains an empty .git file as the mount target for
// the check sandbox. The source repository's administration stays outside it.
func WithWorkflowCombinedCheckout(ctx context.Context, root, base string, patches []WorkflowPatchInput, use func(string) error) (WorkflowCombinedPatch, error) {
	if use == nil {
		return WorkflowCombinedPatch{}, domain.Invalid
	}
	return assembleWorkflowPatches(ctx, root, base, patches, use)
}

func assembleWorkflowPatches(ctx context.Context, root, base string, patches []WorkflowPatchInput, use func(string) error) (result WorkflowCombinedPatch, err error) {
	err = WithWorkflowBase(ctx, root, base, func(scratch string) error {
		var err error
		result, err = combineInRepository(ctx, scratch, base, patches, use)
		return err
	})
	if err != nil {
		return WorkflowCombinedPatch{}, err
	}
	return result, nil
}

// WithWorkflowBase imports only the frozen commit and its tree. Callers can
// write objects and register detached worktrees without touching the source.
// The private bare repository and its contents expire when use returns.
func WithWorkflowBase(ctx context.Context, root, base string, use func(repo string) error) (err error) {
	if use == nil {
		return domain.Invalid
	}
	if !filepath.IsAbs(root) || !domain.ValidGitCommit(base) {
		return domain.Invalid
	}
	format := "sha1"
	if len(base) == 64 {
		format = "sha256"
	}
	root, parent, err := workflowAssemblyPaths(ctx, root, format)
	if err != nil {
		return err
	}
	scratch, err := os.MkdirTemp(parent, "bean-combined-patch-")
	if err != nil {
		return domain.Unavailable
	}
	defer func() {
		if cleanupErr := os.RemoveAll(scratch); cleanupErr != nil && err == nil {
			err = domain.Unavailable
		}
	}()
	if gitWTPrivateParent(scratch) != nil {
		return domain.Unavailable
	}
	if _, err := gitWTRunContext(ctx, scratch, parent, nil, "init", "--bare", "--template=", "--object-format="+format, "."); err != nil {
		return domain.Unavailable
	}
	if err := importWorkflowPatchBase(ctx, root, scratch, parent, base); err != nil {
		return err
	}
	return use(scratch)
}

func combineInRepository(ctx context.Context, scratch, base string, patches []WorkflowPatchInput, use func(string) error) (WorkflowCombinedPatch, error) {
	parent := filepath.Dir(scratch)
	git := func(input []byte, args ...string) ([]byte, error) {
		return gitWTRunContext(ctx, scratch, parent, input, args...)
	}
	if _, err := git(nil, "read-tree", base); err != nil {
		return WorkflowCombinedPatch{}, workflowAssemblyArtifact(ctx)
	}
	for _, patch := range patches {
		if domain.Hash([]byte(patch.Text)) != patch.SHA256 {
			return WorkflowCombinedPatch{}, domain.BadArtifact
		}
		paths, err := workflowPatchPaths(ctx, scratch, patch.Text)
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
	if use != nil {
		checkout, err := materializeWorkflowCheckout(ctx, scratch, parent)
		if err != nil {
			return WorkflowCombinedPatch{}, err
		}
		if err := use(checkout); err != nil {
			return WorkflowCombinedPatch{}, err
		}
	}
	return WorkflowCombinedPatch{Text: string(combined), SHA256: domain.Hash(combined)}, nil
}

func materializeWorkflowCheckout(ctx context.Context, scratch, parent string) (string, error) {
	checkout := filepath.Join(scratch, "checkout")
	if err := os.Mkdir(checkout, 0700); err != nil {
		return "", domain.Unavailable
	}
	// The private repository's info attributes take precedence over the
	// approved tree's attributes. Preserve the index's blob bytes even when a
	// project normally uses line endings, encodings, identifiers, or filters.
	info := filepath.Join(scratch, "info")
	if err := os.MkdirAll(info, 0700); err != nil {
		return "", domain.Unavailable
	}
	if err := os.WriteFile(filepath.Join(info, "attributes"), []byte("* -text -crlf -ident !eol !working-tree-encoding !filter\n"), 0600); err != nil {
		return "", domain.Unavailable
	}
	if _, err := gitWTRunContext(ctx, scratch, parent, nil, "-c", "core.protectHFS=true", "-c", "core.protectNTFS=true",
		"--work-tree="+checkout, "checkout-index", "--all", "--prefix="+checkout+string(filepath.Separator)); err != nil {
		return "", workflowAssemblyArtifact(ctx)
	}
	marker, err := os.OpenFile(filepath.Join(checkout, ".git"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", domain.Unavailable
	}
	if err := marker.Close(); err != nil {
		return "", domain.Unavailable
	}
	if ctx.Err() != nil {
		return "", domain.Unavailable
	}
	return checkout, nil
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
	if err := checkWorkflowAssemblyAlternates(ctx, root, parent); err != nil {
		return "", "", err
	}
	return root, parent, nil
}

func checkWorkflowAssemblyAlternates(ctx context.Context, source, parent string) error {
	// Git resolves relative entries and follows nested alternates. Reject an
	// incomplete inventory as well as a temporary path inside an alternate.
	cmd, err := gitWTCommandContext(ctx, source, "", "count-objects", "-v")
	if err != nil {
		return domain.Unavailable
	}
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	output, err := cmd.Output()
	if err != nil {
		return domain.Unavailable
	}
	for _, line := range strings.Split(diagnostics.String(), "\n") {
		// A linked worktree's refs can be reported as unrelated garbage.
		if line != "" && !strings.HasPrefix(line, "warning: garbage found: ") {
			return domain.Unavailable
		}
	}
	for _, line := range strings.Split(string(output), "\n") {
		path, alternate := strings.CutPrefix(line, "alternate:")
		if !alternate {
			continue
		}
		path, ok := strings.CutPrefix(path, " ")
		if !ok {
			return domain.Unavailable
		}
		if strings.HasPrefix(path, `"`) {
			path, err = strconv.Unquote(path)
			if err != nil {
				return domain.Unavailable
			}
		}
		if !filepath.IsAbs(path) {
			return domain.Unavailable
		}
		dir, err := filepath.EvalSymlinks(path)
		if err != nil {
			return domain.Unavailable
		}
		if !gitWTOutside(dir, parent) {
			return domain.Denied
		}
	}
	return nil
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

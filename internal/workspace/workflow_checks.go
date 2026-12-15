package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

// RunWorkflowChecks runs the frozen argv in order against a prepared private
// checkout. Config supplies the host's trusted sandbox and toolchain paths.
func RunWorkflowChecks(ctx context.Context, c Config, checkout string, checks domain.WorkflowChecks) ([]domain.WorkflowCheckResult, error) {
	if err := checks.Validate(); err != nil || !filepath.IsAbs(checkout) {
		return nil, domain.Invalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := filepath.EvalSymlinks(checkout)
	if err != nil || dir == string(filepath.Separator) {
		return nil, domain.Invalid
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil, domain.Invalid
	}
	results := make([]domain.WorkflowCheckResult, 0, len(checks))
	if len(checks) == 0 {
		return results, nil
	}
	tree := &workspaceTree{dir: dir}
	if err := probeCheckSandbox(ctx, c, tree); err != nil {
		return nil, err
	}
	for _, argv := range checks {
		result, err := runCheck(ctx, c, tree, argv)
		if err != nil {
			return nil, err
		}
		// PostgreSQL text cannot store NUL bytes or invalid UTF-8 from a check.
		output := strings.ReplaceAll(strings.ToValidUTF8(result.Output, "\uFFFD"), "\x00", `\x00`)
		results = append(results, domain.WorkflowCheckResult{Argv: slices.Clone(argv), Exit: result.Exit, Output: output})
	}
	return results, nil
}

//go:build linux

package mux

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// WorktreeHead returns the full commit OID currently checked out at wtPath.
func WorktreeHead(wtPath string) (string, error) {
	out, err := exec.Command("git", "-C", wtPath, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("read worktree HEAD: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// WorktreeDiffFrom captures both committed changes since baseCommit and any
// uncommitted/untracked working tree changes inside wtPath.
func WorktreeDiffFrom(wtPath, baseCommit string) (stat string, patch string, err error) {
	if strings.TrimSpace(wtPath) == "" {
		return "", "", errors.New("worktree path is empty")
	}
	ref := strings.TrimSpace(baseCommit)
	if ref == "" {
		ref = "HEAD"
	}
	if err := exec.Command("git", "-C", wtPath, "add", "-N", ".").Run(); err != nil {
		return "", "", fmt.Errorf("mark untracked delivery files: %w", err)
	}
	patchOut, err := exec.Command("git", "-C", wtPath, "diff", "--binary", "--no-ext-diff", "--no-textconv", ref).Output()
	if err != nil {
		return "", "", fmt.Errorf("git diff %s: %w", ref, err)
	}
	if len(patchOut) == 0 {
		return "", "", nil
	}
	statCmd := exec.Command("git", "-C", wtPath, "apply", "--stat", "-")
	statCmd.Stdin = strings.NewReader(string(patchOut))
	statOut, err := statCmd.Output()
	if err != nil {
		return "", "", fmt.Errorf("read statistics from delivery patch: %w", err)
	}
	return strings.TrimRight(string(statOut), "\n"), string(patchOut), nil
}

// DeliverPatchSafely applies an accepted task patch directly into repoDir's
// working tree when safe, or automatically saves it to a new Git branch
// (`bean/<planID>/<taskID>`) if any touched path has local modifications or
// applying to the working tree would conflict — never overwriting user edits.
// When falling back to a branch from HEAD, upstreamPatches are applied first so
// downstream dependent tasks produce a complete, self-contained branch.
func DeliverPatchSafely(repoDir, planID, taskID string, upstreamPatches []string, patch string) (DeliveryReceipt, error) {
	receipt := DeliveryReceipt{
		PlanID: planID,
		TaskID: taskID,
		At:     time.Now().UTC(),
	}
	if strings.TrimSpace(patch) == "" {
		receipt.Mode = DeliveryNoChanges
		return receipt, nil
	}
	if !taskIDPattern.MatchString(taskID) {
		return DeliveryReceipt{}, fmt.Errorf("invalid task id %q", taskID)
	}
	topOut, err := exec.Command("git", "-C", repoDir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return DeliveryReceipt{}, fmt.Errorf("delivery requires a Git repository: %w", err)
	}
	repoRoot := strings.TrimSuffix(string(topOut), "\n")

	touched, err := patchTouchedPaths(repoRoot, patch)
	if err != nil {
		return DeliveryReceipt{}, err
	}

	canApplyDirectly := !hasDirtyPaths(repoRoot, touched) && checkPatchApplies(repoRoot, patch)
	if canApplyDirectly {
		cmd := exec.Command("git", "-C", repoRoot, "apply", "--whitespace=nowarn", "-")
		cmd.Stdin = strings.NewReader(patch)
		if _, err := cmd.CombinedOutput(); err == nil {
			receipt.Mode = DeliveryWorkingTree
			return receipt, nil
		}
	}

	branchName, err := commitPatchToBranch(repoRoot, planID, taskID, upstreamPatches, patch)
	if err != nil {
		return DeliveryReceipt{}, err
	}
	receipt.Mode = DeliveryBranch
	receipt.Branch = branchName
	return receipt, nil
}

func patchTouchedPaths(repoRoot, patch string) ([]string, error) {
	// --numstat -z emits NUL-terminated, unquoted destination paths.
	cmd := exec.Command("git", "-C", repoRoot, "apply", "--numstat", "-z", "-")
	cmd.Stdin = strings.NewReader(patch)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("inspect patch paths: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	var paths []string
	seen := make(map[string]struct{})
	addPath := func(p string) {
		if p == "" {
			return
		}
		if _, dup := seen[p]; !dup {
			seen[p] = struct{}{}
			paths = append(paths, p)
		}
	}
	parts := strings.Split(string(out), "\x00")
	for i := 0; i < len(parts); i++ {
		entry := parts[i]
		if entry == "" {
			continue
		}
		fields := strings.SplitN(entry, "\t", 3)
		if len(fields) != 3 {
			continue
		}
		if fields[2] != "" {
			addPath(fields[2])
			continue
		}
		if i+1 < len(parts) {
			i++
			addPath(parts[i])
		}
		if i+1 < len(parts) {
			i++
			addPath(parts[i])
		}
	}
	// git apply --numstat -z omits the source path on rename/copy patches;
	// extract rename/copy headers directly from the patch as well.
	for _, line := range strings.Split(patch, "\n") {
		line = strings.TrimSuffix(line, "\r")
		for _, prefix := range []string{"rename from ", "rename to ", "copy from ", "copy to "} {
			if strings.HasPrefix(line, prefix) {
				addPath(unquoteGitPath(strings.TrimPrefix(line, prefix)))
			}
		}
	}
	return paths, nil
}

func unquoteGitPath(s string) string {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return s
	}
	inner := s[1 : len(s)-1]
	var out []byte
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\\' || i+1 >= len(inner) {
			out = append(out, inner[i])
			continue
		}
		i++
		switch inner[i] {
		case 'a':
			out = append(out, '\a')
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'v':
			out = append(out, '\v')
		case '\\', '"':
			out = append(out, inner[i])
		default:
			if inner[i] >= '0' && inner[i] <= '7' && i+2 < len(inner) &&
				inner[i+1] >= '0' && inner[i+1] <= '7' &&
				inner[i+2] >= '0' && inner[i+2] <= '7' {
				val := (inner[i]-'0')*64 + (inner[i+1]-'0')*8 + (inner[i+2] - '0')
				out = append(out, val)
				i += 2
			} else {
				out = append(out, inner[i])
			}
		}
	}
	return string(out)
}

func hasDirtyPaths(repoRoot string, paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	args := append([]string{"--literal-pathspecs", "-C", repoRoot, "status", "--porcelain", "-z", "--untracked-files=all", "--"}, paths...)
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		return true
	}
	return len(out) > 0
}

func checkPatchApplies(repoRoot, patch string) bool {
	cmd := exec.Command("git", "-C", repoRoot, "apply", "--check", "--whitespace=nowarn", "-")
	cmd.Stdin = strings.NewReader(patch)
	return cmd.Run() == nil
}

func commitPatchToBranch(repoRoot, planID, taskID string, upstreamPatches []string, patch string) (string, error) {
	baseBranch := fmt.Sprintf("bean/%s/%s", sanitizeBranchPart(planID), sanitizeBranchPart(taskID))
	branch := baseBranch
	for n := 2; n <= 100; n++ {
		if exec.Command("git", "-C", repoRoot, "show-ref", "--verify", "--quiet", "refs/heads/"+branch).Run() != nil {
			break
		}
		branch = fmt.Sprintf("%s-%d", baseBranch, n)
	}

	tmpDir, err := os.MkdirTemp("", "bean-mux-deliver-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)
	wtPath := filepath.Join(tmpDir, "wt")
	if out, err := exec.Command("git", "-C", repoRoot, "worktree", "add", "-b", branch, wtPath, "HEAD").CombinedOutput(); err != nil {
		return "", fmt.Errorf("create delivery branch %s: %w (%s)", branch, err, strings.TrimSpace(string(out)))
	}
	committed := false
	defer func() {
		_ = exec.Command("git", "-C", repoRoot, "worktree", "remove", "--force", wtPath).Run()
		if !committed {
			_ = exec.Command("git", "-C", repoRoot, "branch", "-D", branch).Run()
		}
	}()

	for _, up := range upstreamPatches {
		if strings.TrimSpace(up) == "" {
			continue
		}
		upCmd := exec.Command("git", "-C", wtPath, "apply", "--whitespace=nowarn", "-")
		upCmd.Stdin = strings.NewReader(up)
		if out, err := upCmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("apply upstream patch on delivery branch %s: %w (%s)", branch, err, strings.TrimSpace(string(out)))
		}
	}

	applyCmd := exec.Command("git", "-C", wtPath, "apply", "--whitespace=nowarn", "-")
	applyCmd.Stdin = strings.NewReader(patch)
	if out, err := applyCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("apply patch on delivery branch %s: %w (%s)", branch, err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("git", "-C", wtPath, "add", "-A").CombinedOutput(); err != nil {
		return "", fmt.Errorf("stage delivery branch %s: %w (%s)", branch, err, strings.TrimSpace(string(out)))
	}
	commitCmd := exec.Command("git", "-C", wtPath,
		"-c", "user.name=BeanAgent", "-c", "user.email=bean@local.invalid",
		"commit", "--no-gpg-sign", "--no-verify", "-qm", fmt.Sprintf("BeanAgent delivery: %s (%s)", taskID, planID))
	if out, err := commitCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("commit delivery branch %s: %w (%s)", branch, err, strings.TrimSpace(string(out)))
	}
	committed = true
	return branch, nil
}

func sanitizeBranchPart(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "task"
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

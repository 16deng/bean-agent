package workspace

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

func TestVerifyWorkflowCombinationRecordsExactCheckEvidence(t *testing.T) {
	sandbox := os.Getenv("BEAN_TEST_WORKSPACE_BWRAP")
	if sandbox == "" || runtime.GOOS != "linux" {
		t.Skip("requires the configured Linux Bubblewrap fixture")
	}
	ctx := t.Context()
	root := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		out, err := git(ctx, root, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "--template=", "-q")
	readme := filepath.Join(root, "README.md")
	if err := os.WriteFile(readme, []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "--", "README.md")
	runGit("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "base")
	base := runGit("rev-parse", "HEAD")
	if err := os.WriteFile(readme, []byte("user edits\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", t.TempDir())
	snapshot := domain.WorkflowCombination{
		ProjectID: "fixture-project", PlanRevision: 1, PlanDigest: strings.Repeat("a", 64), BaseCommit: base,
		ChecksResolved: domain.WorkflowChecks{{"/bin/sh", "-c", `test -c .git && grep -qx final README.md && printf combined`}},
	}
	approved := "approved"
	for _, task := range []struct {
		key, before, after string
		argv               []string
	}{
		{"first", "base", "intermediate", []string{"/bin/sh", "-c", `grep -qx intermediate README.md || { printf failed >&2; exit 7; }`}},
		{"second", "intermediate", "final", []string{"/bin/sh", "-c", "printf final-check"}},
	} {
		patch := "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-" + task.before + "\n+" + task.after + "\n"
		input := domain.WorkflowDeliveryEvidence{PatchText: patch, Summary: task.key,
			Checks: []domain.WorkflowCheckResult{{Argv: task.argv, Output: "initial report"}}}
		patchSHA, deliveryDigest, err := input.Digests()
		if err != nil {
			t.Fatal(err)
		}
		snapshot.Inputs = append(snapshot.Inputs, domain.WorkflowCombinationInput{
			Delivery: domain.WorkflowDelivery{
				ProjectID: snapshot.ProjectID, PlanRevision: snapshot.PlanRevision, PlanDigest: snapshot.PlanDigest, BaseCommit: base,
				IssueKey: task.key, IssueID: "issue-" + task.key, RunID: "run-" + task.key, Attempt: 1, DeliveryID: "delivery-" + task.key,
				PatchSHA: patchSHA, DeliveryDigest: deliveryDigest, WorkflowDeliveryEvidence: input,
				Current: true, IssueStatus: "awaiting_accept", ReviewVerdict: &approved,
			},
			ReviewRunID: "review-" + task.key, WritePaths: []string{"README.md"},
			ChecksResolved: domain.WorkflowChecks{task.argv},
		})
	}

	c := Config{Sandbox: sandbox}
	result, err := VerifyWorkflowCombination(ctx, c, root, snapshot)
	if err != nil || result.PlanDigest != snapshot.PlanDigest || result.CombinedPatchSHA256 != domain.Hash([]byte(result.PatchText)) ||
		!strings.Contains(result.PatchText, "+final\n") || strings.Contains(result.PatchText, "+intermediate\n") {
		t.Fatalf("combined result: %+v (%v)", result, err)
	}
	if want := []domain.WorkflowCheckResult{
		{Argv: snapshot.ChecksResolved[0], Exit: 0, Output: "combined"},
		{Argv: snapshot.Inputs[0].ChecksResolved[0], Exit: 7, Output: "failed"},
		{Argv: snapshot.Inputs[1].ChecksResolved[0], Exit: 0, Output: "final-check"},
	}; !reflect.DeepEqual(result.Checks, want) {
		t.Fatalf("actual ordered check results: %+v, want %+v", result.Checks, want)
	}
	if len(result.Sources) != 2 || result.Sources[0].DeliveryDigest != snapshot.Inputs[0].Delivery.DeliveryDigest ||
		result.Sources[1].ReviewRunID != snapshot.Inputs[1].ReviewRunID {
		t.Fatalf("reviewed inputs lost provenance: %+v", result.Sources)
	}
	digest, err := result.Digest()
	if err != nil || !domain.ValidDigest(digest) {
		t.Fatalf("invalid result digest: %q (%v)", digest, err)
	}
	slices.Reverse(result.Sources)
	if changed, err := result.Digest(); err != nil || changed == digest || !domain.ValidDigest(changed) {
		t.Fatalf("changing source order did not change evidence digest: %q (%v)", changed, err)
	}
	slices.Reverse(result.Sources)
	result.Checks[1].Exit = 0
	if changed, err := result.Digest(); err != nil || changed == digest || !domain.ValidDigest(changed) {
		t.Fatalf("changing check exit did not change evidence digest: %q (%v)", changed, err)
	}
	result.PatchText += "\n"
	if digest, err := result.Digest(); err != domain.BadArtifact || digest != "" {
		t.Fatalf("stale patch digest was accepted: %q (%v)", digest, err)
	}
	snapshot.Inputs[1].Delivery.Current = false
	if result, err := VerifyWorkflowCombination(ctx, c, root, snapshot); err != domain.BadArtifact || !reflect.DeepEqual(result, domain.WorkflowCombinationEvidence{}) {
		t.Fatalf("obsolete input returned %+v (%v)", result, err)
	}
	if data, err := os.ReadFile(readme); err != nil || string(data) != "user edits\n" {
		t.Fatalf("source changed: %q (%v)", data, err)
	}
}

func TestVerifyWorkflowCombinationRejectsNonUTF8DiffContext(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires local Git assembly")
	}
	ctx := t.Context()
	root := t.TempDir()
	t.Setenv("TMPDIR", t.TempDir())
	runGit := func(args ...string) []byte {
		t.Helper()
		out, err := git(ctx, root, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	runGit("init", "--template=", "-q")
	const opaqueLine = "old context \xff\n"
	if err := os.WriteFile(filepath.Join(root, "fixture.txt"), []byte(opaqueLine+"second\nlast\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "--", "fixture.txt")
	runGit("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "base")
	base := strings.TrimSpace(string(runGit("rev-parse", "HEAD")))
	// The submitted patch has two lines of context. The combined diff includes
	// the unchanged third line from the base, which contains a non-UTF-8 byte.
	const patch = "diff --git a/fixture.txt b/fixture.txt\n--- a/fixture.txt\n+++ b/fixture.txt\n@@ -2,2 +2,3 @@\n second\n last\n+new tail\n"
	input := domain.WorkflowDeliveryEvidence{PatchText: patch, Summary: "Append a line", Checks: []domain.WorkflowCheckResult{}}
	patchSHA, deliveryDigest, err := input.Digests()
	if err != nil {
		t.Fatal(err)
	}
	writePaths := []string{"fixture.txt"}
	combined, err := project.CombineWorkflowPatches(ctx, root, base, []project.WorkflowPatchInput{{Text: patch, SHA256: patchSHA, WritePaths: writePaths}})
	if err != nil || !strings.Contains(combined.Text, " "+opaqueLine) || !strings.Contains(combined.Text, "+new tail\n") {
		t.Fatalf("expected Git to add the old context to the combined diff, got %q (%v)", combined.Text, err)
	}
	snapshot := domain.WorkflowCombination{ProjectID: "fixture-project", PlanRevision: 1, PlanDigest: strings.Repeat("a", 64), BaseCommit: base}
	approved := "approved"
	delivery := domain.WorkflowDelivery{
		ProjectID: snapshot.ProjectID, PlanRevision: snapshot.PlanRevision, PlanDigest: snapshot.PlanDigest, BaseCommit: base,
		IssueKey: "first", IssueID: "issue-first", RunID: "run-first", Attempt: 1, DeliveryID: "delivery-first",
		PatchSHA: patchSHA, DeliveryDigest: deliveryDigest, WorkflowDeliveryEvidence: input,
		Current: true, IssueStatus: "awaiting_accept", ReviewVerdict: &approved,
	}
	if err := delivery.Validate(snapshot.ProjectID, delivery.DeliveryID); err != nil {
		t.Fatal(err)
	}
	snapshot.Inputs = []domain.WorkflowCombinationInput{{Delivery: delivery, ReviewRunID: "review-first", WritePaths: writePaths}}
	if result, err := VerifyWorkflowCombination(ctx, Config{}, root, snapshot); err != domain.BadArtifact || !reflect.DeepEqual(result, domain.WorkflowCombinationEvidence{}) {
		t.Fatalf("verification returned evidence %+v with patch %q and error %v", result.Sources, result.PatchText, err)
	}
}

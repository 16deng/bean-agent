package domain

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func workflowPlanFixture() WorkflowPlanSpec {
	return WorkflowPlanSpec{
		Goal:           "Preserve the reviewed input.\nRun the approved checks.",
		BaseCommit:     strings.Repeat("a", 40),
		Acceptor:       "owner",
		Reviewer:       "quality",
		ChecksResolved: [][]string{{"go", "test", "./..."}},
		Issues: []WorkflowIssueSpec{
			{
				IssueKey: "source", Title: "Prepare sources", Role: "build", WritePaths: []string{"src"},
				ChecksResolved: [][]string{{"check", "\texact argument \n世界", ""}},
				KnowledgeManifest: &KnowledgeManifest{
					BudgetBytes: 1024,
					Entries: []KnowledgeEntry{{
						KnowledgeChoice: KnowledgeChoice{
							ProjectMarkdownReceipt: ProjectMarkdownReceipt{Alias: "context", Version: 1, Digest: Hash([]byte("Title\n\nSummary\n\nFull\n"))},
							Reason:                 "Author's implementation notes",
						},
						TitleHash: Hash([]byte("Title\n")), SummaryHash: Hash([]byte("Summary\n")),
					}},
				},
			},
			{IssueKey: "docs", Title: "Record facts", Role: "writer", WritePaths: []string{"guide"}, DependsOn: []string{"source"}},
		},
	}
}

func TestWorkflowPlanFreezeDeterministicOwnedSnapshot(t *testing.T) {
	draft := workflowPlanFixture()
	frozen, digest, err := draft.Freeze()
	if err != nil || !ValidDigest(digest) {
		t.Fatalf("Freeze digest = %q, error = %v", digest, err)
	}
	const exactArg = "\texact argument \n世界"
	if got := frozen.Issues[0].ChecksResolved[0][1]; got != exactArg {
		t.Fatalf("argv argument = %q, want %q", got, exactArg)
	}
	encoded, err := json.Marshal(frozen)
	if err != nil || digest != Hash(encoded) || !strings.Contains(string(encoded), `"checks_resolved":[]`) {
		t.Fatalf("encoded snapshot = %s, error = %v, digest = %q", encoded, err, digest)
	}
	var decoded WorkflowPlanSpec
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	refrozen, again, err := decoded.Freeze()
	if err != nil || again != digest || !reflect.DeepEqual(refrozen, frozen) {
		t.Fatalf("refreeze digest = %q, want %q, error = %v", again, digest, err)
	}

	draft.ChecksResolved[0][2] = "./other"
	draft.Issues[0].Title = "New title"
	draft.Issues[0].WritePaths[0] = "elsewhere"
	draft.Issues[0].ChecksResolved[0][1] = "changed"
	draft.Issues[0].KnowledgeManifest.BudgetBytes++
	draft.Issues[0].KnowledgeManifest.Entries[0].Reason = "Modified reason"
	draft.Issues[1].DependsOn[0] = "elsewhere"
	if !reflect.DeepEqual(frozen, refrozen) {
		t.Fatal("mutating the draft changed the frozen snapshot")
	}
}

func TestWorkflowPlanFreezeDigestBindsChecksAndKnowledge(t *testing.T) {
	_, original, err := workflowPlanFixture().Freeze()
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string]func(*WorkflowPlanSpec){
		"plan argv bytes":  func(s *WorkflowPlanSpec) { s.ChecksResolved[0][2] += " " },
		"issue argv bytes": func(s *WorkflowPlanSpec) { s.Issues[0].ChecksResolved[0][1] += " " },
		"issue argv order": func(s *WorkflowPlanSpec) {
			argv := s.Issues[0].ChecksResolved[0]
			argv[1], argv[2] = argv[2], argv[1]
		},
		"title fingerprint": func(s *WorkflowPlanSpec) {
			s.Issues[0].KnowledgeManifest.Entries[0].TitleHash = Hash([]byte("Different title"))
		},
		"summary fingerprint": func(s *WorkflowPlanSpec) {
			s.Issues[0].KnowledgeManifest.Entries[0].SummaryHash = Hash([]byte("Different summary"))
		},
		"absent summary": func(s *WorkflowPlanSpec) {
			s.Issues[0].KnowledgeManifest.Entries[0].SummaryHash = ""
		},
		"full fingerprint": func(s *WorkflowPlanSpec) {
			s.Issues[0].KnowledgeManifest.Entries[0].Digest = Hash([]byte("Different full text"))
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			draft := workflowPlanFixture()
			mutate(&draft)
			if _, digest, err := draft.Freeze(); err != nil || digest == original {
				t.Fatalf("Freeze digest = %q, original = %q, error = %v", digest, original, err)
			}
		})
	}
}

func TestWorkflowPlanFreezeNormalizesEmptyLists(t *testing.T) {
	draft := workflowPlanFixture()
	draft.Reviewer = ""
	draft.ChecksResolved = nil
	draft.Issues[0].WritePaths = nil
	frozen, digest, err := draft.Freeze()
	if err != nil || frozen.ChecksResolved == nil || frozen.Issues[0].DependsOn == nil ||
		frozen.Issues[0].WritePaths == nil || frozen.Issues[1].ChecksResolved == nil {
		t.Fatalf("Freeze did not encode empty lists as arrays, error = %v", err)
	}
	draft.ChecksResolved = [][]string{}
	draft.Issues[0].DependsOn = []string{}
	draft.Issues[0].WritePaths = []string{}
	draft.Issues[1].ChecksResolved = [][]string{}
	if _, again, err := draft.Freeze(); err != nil || again != digest {
		t.Fatalf("Freeze digest = %q, want %q, error = %v", again, digest, err)
	}
}

func TestWorkflowPlanFreezeRejectsInvalidDrafts(t *testing.T) {
	tests := map[string]func(*WorkflowPlanSpec){
		"blank goal":           func(s *WorkflowPlanSpec) { s.Goal = " \n " },
		"invalid commit":       func(s *WorkflowPlanSpec) { s.BaseCommit = "main" },
		"invalid acceptor":     func(s *WorkflowPlanSpec) { s.Acceptor = "worker" },
		"invalid reviewer":     func(s *WorkflowPlanSpec) { s.Reviewer = "quality team" },
		"missing issues":       func(s *WorkflowPlanSpec) { s.Issues = nil },
		"empty command":        func(s *WorkflowPlanSpec) { s.ChecksResolved = [][]string{{""}} },
		"null argv":            func(s *WorkflowPlanSpec) { s.ChecksResolved = [][]string{nil} },
		"NUL argument":         func(s *WorkflowPlanSpec) { s.Issues[0].ChecksResolved[0][1] = "a\x00b" },
		"malformed UTF-8 argv": func(s *WorkflowPlanSpec) { s.Issues[0].ChecksResolved[0][1] = "\xff" },
		"duplicate issue key":  func(s *WorkflowPlanSpec) { s.Issues[1].IssueKey = s.Issues[0].IssueKey },
		"duplicate dependency": func(s *WorkflowPlanSpec) { s.Issues[1].DependsOn = []string{"source", "source"} },
		"unknown dependency":   func(s *WorkflowPlanSpec) { s.Issues[1].DependsOn = []string{"missing"} },
		"dependency cycle":     func(s *WorkflowPlanSpec) { s.Issues[0].DependsOn = []string{"docs"} },
		"self dependency":      func(s *WorkflowPlanSpec) { s.Issues[0].DependsOn = []string{"source"} },
		"unknown parent":       func(s *WorkflowPlanSpec) { s.Issues[1].ParentIssueKey = "missing" },
		"self parent":          func(s *WorkflowPlanSpec) { s.Issues[1].ParentIssueKey = "docs" },
		"parent cycle": func(s *WorkflowPlanSpec) {
			s.Issues[0].ParentIssueKey = "docs"
			s.Issues[1].ParentIssueKey = "source"
		},
		"parallel equal paths": func(s *WorkflowPlanSpec) {
			s.Issues[1].DependsOn = nil
			s.Issues[1].WritePaths = []string{"src"}
		},
		"parallel ancestor paths despite display parent": func(s *WorkflowPlanSpec) {
			s.Issues[1].DependsOn = nil
			s.Issues[1].ParentIssueKey = "source"
			s.Issues[1].WritePaths = []string{"src/nested/file"}
		},
		"excessive knowledge budget": func(s *WorkflowPlanSpec) {
			s.Issues[0].KnowledgeManifest.BudgetBytes = MaxKnowledgeBytes + 1
		},
		"duplicate knowledge alias": func(s *WorkflowPlanSpec) {
			m := s.Issues[0].KnowledgeManifest
			entry := m.Entries[0]
			entry.Version++
			m.Entries = append(m.Entries, entry)
		},
		"missing title fingerprint": func(s *WorkflowPlanSpec) { s.Issues[0].KnowledgeManifest.Entries[0].TitleHash = "" },
		"malformed summary fingerprint": func(s *WorkflowPlanSpec) {
			s.Issues[0].KnowledgeManifest.Entries[0].SummaryHash = "summary"
		},
		"malformed full fingerprint": func(s *WorkflowPlanSpec) { s.Issues[0].KnowledgeManifest.Entries[0].Digest = "full" },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			draft := workflowPlanFixture()
			mutate(&draft)
			if _, digest, err := draft.Freeze(); err != Invalid || digest != "" {
				t.Fatalf("Freeze digest = %q, error = %v, want invalid request", digest, err)
			}
		})
	}
	for _, scope := range []string{"", ".", "/absolute", "C:drive", "src\\file", "../outside", "src/../outside", "src/./file", "src//file", "src/", ".gIT/config", "sub/.git/hooks", "a\x00b"} {
		t.Run("unsafe scope "+scope, func(t *testing.T) {
			draft := workflowPlanFixture()
			draft.Issues[0].WritePaths = []string{scope}
			if _, _, err := draft.Freeze(); err != Invalid {
				t.Fatalf("Freeze error for %q = %v, want invalid request", scope, err)
			}
		})
	}
}

func TestWorkflowPlanFreezeOrdersOverlappingScopesTransitively(t *testing.T) {
	draft := workflowPlanFixture()
	draft.Issues[0].ParentIssueKey = "later"
	draft.Issues = append([]WorkflowIssueSpec{
		{IssueKey: "later", Title: "Finalize sources", Role: "build", DependsOn: []string{"docs"}, WritePaths: []string{"src/nested/file"}},
		{IssueKey: "separate", Title: "Maintain scripts", Role: "build", WritePaths: []string{"src-tools/bin"}},
	}, draft.Issues...)
	if _, _, err := draft.Freeze(); err != nil {
		t.Fatalf("Freeze rejected ordered scopes, or treated display hierarchy as a dependency: %v", err)
	}

	draft.Issues[1].WritePaths = []string{"src/nested/other"}
	draft.Issues[1].DependsOn = []string{"docs"}
	draft.Issues[0].WritePaths = []string{"src/nested"}
	if _, _, err := draft.Freeze(); err != Invalid {
		t.Fatalf("Freeze error for overlapping siblings with a common precursor = %v, want invalid request", err)
	}
}

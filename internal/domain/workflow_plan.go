package domain

import (
	"encoding/json"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type WorkflowPlanSpec struct {
	Goal           string              `json:"goal"`
	BaseCommit     string              `json:"base_commit"`
	Acceptor       string              `json:"acceptor"`
	Reviewer       string              `json:"reviewer"`
	ChecksResolved WorkflowChecks      `json:"checks_resolved"`
	Issues         []WorkflowIssueSpec `json:"issues"`
}

type WorkflowIssueSpec struct {
	IssueKey          string             `json:"issue_key"`
	ParentIssueKey    string             `json:"parent_issue_key,omitempty"`
	Title             string             `json:"title"`
	Role              string             `json:"role"`
	DependsOn         []string           `json:"depends_on"`
	WritePaths        []string           `json:"write_paths"`
	ChecksResolved    WorkflowChecks     `json:"checks_resolved"`
	KnowledgeManifest *KnowledgeManifest `json:"knowledge_manifest,omitempty"`
}

type WorkflowPlan struct {
	ProjectID  string           `json:"project_id"`
	Revision   int              `json:"revision"`
	Digest     string           `json:"digest"`
	Spec       WorkflowPlanSpec `json:"spec"`
	Status     string           `json:"status"`
	CreatedBy  string           `json:"created_by"`
	ApprovedBy *string          `json:"approved_by"`
	ApprovedAt *time.Time       `json:"approved_at"`
	CreatedAt  time.Time        `json:"created_at"`
}

type WorkflowChecks [][]string

func (checks WorkflowChecks) Validate() error {
	if !validWorkflowChecks(checks) {
		return Invalid
	}
	return nil
}

func (checks *WorkflowChecks) UnmarshalJSON(data []byte) error {
	var wire [][]*string
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	argvs := make(WorkflowChecks, len(wire))
	for i, arguments := range wire {
		argv := make([]string, len(arguments))
		for j, argument := range arguments {
			if argument == nil {
				return Invalid
			}
			argv[j] = *argument
		}
		argvs[i] = argv
	}
	*checks = argvs
	return nil
}

// Freeze validates a draft and hashes a snapshot that owns all its mutable data.
// Empty lists are encoded as arrays. Authored order and string contents are preserved.
func (s WorkflowPlanSpec) Freeze() (WorkflowPlanSpec, string, error) {
	if !utf8.ValidString(s.Goal) || strings.TrimSpace(s.Goal) == "" ||
		strings.ContainsFunc(s.Goal, func(r rune) bool {
			return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
		}) || !ValidGitCommit(s.BaseCommit) || (s.Acceptor != "owner" && s.Acceptor != "main") ||
		(s.Reviewer != "" && !ValidRequestKey(s.Reviewer)) || len(s.Issues) == 0 || !validWorkflowChecks(s.ChecksResolved) {
		return WorkflowPlanSpec{}, "", Invalid
	}

	frozen := s
	frozen.ChecksResolved = cloneWorkflowChecks(s.ChecksResolved)
	frozen.Issues = slices.Clone(s.Issues)
	keys := make(map[string]int, len(s.Issues))
	for i, issue := range frozen.Issues {
		if !ValidRequestKey(issue.IssueKey) || !ValidRequestKey(issue.Role) ||
			!utf8.ValidString(issue.Title) || strings.TrimSpace(issue.Title) == "" || strings.ContainsFunc(issue.Title, unicode.IsControl) ||
			!validWorkflowChecks(issue.ChecksResolved) || !validWorkflowManifest(issue.KnowledgeManifest) {
			return WorkflowPlanSpec{}, "", Invalid
		}
		if _, exists := keys[issue.IssueKey]; exists {
			return WorkflowPlanSpec{}, "", Invalid
		}
		keys[issue.IssueKey] = i
		for _, scope := range issue.WritePaths {
			if !validWorkflowPath(scope) {
				return WorkflowPlanSpec{}, "", Invalid
			}
		}
		issue.DependsOn = append([]string{}, issue.DependsOn...)
		issue.WritePaths = append([]string{}, issue.WritePaths...)
		issue.ChecksResolved = cloneWorkflowChecks(issue.ChecksResolved)
		if issue.KnowledgeManifest != nil {
			manifest := *issue.KnowledgeManifest
			manifest.Entries = append([]KnowledgeEntry{}, manifest.Entries...)
			issue.KnowledgeManifest = &manifest
		}
		frozen.Issues[i] = issue
	}
	if !validWorkflowGraph(frozen.Issues, keys) {
		return WorkflowPlanSpec{}, "", Invalid
	}
	encoded, err := json.Marshal(frozen)
	if err != nil {
		return WorkflowPlanSpec{}, "", err
	}
	return frozen, Hash(encoded), nil
}

func validWorkflowChecks(checks WorkflowChecks) bool {
	for _, argv := range checks {
		if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
			return false
		}
		for _, arg := range argv {
			if !utf8.ValidString(arg) || strings.ContainsRune(arg, 0) {
				return false
			}
		}
	}
	return true
}

func cloneWorkflowChecks(checks WorkflowChecks) WorkflowChecks {
	cloned := make(WorkflowChecks, len(checks))
	for i, argv := range checks {
		cloned[i] = slices.Clone(argv)
	}
	return cloned
}

func validWorkflowPath(scope string) bool {
	if scope == "." || !fs.ValidPath(scope) || strings.ContainsAny(scope, "\\:") || strings.ContainsFunc(scope, unicode.IsControl) {
		return false
	}
	for part := range strings.SplitSeq(scope, "/") {
		if strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}

func validWorkflowManifest(manifest *KnowledgeManifest) bool {
	if manifest == nil {
		return true
	}
	if manifest.BudgetBytes < 1 || manifest.BudgetBytes > MaxKnowledgeBytes {
		return false
	}
	aliases := make(map[string]bool, len(manifest.Entries))
	for _, entry := range manifest.Entries {
		if aliases[entry.Alias] || !entry.KnowledgeChoice.valid() || !ValidDigest(entry.TitleHash) ||
			(entry.SummaryHash != "" && !ValidDigest(entry.SummaryHash)) {
			return false
		}
		aliases[entry.Alias] = true
	}
	return true
}

func validWorkflowGraph(issues []WorkflowIssueSpec, keys map[string]int) bool {
	dependencies, valid := workflowDependencyEdges(issues, keys)
	if !valid {
		return false
	}
	parents := make([][]int, len(issues))
	for i, issue := range issues {
		if issue.ParentIssueKey != "" {
			parent, exists := keys[issue.ParentIssueKey]
			if !exists {
				return false
			}
			parents[i] = []int{parent}
		}
	}
	ranks, valid := workflowGraphRanks(dependencies)
	if !valid {
		return false
	}
	if _, valid := workflowGraphRanks(parents); !valid {
		return false
	}
	return validWorkflowWriteScopes(issues, dependencies, ranks)
}

func workflowDependencyEdges(issues []WorkflowIssueSpec, keys map[string]int) ([][]int, bool) {
	edges := make([][]int, len(issues))
	for i, issue := range issues {
		seen := make(map[int]bool, len(issue.DependsOn))
		for _, key := range issue.DependsOn {
			dependency, exists := keys[key]
			if !exists || seen[dependency] {
				return nil, false
			}
			seen[dependency] = true
			edges[i] = append(edges[i], dependency)
		}
	}
	return edges, true
}

// ExecutionOrder orders a frozen plan by dependency, using the authored order
// to visit independent issues. Parent relationships only affect presentation.
func (s WorkflowPlanSpec) ExecutionOrder() ([]WorkflowIssueSpec, error) {
	keys := make(map[string]int, len(s.Issues))
	for i, issue := range s.Issues {
		keys[issue.IssueKey] = i
	}
	if len(keys) != len(s.Issues) {
		return nil, Invalid
	}
	edges, valid := workflowDependencyEdges(s.Issues, keys)
	if !valid {
		return nil, Invalid
	}
	ranks, valid := workflowGraphRanks(edges)
	if !valid {
		return nil, Invalid
	}
	ordered := make([]WorkflowIssueSpec, len(ranks))
	for i, rank := range ranks {
		ordered[rank-1] = s.Issues[i]
	}
	return ordered, nil
}

// workflowGraphRanks gives each dependency a lower rank than its dependents.
func workflowGraphRanks(edges [][]int) ([]int, bool) {
	const visiting = -1
	ranks := make([]int, len(edges))
	var rank int
	var visit func(int) bool
	visit = func(i int) bool {
		if ranks[i] != 0 {
			return ranks[i] != visiting
		}
		ranks[i] = visiting
		for _, dependency := range edges[i] {
			if !visit(dependency) {
				return false
			}
		}
		rank++
		ranks[i] = rank
		return true
	}
	for i := range edges {
		if !visit(i) {
			return nil, false
		}
	}
	return ranks, true
}

func validWorkflowWriteScopes(issues []WorkflowIssueSpec, dependencies [][]int, ranks []int) bool {
	writers := make(map[string][]int)
	for i, issue := range issues {
		for _, scope := range issue.WritePaths {
			owners := writers[scope]
			if len(owners) == 0 || owners[len(owners)-1] != i {
				writers[scope] = append(owners, i)
			}
		}
	}

	// Only conflicts need a reachability check. Parent edges affect display alone.
	ancestors := make([]map[int]bool, len(issues))
	ordered := func(a, b int) bool {
		if a == b {
			return true
		}
		if ranks[a] < ranks[b] {
			a, b = b, a
		}
		if ancestors[a] == nil {
			ancestors[a] = workflowAncestors(dependencies, a)
		}
		return ancestors[a][b]
	}
	for scope, owners := range writers {
		for prefix := scope; prefix != "."; prefix = path.Dir(prefix) {
			for _, owner := range owners {
				for _, other := range writers[prefix] {
					if !ordered(owner, other) {
						return false
					}
				}
			}
		}
	}
	return true
}

func workflowAncestors(dependencies [][]int, issue int) map[int]bool {
	ancestors := make(map[int]bool)
	pending := slices.Clone(dependencies[issue])
	for len(pending) > 0 {
		last := len(pending) - 1
		ancestor := pending[last]
		pending = pending[:last]
		if !ancestors[ancestor] {
			ancestors[ancestor] = true
			pending = append(pending, dependencies[ancestor]...)
		}
	}
	return ancestors
}

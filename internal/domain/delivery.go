package domain

import (
	"bytes"
	"fmt"
	"github.com/16deng/bean-agent/internal/coding"
	"unicode/utf8"
)

const (
	VersionPath        = "bean-deliveries/run-{run_id}/reports/monthly.md"
	Pending      Fault = "artifact_pending"
	Changed      Fault = "preimage_changed"
	WrongState   Fault = "invalid_state"
	BadArtifact  Fault = "artifact_mismatch"
	WrongAttempt Fault = "attempt_mismatch"
	LateArchived Fault = "late_result_archived"
	MaxReport          = 8192
)

func VersionFile(id int) string   { return fmt.Sprintf("bean-deliveries/run-%d/%s", id, Report) }
func CandidateFile(id int) string { return fmt.Sprintf("bean-candidates/run-%d/%s", id, Report) }
func CodingFile(id int) string    { return fmt.Sprintf("bean-deliveries/run-%d/%s", id, coding.Path) }
func EditHeading(src []byte, title string) ([]byte, error) {
	i := bytes.IndexByte(src, '\n')
	if len(src) > MaxReport || i < 2 || !bytes.HasPrefix(src, []byte("# ")) || !utf8.Valid(src) || bytes.IndexByte(src, 0) >= 0 || bytes.Contains(src, []byte{'\r'}) {
		return nil, Invalid
	}
	b := append([]byte("# "+title), src[i:]...)
	if len(b) > MaxReport {
		return nil, Invalid
	}
	return b, nil
}

type Delivery struct {
	Attempt       string         `json:"attempt_id,omitempty"`
	Tests         *coding.Checks `json:"tests,omitempty"`
	Thread        string         `json:"thread_id"`
	Run           int            `json:"run_id"`
	Issue         int            `json:"issue_id"`
	Revision      int            `json:"revision"`
	RunState      string         `json:"run_state"`
	IssueState    string         `json:"issue_state"`
	InputHash     string         `json:"input_sha256"`
	OutputHash    string         `json:"candidate_sha256,omitempty"`
	CandidatePath string         `json:"candidate_path,omitempty"`
	ActualPath    string         `json:"actual_path,omitempty"`
	WriteState    string         `json:"write_state"`
	AcceptedBy    string         `json:"accepted_by,omitempty"`
	AcceptedHash  string         `json:"accepted_sha256,omitempty"`
}
type Work struct {
	KnowledgeManifest *KnowledgeManifest      `json:"knowledge_manifest,omitempty"`
	KnowledgeSource   *ProjectMarkdownReceipt `json:"knowledge_source,omitempty"`
	Attempt           string                  `json:"attempt_id,omitempty"`
	Run               int                     `json:"run_id"`
	Spec              Spec                    `json:"spec"`
	Input             []byte                  `json:"input"`
	InputHash         string                  `json:"input_sha256"`
}
type ResultReceipt struct {
	Run     int    `json:"run_id"`
	Attempt string `json:"attempt_id"`
	Hash    string `json:"sha256"`
	State   string `json:"status"`
}
type WriteReceipt struct {
	Run     int    `json:"run_id"`
	Attempt string `json:"attempt_id"`
	Hash    string `json:"sha256"`
	Path    string `json:"actual_path"`
}
type Inspection struct {
	Delivery
	KnowledgeManifest *KnowledgeManifest      `json:"knowledge_manifest,omitempty"`
	KnowledgeSource   *ProjectMarkdownReceipt `json:"knowledge_source,omitempty"`
	RetryChecks       []RetryCheck            `json:"retry_checks,omitempty"`
	Spec              Spec                    `json:"spec"`
	Input             []byte                  `json:"input"`
	Candidate         []byte                  `json:"candidate,omitempty"`
	File              []byte                  `json:"actual_file,omitempty"`
}

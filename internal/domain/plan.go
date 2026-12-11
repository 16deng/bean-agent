package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/16deng/bean-agent/internal/coding"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Fault string

func (f Fault) Error() string { return string(f) }

const (
	Invalid     Fault = "invalid_request"
	Denied      Fault = "scope_denied"
	Unapproved  Fault = "plan_not_approved"
	Stale       Fault = "stale_revision"
	Missing     Fault = "not_found"
	Unavailable Fault = "execution_unavailable"
	KeyConflict Fault = "idempotency_conflict"
	Thread            = "ledger"
	Report            = "reports/monthly.md"
	FirstLine         = "replace_first_heading_only"
)

type Spec struct {
	Path          string `json:"path"`
	Operation     string `json:"operation"`
	Title         string `json:"title"`
	Acceptor      string `json:"acceptor"`
	Output        string `json:"output_path,omitempty"`
	Goal          string `json:"goal,omitempty"`
	Suite         string `json:"test_suite_sha256,omitempty"`
	KnowledgeHash string `json:"knowledge_sha256,omitempty"`
	ManifestHash  string `json:"knowledge_manifest_sha256,omitempty"`
	Reviewer      string `json:"reviewer,omitempty"`
	Follow        string `json:"follow,omitempty"`
}

func (s Spec) Validate() error {
	if s.Follow != "" && (s.Follow != FollowVerifyDeliveredOnce || s.Operation != FirstLine || s.Output != VersionPath) {
		return Invalid
	}
	if s.Operation == coding.Operation {
		base := CodingSpec(s.Acceptor)
		base.KnowledgeHash = s.KnowledgeHash
		base.ManifestHash = s.ManifestHash
		if s.Reviewer == "owner" && s.Acceptor == "main" {
			base.Reviewer = s.Reviewer
		}
		if s == base && (s.Acceptor == "main" || s.Acceptor == "owner") &&
			(s.KnowledgeHash == "" || ValidDigest(s.KnowledgeHash)) &&
			(s.ManifestHash == "" || (s.KnowledgeHash == "" && ValidDigest(s.ManifestHash))) {
			return nil
		}
		return Invalid
	}
	if s.Goal != "" || s.Suite != "" || s.KnowledgeHash != "" || s.ManifestHash != "" || s.Reviewer != "" {
		return Invalid
	}
	if s.Output != "" && s.Output != VersionPath {
		return Invalid
	}
	if s.Path != Report || s.Operation != FirstLine || (s.Acceptor != "main" && s.Acceptor != "owner") || !utf8.ValidString(s.Title) || len(s.Title) > 256 || strings.TrimSpace(s.Title) == "" || strings.IndexFunc(s.Title, unicode.IsControl) >= 0 {
		return Invalid
	}
	return nil
}
func CodingSpec(acceptor string) Spec {
	return Spec{Path: coding.Path, Operation: coding.Operation, Goal: coding.Goal, Output: coding.OutputPath, Acceptor: acceptor, Suite: coding.SuiteHash()}
}
func Hash(b []byte) string    { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func (s Spec) Digest() string { b, _ := json.Marshal(s); return Hash(b) }

func ValidDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && s == strings.ToLower(s)
}

type Plan struct {
	Revision          int                     `json:"revision"`
	Digest            string                  `json:"sha256"`
	Spec              Spec                    `json:"spec"`
	ApprovedBy        *string                 `json:"approved_by"`
	ApprovedAt        *time.Time              `json:"approved_at"`
	Active            bool                    `json:"active"`
	KnowledgeText     string                  `json:"knowledge_text,omitempty"`
	KnowledgeSource   *ProjectMarkdownReceipt `json:"knowledge_source,omitempty"`
	KnowledgeManifest *KnowledgeManifest      `json:"knowledge_manifest,omitempty"`
}
type Selection struct {
	Revision int    `json:"revision"`
	Digest   string `json:"sha256"`
}

var requestKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,96}$`)

func ValidRequestKey(key string) bool { return requestKey.MatchString(key) }

func (p Plan) Authorizes(s Selection) error {
	if p.Revision != s.Revision || p.Digest != s.Digest {
		return Stale
	}
	if p.ApprovedBy == nil || !p.Active {
		return Unapproved
	}
	return nil
}

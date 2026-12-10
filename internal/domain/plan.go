package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	Thread            = "ledger"
	Report            = "reports/monthly.md"
	FirstLine         = "replace_first_heading_only"
)

type Spec struct {
	Path      string `json:"path"`
	Operation string `json:"operation"`
	Title     string `json:"title"`
	Acceptor  string `json:"acceptor"`
	Output    string `json:"output_path,omitempty"`
}

func (s Spec) Validate() error {
	if s.Output != "" && s.Output != VersionPath {
		return Invalid
	}
	if s.Path != Report || s.Operation != FirstLine || (s.Acceptor != "main" && s.Acceptor != "owner") || !utf8.ValidString(s.Title) || len(s.Title) > 256 || strings.TrimSpace(s.Title) == "" || strings.IndexFunc(s.Title, unicode.IsControl) >= 0 {
		return Invalid
	}
	return nil
}
func Hash(b []byte) string    { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func (s Spec) Digest() string { b, _ := json.Marshal(s); return Hash(b) }

type Plan struct {
	Revision   int        `json:"revision"`
	Digest     string     `json:"sha256"`
	Spec       Spec       `json:"spec"`
	ApprovedBy *string    `json:"approved_by"`
	ApprovedAt *time.Time `json:"approved_at"`
	Active     bool       `json:"active"`
}
type Selection struct {
	Revision int    `json:"revision"`
	Digest   string `json:"sha256"`
}

func (p Plan) Authorizes(s Selection) error {
	if p.Revision != s.Revision || p.Digest != s.Digest {
		return Stale
	}
	if p.ApprovedBy == nil || !p.Active {
		return Unapproved
	}
	return nil
}

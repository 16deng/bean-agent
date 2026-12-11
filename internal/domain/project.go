package domain

import (
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Project struct {
	ID            string    `json:"project_id"`
	Name          string    `json:"name"`
	GitRemote     string    `json:"git_remote,omitempty"`
	InitialCommit string    `json:"initial_commit"`
	CreatedBy     string    `json:"created_by"`
	CreatedAt     time.Time `json:"created_at"`
}

type ProjectRegistration struct {
	ProjectID     string `json:"project_id,omitempty"`
	Name          string `json:"name"`
	GitRemote     string `json:"git_remote,omitempty"`
	InitialCommit string `json:"initial_commit"`
}

func NewProjectID() string {
	return "proj_" + strings.ToLower(rand.Text())
}

type ProjectBinding struct {
	ProjectID     string `json:"project_id"`
	Name          string `json:"name"`
	ControlAddr   string `json:"control_addr"`
	InitialCommit string `json:"initial_commit"`
}

func ValidProjectID(s string) bool {
	if len(s) < 1 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLower && !isDigit {
			return false
		}
		if !isLower && !isDigit && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func ValidGitCommit(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && s == strings.ToLower(s)
}

func (r ProjectRegistration) Validate() error {
	if r.ProjectID != "" && !ValidProjectID(r.ProjectID) {
		return Invalid
	}
	if !utf8.ValidString(r.Name) || len(r.Name) > 128 || strings.TrimSpace(r.Name) == "" || strings.IndexFunc(r.Name, unicode.IsControl) >= 0 {
		return Invalid
	}
	if r.GitRemote != "" {
		if !utf8.ValidString(r.GitRemote) || len(r.GitRemote) > 512 || strings.TrimSpace(r.GitRemote) != r.GitRemote || strings.IndexFunc(r.GitRemote, unicode.IsControl) >= 0 {
			return Invalid
		}
		clean, err := ProjectRemote(r.GitRemote)
		if err != nil || clean != r.GitRemote {
			return Invalid
		}
	}
	if !ValidGitCommit(r.InitialCommit) {
		return Invalid
	}
	return nil
}

var gitRemoteHelper = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*::`)

// ProjectRemote removes transport credentials before registration. The API
// independently checks that incoming metadata is already in its public form.
func ProjectRemote(raw string) (string, error) {
	if !utf8.ValidString(raw) || strings.ContainsFunc(raw, unicode.IsControl) || gitRemoteHelper.MatchString(raw) {
		return "", Invalid
	}
	if !strings.Contains(raw, "://") {
		return raw, nil // A local path or Git's user@host:path syntax.
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || (u.Host == "" && u.Scheme != "file") {
		return "", Invalid
	}
	switch u.Scheme {
	case "ssh", "git+ssh", "ssh+git":
		if u.User != nil {
			u.User = url.User(u.User.Username())
		}
	case "https", "http", "git", "file":
		u.User = nil
	default:
		return "", Invalid
	}
	u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = "", "", "", false
	return u.String(), nil
}

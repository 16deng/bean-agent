package domain

import (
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

type ProjectBinding struct {
	ProjectID     string `json:"project_id"`
	Name          string `json:"name"`
	ControlAddr   string `json:"control_addr"`
	InitialCommit string `json:"initial_commit"`
}

var projectRemoteHelper = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+._-]*::`)
var projectRemoteURL = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)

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
	if remote, err := PublicProjectRemote(r.GitRemote); err != nil || remote != r.GitRemote {
		return Invalid
	}
	if !ValidGitCommit(r.InitialCommit) {
		return Invalid
	}
	return nil
}

// PublicProjectRemote validates origin metadata and strips URL credentials.
func PublicProjectRemote(remote string) (string, error) {
	if !utf8.ValidString(remote) || len(remote) > 512 || strings.TrimSpace(remote) != remote ||
		strings.ContainsFunc(remote, unicode.IsControl) || projectRemoteHelper.MatchString(remote) {
		return "", Invalid
	}
	if !projectRemoteURL.MatchString(remote) {
		return remote, nil
	}
	parsed, err := url.Parse(remote)
	if err != nil {
		return "", Invalid
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme == "file" && parsed.Path == "" || scheme != "file" && parsed.Hostname() == "" {
		return "", Invalid
	}
	redact := parsed.ForceQuery || parsed.RawQuery != "" || parsed.Fragment != ""
	if parsed.User != nil {
		if scheme == "ssh" || scheme == "git+ssh" {
			if _, password := parsed.User.Password(); password {
				parsed.User = url.User(parsed.User.Username())
				redact = true
			}
		} else {
			parsed.User = nil
			redact = true
		}
	}
	if !redact {
		return remote, nil
	}
	parsed.RawQuery, parsed.Fragment, parsed.RawFragment, parsed.ForceQuery = "", "", "", false
	return parsed.String(), nil
}

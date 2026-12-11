package domain

import (
	"crypto/rand"
	"encoding/hex"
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
	}
	if !ValidGitCommit(r.InitialCommit) {
		return Invalid
	}
	return nil
}

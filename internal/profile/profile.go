// Package profile manages the local BeanAgent profile stored at ~/.bean/profile.json.
package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

const SchemaVersion = 1

// Profile is the private, user-scoped configuration for the bean light client.
type Profile struct {
	SchemaVersion int          `json:"schema_version"` // 固定为 1
	ServerURL     string       `json:"server_url,omitempty"`
	Token         string       `json:"token,omitempty"`
	PrefixKey     string       `json:"prefix_key,omitempty"` // 默认 "ctrl+b"；在 $TMUX 下未显式配置时自动避让为 "ctrl+a"
	QBase         QBaseConfig  `json:"qbase,omitempty"`
	Review        ReviewConfig `json:"review,omitempty"`
	// SSHTargets maps a worker device id (or "default") to the SSH destination
	// used for one-key terminal takeover. Values never contain shell syntax.
	SSHTargets map[string]string `json:"ssh_targets,omitempty"`
}

// QBaseConfig binds the optional qbase vault.
type QBaseConfig struct {
	VaultDir string `json:"vault_dir,omitempty"` // 为空时默认回退 ~/.bean/brain
}

// ReviewConfig controls the optional independent reviewer.
type ReviewConfig struct {
	DefaultHarness string `json:"default_harness,omitempty"` // 如 "codex" 或 "claude"
	AutoOnComplete bool   `json:"auto_on_complete"`          // 默认 false（手动一键召唤）
}

// Default returns a profile populated with schema defaults.
func Default() Profile {
	return Profile{SchemaVersion: SchemaVersion}
}

// DefaultPath returns ~/.bean/profile.json.
func DefaultPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", errors.New("cannot determine user home directory")
	}
	return filepath.Join(home, ".bean", "profile.json"), nil
}

// Load reads a profile from path. An empty path selects the default location.
// A missing or empty file yields the default profile.
func Load(path string) (Profile, error) {
	if strings.TrimSpace(path) == "" {
		var err error
		path, err = DefaultPath()
		if err != nil {
			return Profile{}, err
		}
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Default(), nil
	}
	if err != nil {
		return Default(), err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return Default(), nil
	}
	var p Profile
	if err := json.Unmarshal(data, &p); err != nil {
		return Default(), fmt.Errorf("parse profile %s: %w", path, err)
	}
	if p.SchemaVersion == 0 {
		p.SchemaVersion = SchemaVersion
	}
	if p.SchemaVersion != SchemaVersion {
		return Default(), fmt.Errorf("unsupported profile schema_version %d", p.SchemaVersion)
	}
	return p, nil
}

// Save atomically writes the profile as a 0600 file inside a 0700 directory.
func Save(path string, p Profile) error {
	if strings.TrimSpace(path) == "" {
		var err error
		path, err = DefaultPath()
		if err != nil {
			return err
		}
	}
	if p.SchemaVersion == 0 {
		p.SchemaVersion = SchemaVersion
	}
	if p.SchemaVersion != SchemaVersion {
		return fmt.Errorf("unsupported profile schema_version %d", p.SchemaVersion)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	dir := filepath.Dir(abs)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(dir, 0700); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".profile-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, abs); err != nil {
		return err
	}
	committed = true
	if err := os.Chmod(abs, 0600); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if d, err := os.Open(dir); err == nil {
			_ = d.Sync()
			_ = d.Close()
		}
	}
	return nil
}

// sshTargetPattern bounds an SSH destination such as user@host or a config
// alias. A leading dash is rejected so the value can never be parsed as an ssh
// option, and whitespace/shell metacharacters are never accepted.
var sshTargetPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:@+-]{0,159}$`)

// ValidSSHTarget reports whether value is a safe SSH destination argument.
func ValidSSHTarget(value string) bool {
	return sshTargetPattern.MatchString(value)
}

// SSHTargetFor resolves the SSH destination for a remote worker device. An
// exact device match wins, then the optional "default" entry.
func (p Profile) SSHTargetFor(device string) (string, bool) {
	if len(p.SSHTargets) == 0 {
		return "", false
	}
	if target, ok := p.SSHTargets[device]; ok && ValidSSHTarget(target) {
		return target, true
	}
	if target, ok := p.SSHTargets["default"]; ok && ValidSSHTarget(target) {
		return target, true
	}
	return "", false
}

// ParsePrefixKey parses ctrl+a..ctrl+z and returns the control byte and canonical name.
func ParsePrefixKey(value string) (byte, string, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	if !strings.HasPrefix(value, "ctrl+") {
		return 0, "", false
	}
	key := strings.TrimPrefix(value, "ctrl+")
	if len(key) != 1 || key[0] < 'a' || key[0] > 'z' {
		return 0, "", false
	}
	b := key[0] - 'a' + 1
	return b, "ctrl+" + key, true
}

// ResolvePrefixKey resolves the effective prefix key. An explicit profile value
// wins; otherwise $TMUX users get ctrl+a and everyone else ctrl+b.
func ResolvePrefixKey(p Profile, inTmux bool) (byte, string) {
	if strings.TrimSpace(p.PrefixKey) != "" {
		if b, name, ok := ParsePrefixKey(p.PrefixKey); ok {
			return b, name
		}
	}
	if inTmux {
		return 0x01, "ctrl+a"
	}
	return 0x02, "ctrl+b"
}

// BrainDir returns the configured central project-memory directory, falling
// back to ~/.bean/brain when no vault is bound.
func (p Profile) BrainDir() (string, error) {
	if strings.TrimSpace(p.QBase.VaultDir) != "" {
		dir := p.QBase.VaultDir
		if strings.HasPrefix(dir, "~") {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			dir = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(dir, "~"), string(os.PathSeparator)))
		}
		return filepath.Clean(dir), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".bean", "brain"), nil
}

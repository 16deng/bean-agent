package mux

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxHarnessConfigBytes = 256 << 10

var (
	harnessIDPattern  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	harnessEnvPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// HarnessProfile declaratively describes a terminal Agent CLI hosted inside a
// bean mux PTY session (Herdr-style zero-protocol-adapter harness).
type HarnessProfile struct {
	ID               string            `json:"id"`
	Label            string            `json:"label,omitempty"`
	Command          string            `json:"command"`
	Args             []string          `json:"args,omitempty"`
	ModelFlag        string            `json:"model_flag,omitempty"`
	DefaultModel     string            `json:"default_model,omitempty"`
	PromptMode       string            `json:"prompt_mode,omitempty"`
	PromptFlag       string            `json:"prompt_flag,omitempty"`
	SystemPromptFlag string            `json:"system_prompt_flag,omitempty"`
	Env              map[string]string `json:"env,omitempty"`
}

// SupportsSystemPrompt reports whether context can be injected through a CLI
// argument without writing files into the business repository.
func (p HarnessProfile) SupportsSystemPrompt() bool {
	return strings.TrimSpace(p.SystemPromptFlag) != ""
}

// WithSystemPrompt returns argv with the context injected through the profile's
// system prompt flag when supported. Unsupported profiles return argv unchanged,
// never writing files to the repository.
func (p HarnessProfile) WithSystemPrompt(argv []string, prompt string) []string {
	if !p.SupportsSystemPrompt() || strings.TrimSpace(prompt) == "" {
		return argv
	}
	out := append([]string(nil), argv...)
	out = append(out, p.SystemPromptFlag, prompt)
	return out
}

// DisplayLabel returns the human-readable label for TUI display.
func (p HarnessProfile) DisplayLabel() string {
	if strings.TrimSpace(p.Label) != "" {
		return p.Label
	}
	return p.ID
}

// Validate checks profile syntax and rejects unsafe or ambiguous fields.
func (p HarnessProfile) Validate() error {
	if !harnessIDPattern.MatchString(p.ID) {
		return fmt.Errorf("invalid harness id %q", p.ID)
	}
	if !validHarnessToken(p.Command, 256, true) {
		return fmt.Errorf("harness %q: invalid command", p.ID)
	}
	if p.Label != "" && !validShortText(p.Label, 64) {
		return fmt.Errorf("harness %q: invalid label", p.ID)
	}
	if len(p.Args) > 32 {
		return fmt.Errorf("harness %q: too many default args", p.ID)
	}
	for _, arg := range p.Args {
		if !validHarnessToken(arg, 512, true) {
			return fmt.Errorf("harness %q: invalid arg %q", p.ID, arg)
		}
	}
	if p.ModelFlag != "" && !validHarnessToken(p.ModelFlag, 64, false) {
		return fmt.Errorf("harness %q: invalid model_flag %q", p.ID, p.ModelFlag)
	}
	if p.SystemPromptFlag != "" && !validHarnessToken(p.SystemPromptFlag, 64, false) {
		return fmt.Errorf("harness %q: invalid system_prompt_flag %q", p.ID, p.SystemPromptFlag)
	}
	if p.DefaultModel != "" {
		if p.ModelFlag == "" {
			return fmt.Errorf("harness %q: default_model requires model_flag", p.ID)
		}
		if !validHarnessToken(p.DefaultModel, 128, false) {
			return fmt.Errorf("harness %q: invalid default_model %q", p.ID, p.DefaultModel)
		}
	}
	switch p.PromptMode {
	case "", "pty_stdin", "arg":
	case "flag":
		if !validHarnessToken(p.PromptFlag, 64, false) {
			return fmt.Errorf("harness %q: prompt_mode \"flag\" requires a valid prompt_flag", p.ID)
		}
	default:
		return fmt.Errorf("harness %q: unsupported prompt_mode %q", p.ID, p.PromptMode)
	}
	if len(p.Env) > 32 {
		return fmt.Errorf("harness %q: too many env entries", p.ID)
	}
	for k, v := range p.Env {
		if !harnessEnvPattern.MatchString(k) {
			return fmt.Errorf("harness %q: invalid env key %q", p.ID, k)
		}
		if strings.HasPrefix(strings.ToUpper(k), "BEAN_") {
			return fmt.Errorf("harness %q: env key %q cannot override reserved BEAN_* variables", p.ID, k)
		}
		if !utf8.ValidString(v) || len(v) > 4096 || strings.ContainsRune(v, 0) {
			return fmt.Errorf("harness %q: invalid env value for %q", p.ID, k)
		}
	}
	return nil
}

func validHarnessToken(s string, maxLen int, allowSpace bool) bool {
	if s == "" || len(s) > maxLen || !utf8.ValidString(s) {
		return false
	}
	if strings.TrimSpace(s) == "" {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
		if !allowSpace && unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// BuiltinHarnesses returns the default Herdr-style terminal Agent CLI presets.
func BuiltinHarnesses() []HarnessProfile {
	return []HarnessProfile{
		{ID: "agy", Label: "Antigravity (agy)", Command: "agy", ModelFlag: "--model", PromptMode: "pty_stdin"},
		{ID: "codex", Label: "Codex", Command: "codex", ModelFlag: "--model", PromptMode: "pty_stdin"},
		{ID: "claude", Label: "Claude Code", Command: "claude", ModelFlag: "--model", PromptMode: "pty_stdin", SystemPromptFlag: "--append-system-prompt"},
		{ID: "codebuddy", Label: "CodeBuddy", Command: "codebuddy", ModelFlag: "--model", PromptMode: "pty_stdin"},
		{ID: "opencode", Label: "OpenCode", Command: "opencode", ModelFlag: "--model", PromptMode: "pty_stdin"},
		{ID: "gemini", Label: "Gemini CLI", Command: "gemini", ModelFlag: "--model", PromptMode: "pty_stdin"},
		{ID: "pi", Label: "Pi", Command: "pi", ModelFlag: "--model", PromptMode: "pty_stdin"},
		{ID: "aider", Label: "Aider", Command: "aider", ModelFlag: "--model", PromptMode: "pty_stdin"},
	}
}

type harnessConfigFile struct {
	Harnesses []HarnessProfile `json:"harnesses"`
}

// HarnessRegistry holds built-in and user-defined terminal Agent CLI profiles.
type HarnessRegistry struct {
	order    []string
	profiles map[string]HarnessProfile
}

// NewHarnessRegistry builds a registry initialized with built-in presets.
func NewHarnessRegistry() *HarnessRegistry {
	r := &HarnessRegistry{
		profiles: make(map[string]HarnessProfile),
	}
	for _, p := range BuiltinHarnesses() {
		r.order = append(r.order, p.ID)
		r.profiles[p.ID] = p
	}
	return r
}

// DefaultHarnessConfigPath returns ~/.config/bean-agent/harnesses.json (or OS equivalent).
func DefaultHarnessConfigPath() string {
	dir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return ""
	}
	return filepath.Join(dir, "bean-agent", "harnesses.json")
}

// LoadHarnessRegistry loads built-in presets and merges an optional JSON config.
// When explicitPath is non-empty, missing or invalid files return an error.
// When explicitPath is empty, DefaultHarnessConfigPath() is loaded if present.
func LoadHarnessRegistry(explicitPath string) (*HarnessRegistry, error) {
	reg := NewHarnessRegistry()
	path := strings.TrimSpace(explicitPath)
	required := path != ""
	if !required {
		path = DefaultHarnessConfigPath()
		if path == "" {
			return reg, nil
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		if !required && errors.Is(err, os.ErrNotExist) {
			return reg, nil
		}
		return nil, fmt.Errorf("load harness config %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("harness config %s must be a regular file", path)
	}
	if info.Size() > maxHarnessConfigBytes {
		return nil, fmt.Errorf("harness config %s exceeds %d bytes", path, maxHarnessConfigBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read harness config %s: %w", path, err)
	}
	if err := reg.MergeJSON(data); err != nil {
		return nil, fmt.Errorf("parse harness config %s: %w", path, err)
	}
	return reg, nil
}

// MergeJSON parses a JSON harness config and registers or overrides profiles.
func (r *HarnessRegistry) MergeJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var cfg harnessConfigFile
	if err := dec.Decode(&cfg); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("unexpected trailing data after JSON object")
	}
	if len(cfg.Harnesses) == 0 {
		return errors.New("harnesses list must not be empty")
	}
	for _, p := range cfg.Harnesses {
		if err := p.Validate(); err != nil {
			return err
		}
		if _, exists := r.profiles[p.ID]; !exists {
			r.order = append(r.order, p.ID)
		}
		r.profiles[p.ID] = p
	}
	return nil
}

// Profiles returns all registered profiles in deterministic order.
func (r *HarnessRegistry) Profiles() []HarnessProfile {
	out := make([]HarnessProfile, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.profiles[id])
	}
	return out
}

// Lookup finds a profile by ID.
func (r *HarnessRegistry) Lookup(id string) (HarnessProfile, bool) {
	if r == nil {
		return HarnessProfile{}, false
	}
	p, ok := r.profiles[id]
	return p, ok
}

// DiscoveredHarness reports a registered profile and its local installation state.
type DiscoveredHarness struct {
	Profile      HarnessProfile `json:"profile"`
	Installed    bool           `json:"installed"`
	ResolvedPath string         `json:"resolved_path,omitempty"`
}

// Discover checks PATH availability for every registered profile.
func (r *HarnessRegistry) Discover(lookPath func(string) (string, error)) []DiscoveredHarness {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	profiles := r.Profiles()
	out := make([]DiscoveredHarness, 0, len(profiles))
	for _, p := range profiles {
		path, err := lookPath(p.Command)
		out = append(out, DiscoveredHarness{
			Profile:      p,
			Installed:    err == nil && path != "",
			ResolvedPath: path,
		})
	}
	return out
}

// Resolve resolves a harness ID (with optional extra args) or a raw command line
// into a display label, executable argv, and sorted extra environment entries.
func (r *HarnessRegistry) Resolve(spec string, lookPath func(string) (string, error)) (label string, argv []string, env []string, err error) {
	tokens := splitHarnessCommand(spec)
	if len(tokens) == 0 {
		return "", nil, nil, errors.New("command must not be empty")
	}
	for _, tok := range tokens {
		if !utf8.ValidString(tok) || strings.ContainsFunc(tok, unicode.IsControl) {
			return "", nil, nil, errors.New("command contains invalid control characters")
		}
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if p, ok := r.Lookup(tokens[0]); ok {
		exe := p.Command
		if resolved, lookErr := lookPath(p.Command); lookErr == nil && resolved != "" {
			exe = resolved
		}
		argv = append(argv, exe)
		argv = append(argv, p.Args...)
		extraArgs := tokens[1:]
		if p.DefaultModel != "" && p.ModelFlag != "" && !hasArgFlag(extraArgs, p.ModelFlag) {
			argv = append(argv, p.ModelFlag, p.DefaultModel)
		}
		argv = append(argv, extraArgs...)
		return p.DisplayLabel(), argv, sortedEnvList(p.Env), nil
	}
	return filepath.Base(tokens[0]), tokens, nil, nil
}

// ResolveWithSystemPrompt resolves a harness spec and appends the assembled
// context through the profile's SystemPromptFlag when the profile supports it.
// It returns the matched profile and whether injection happened; unsupported
// profiles are returned unchanged (delivery "none"/"not_delivered").
func (r *HarnessRegistry) ResolveWithSystemPrompt(spec, prompt string, lookPath func(string) (string, error)) (label string, argv []string, env []string, profile HarnessProfile, injected bool, err error) {
	tokens := splitHarnessCommand(spec)
	label, argv, env, err = r.Resolve(spec, lookPath)
	if err != nil || len(tokens) == 0 {
		return label, argv, env, HarnessProfile{}, false, err
	}
	p, ok := r.Lookup(tokens[0])
	if !ok {
		return label, argv, env, HarnessProfile{}, false, nil
	}
	if p.SupportsSystemPrompt() && strings.TrimSpace(prompt) != "" {
		argv = p.WithSystemPrompt(argv, prompt)
		return label, argv, env, p, true, nil
	}
	return label, argv, env, p, false, nil
}

func hasArgFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag || strings.HasPrefix(a, flag+"=") {
			return true
		}
	}
	return false
}

func sortedEnvList(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

// splitHarnessCommand splits a command string on whitespace while honoring
// single and double quotes (consistent with splitCommand in tui_linux.go).
func splitHarnessCommand(s string) []string {
	var parts []string
	var cur strings.Builder
	var quote rune
	flush := func() {
		if cur.Len() > 0 {
			parts = append(parts, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
		case r == ' ' || r == '\t':
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return parts
}

// FormatHarnessList renders a concise human-readable table of registered harnesses.
func FormatHarnessList(items []DiscoveredHarness) string {
	var b strings.Builder
	for _, item := range items {
		state := "missing"
		detail := item.Profile.Command
		if item.Installed {
			state = "installed"
			detail = item.ResolvedPath
		}
		fmt.Fprintf(&b, "%-12s %-10s %-20s %s", item.Profile.ID, state, item.Profile.DisplayLabel(), detail)
		if len(item.Profile.Args) > 0 {
			fmt.Fprintf(&b, " %s", strings.Join(item.Profile.Args, " "))
		}
		if item.Profile.DefaultModel != "" && item.Profile.ModelFlag != "" {
			fmt.Fprintf(&b, " %s %s", item.Profile.ModelFlag, item.Profile.DefaultModel)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

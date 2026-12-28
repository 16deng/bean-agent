package domain

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxSkillInputBytes bounds one PUT /v2/skills/{skill_id} request body.
	MaxSkillInputBytes = 1 << 20
	// MaxAgentInputBytes bounds one PUT /v2/agents/{agent_id} request body.
	MaxAgentInputBytes = 128 << 10
	// MaxRuntimeInputBytes bounds one PUT /v2/runtimes/{runtime_id} request body.
	MaxRuntimeInputBytes = 64 << 10

	MaxSkillMDBytes            = 65536
	MaxSkillFilesJSONBytes     = 512 << 10
	MaxAgentSystemPromptBytes  = 32768
	MaxRuntimeJSONBytes        = 16384
	RuntimeHeartbeatStaleAfter = 90 * time.Second
)

// InUse reports that a resource is still referenced and cannot be deleted.
const InUse Fault = "resource_in_use"

const (
	RuntimeStatusOnline   = "online"
	RuntimeStatusOffline  = "offline"
	RuntimeStatusDisabled = "disabled"
)

var agentResourceIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// ValidRuntimeID reports whether id matches the Runtime identifier contract.
func ValidRuntimeID(id string) bool { return agentResourceIDPattern.MatchString(id) }

// ValidSkillID reports whether id matches the Skill identifier contract.
func ValidSkillID(id string) bool { return agentResourceIDPattern.MatchString(id) }

// ValidAgentID reports whether id matches the Agent identifier contract.
func ValidAgentID(id string) bool { return agentResourceIDPattern.MatchString(id) }

// ValidRuntimeDriver reports whether driver is a supported external Harness.
func ValidRuntimeDriver(driver string) bool {
	switch driver {
	case "claude", "codebuddy", "codex", "opencode", "pi", "agy", "custom":
		return true
	}
	return false
}

// ValidRuntimeOrchestratorLevel reports whether level is a stored
// orchestrator-disable attestation level.
func ValidRuntimeOrchestratorLevel(level string) bool {
	switch level {
	case "hard", "tool_filter", "soft":
		return true
	}
	return false
}

// ValidRuntimeStatus reports whether status is any stored Runtime status.
func ValidRuntimeStatus(status string) bool {
	return status == RuntimeStatusOnline || status == RuntimeStatusOffline || status == RuntimeStatusDisabled
}

// ValidRuntimeReportStatus reports whether a worker heartbeat may request status.
func ValidRuntimeReportStatus(status string) bool {
	return status == RuntimeStatusOnline || status == RuntimeStatusOffline
}

// ValidSessionPolicy reports whether policy is a supported Agent session mode.
func ValidSessionPolicy(policy string) bool {
	switch policy {
	case "per_issue_warm", "fresh_per_run", "long_lived":
		return true
	}
	return false
}

// ValidReasoningEffort reports whether effort is a supported Agent effort level.
func ValidReasoningEffort(effort string) bool {
	switch effort {
	case "low", "medium", "high", "max":
		return true
	}
	return false
}

func validBoundedDisplayName(value string, maxRunes int) bool {
	if !utf8.ValidString(value) || strings.IndexByte(value, 0) >= 0 || strings.TrimSpace(value) == "" {
		return false
	}
	if utf8.RuneCountInString(value) > maxRunes {
		return false
	}
	return !strings.ContainsFunc(value, unicode.IsControl)
}

func normalizeJSONObject(value map[string]any, maxBytes int, rejectCredentials bool) (map[string]any, []byte, error) {
	if value == nil {
		value = map[string]any{}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, nil, Invalid
	}
	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.UseNumber()
	var normalized map[string]any
	if err := dec.Decode(&normalized); err != nil || normalized == nil {
		return nil, nil, Invalid
	}
	if hasJSONValueProblem(normalized, rejectCredentials) {
		return nil, nil, Invalid
	}
	canonical, err := json.Marshal(normalized)
	if err != nil || len(canonical) > maxBytes {
		return nil, nil, Invalid
	}
	return normalized, canonical, nil
}

func hasJSONValueProblem(value any, rejectCredentials bool) bool {
	switch v := value.(type) {
	case nil, bool:
		return false
	case json.Number:
		_, err := v.Float64()
		return err != nil
	case string:
		return !utf8.ValidString(v) || strings.IndexByte(v, 0) >= 0
	case []any:
		for _, item := range v {
			if hasJSONValueProblem(item, rejectCredentials) {
				return true
			}
		}
		return false
	case map[string]any:
		for key, item := range v {
			if !utf8.ValidString(key) || strings.IndexByte(key, 0) >= 0 {
				return true
			}
			if rejectCredentials && SensitiveRuntimeConfigKey(key) {
				return true
			}
			if hasJSONValueProblem(item, rejectCredentials) {
				return true
			}
		}
		return false
	default:
		return true
	}
}

// SensitiveRuntimeConfigKey rejects credential-bearing field names and any
// BEAN_* control-plane variable from Runtime config_json.
func SensitiveRuntimeConfigKey(key string) bool {
	if !utf8.ValidString(key) || strings.IndexByte(key, 0) >= 0 {
		return true
	}
	if strings.HasPrefix(strings.ToUpper(key), "BEAN_") {
		return true
	}
	words := configKeyWords(key)
	for _, word := range words {
		switch word {
		case "token", "auth", "authorization", "secret", "secrets", "password", "passwd", "pwd",
			"credential", "credentials", "cookie", "cookies", "apikey", "bearer", "env", "environment":
			return true
		}
	}
	for i, word := range words {
		if word == "key" && (len(words) == 1 || keyPrefixNeedsProtection(words, i)) {
			return true
		}
	}
	compact := strings.Join(words, "")
	for _, compound := range []string{
		"apikey", "authtoken", "accesstoken", "refreshtoken", "idtoken", "bearertoken",
		"secretkey", "privatekey", "accesskey", "clientsecret", "signingkey",
	} {
		if strings.Contains(compact, compound) {
			return true
		}
	}
	return false
}

func keyPrefixNeedsProtection(words []string, index int) bool {
	if index == 0 {
		return false
	}
	switch words[index-1] {
	case "api", "auth", "access", "private", "secret", "signing", "encryption", "client", "ssh", "provider":
		return true
	}
	return false
}

func configKeyWords(key string) []string {
	var words []string
	var current []rune
	flush := func() {
		if len(current) > 0 {
			words = append(words, strings.ToLower(string(current)))
			current = current[:0]
		}
	}
	var previous rune
	for _, r := range key {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if unicode.IsUpper(r) && (unicode.IsLower(previous) || unicode.IsDigit(previous)) {
				flush()
			}
			current = append(current, r)
		} else {
			flush()
		}
		previous = r
	}
	flush()
	return words
}

// RuntimeReport is the worker-authenticated Runtime heartbeat payload. Device
// identity is derived only from the Device ticket, never from this body.
type RuntimeReport struct {
	Driver                   string         `json:"driver"`
	DisplayName              string         `json:"display_name"`
	ConfigJSON               map[string]any `json:"config_json,omitempty"`
	CapabilitiesJSON         map[string]any `json:"capabilities_json,omitempty"`
	OrchestratorDisableLevel string         `json:"orchestrator_disable_level"`
	Status                   string         `json:"status,omitempty"`
}

// Normalize validates a reported Runtime and applies safe defaults.
func (r RuntimeReport) Normalize() (RuntimeReport, error) {
	if !ValidRuntimeDriver(r.Driver) || !validBoundedDisplayName(r.DisplayName, 128) ||
		!ValidRuntimeOrchestratorLevel(r.OrchestratorDisableLevel) {
		return RuntimeReport{}, Invalid
	}
	if r.Status == "" {
		r.Status = RuntimeStatusOnline
	}
	if !ValidRuntimeReportStatus(r.Status) {
		return RuntimeReport{}, Invalid
	}
	var err error
	r.ConfigJSON, _, err = normalizeJSONObject(r.ConfigJSON, MaxRuntimeJSONBytes, true)
	if err != nil {
		return RuntimeReport{}, err
	}
	r.CapabilitiesJSON, _, err = normalizeJSONObject(r.CapabilitiesJSON, MaxRuntimeJSONBytes, false)
	if err != nil {
		return RuntimeReport{}, err
	}
	return r, nil
}

// Validate checks a RuntimeReport.
func (r RuntimeReport) Validate() error {
	_, err := r.Normalize()
	return err
}

// Runtime is one registered external Harness instance on a paired device.
type Runtime struct {
	RuntimeID                string         `json:"runtime_id"`
	Device                   string         `json:"device"`
	Driver                   string         `json:"driver"`
	DisplayName              string         `json:"display_name"`
	ConfigJSON               map[string]any `json:"config_json"`
	CapabilitiesJSON         map[string]any `json:"capabilities_json"`
	OrchestratorDisableLevel string         `json:"orchestrator_disable_level"`
	Status                   string         `json:"status"`
	LastSeenAt               time.Time      `json:"last_seen_at"`
	CreatedAt                time.Time      `json:"created_at"`
	UpdatedAt                time.Time      `json:"updated_at"`
}

// Validate checks one stored Runtime view.
func (r Runtime) Validate() error {
	if !ValidRuntimeID(r.RuntimeID) || !ValidRequestKey(r.Device) || !ValidRuntimeDriver(r.Driver) ||
		!validBoundedDisplayName(r.DisplayName, 128) || !ValidRuntimeOrchestratorLevel(r.OrchestratorDisableLevel) ||
		!ValidRuntimeStatus(r.Status) || r.LastSeenAt.IsZero() || r.CreatedAt.IsZero() || r.UpdatedAt.IsZero() {
		return Invalid
	}
	if _, _, err := normalizeJSONObject(r.ConfigJSON, MaxRuntimeJSONBytes, true); err != nil {
		return Invalid
	}
	if _, _, err := normalizeJSONObject(r.CapabilitiesJSON, MaxRuntimeJSONBytes, false); err != nil {
		return Invalid
	}
	return nil
}

// SkillWrite is the strict PUT /v2/skills/{skill_id} request body.
type SkillWrite struct {
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	SkillMD     string            `json:"skill_md"`
	FilesJSON   map[string]string `json:"files_json,omitempty"`
}

func validSkillText(value string, maxRunes int, allowEmpty bool) bool {
	if !utf8.ValidString(value) || strings.IndexByte(value, 0) >= 0 {
		return false
	}
	if utf8.RuneCountInString(value) > maxRunes {
		return false
	}
	if !allowEmpty && strings.TrimSpace(value) == "" {
		return false
	}
	return true
}

func validSkillFilePath(path string) bool {
	if path == "" || len(path) > 256 || !utf8.ValidString(path) ||
		strings.IndexByte(path, 0) >= 0 || strings.Contains(path, "..") || strings.ContainsAny(path, "\\:") ||
		strings.HasPrefix(path, "/") {
		return false
	}
	if strings.IndexFunc(path, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// Validate checks the bounds and attachment paths of a Skill write.
func (w SkillWrite) Validate() error {
	normalized, _, err := w.Normalize()
	if err != nil {
		return err
	}
	if normalized.Name == "" {
		return Invalid
	}
	return nil
}

// Normalize validates a Skill write, canonicalizes its attachment object and
// computes its deterministic content_sha256.
func (w SkillWrite) Normalize() (SkillWrite, string, error) {
	if !validSkillText(w.Name, 128, false) || strings.ContainsFunc(w.Name, unicode.IsControl) ||
		!validSkillText(w.Description, 500, true) ||
		len(w.SkillMD) < 1 || len(w.SkillMD) > MaxSkillMDBytes || !utf8.ValidString(w.SkillMD) ||
		strings.IndexByte(w.SkillMD, 0) >= 0 {
		return SkillWrite{}, "", Invalid
	}
	files := make(map[string]string, len(w.FilesJSON))
	for path, content := range w.FilesJSON {
		if !validSkillFilePath(path) || !utf8.ValidString(content) || strings.IndexByte(content, 0) >= 0 {
			return SkillWrite{}, "", Invalid
		}
		files[path] = content
	}
	rawFiles, err := json.Marshal(files)
	if err != nil || len(rawFiles) > MaxSkillFilesJSONBytes {
		return SkillWrite{}, "", Invalid
	}
	w.FilesJSON = files
	return w, SkillContentSHA256(w.Name, w.Description, w.SkillMD, files), nil
}

// SkillContentSHA256 hashes the canonical Skill content.
func SkillContentSHA256(name, description, skillMD string, files map[string]string) string {
	if files == nil {
		files = map[string]string{}
	}
	payload := struct {
		Name        string            `json:"name"`
		Description string            `json:"description"`
		SkillMD     string            `json:"skill_md"`
		FilesJSON   map[string]string `json:"files_json"`
	}{Name: name, Description: description, SkillMD: skillMD, FilesJSON: files}
	raw, _ := json.Marshal(payload)
	return Hash(raw)
}

// Skill is one stored reusable SKILL.md package.
type Skill struct {
	SkillID       string            `json:"skill_id"`
	Name          string            `json:"name"`
	Description   string            `json:"description"`
	SkillMD       string            `json:"skill_md"`
	FilesJSON     map[string]string `json:"files_json"`
	ContentSHA256 string            `json:"content_sha256"`
	Revision      int               `json:"revision"`
	CreatedBy     string            `json:"created_by"`
	CreatedAt     time.Time         `json:"created_at"`
	UpdatedAt     time.Time         `json:"updated_at"`
}

// Validate checks one stored Skill view and its content digest.
func (s Skill) Validate() error {
	if !ValidSkillID(s.SkillID) || !validSkillText(s.Name, 128, false) ||
		strings.ContainsFunc(s.Name, unicode.IsControl) ||
		!validSkillText(s.Description, 500, true) || len(s.SkillMD) < 1 || len(s.SkillMD) > MaxSkillMDBytes ||
		!utf8.ValidString(s.SkillMD) || strings.IndexByte(s.SkillMD, 0) >= 0 || s.Revision < 1 ||
		s.CreatedBy != "owner" || s.CreatedAt.IsZero() || s.UpdatedAt.IsZero() || !ValidDigest(s.ContentSHA256) {
		return Invalid
	}
	files := make(map[string]string, len(s.FilesJSON))
	for path, content := range s.FilesJSON {
		if !validSkillFilePath(path) || !utf8.ValidString(content) || strings.IndexByte(content, 0) >= 0 {
			return Invalid
		}
		files[path] = content
	}
	rawFiles, err := json.Marshal(files)
	if err != nil || len(rawFiles) > MaxSkillFilesJSONBytes {
		return Invalid
	}
	if SkillContentSHA256(s.Name, s.Description, s.SkillMD, files) != s.ContentSHA256 {
		return Invalid
	}
	return nil
}

// AgentWrite is the strict PUT /v2/agents/{agent_id} request body. Nil boolean
// pointers receive the schema defaults; skills preserves mount order.
type AgentWrite struct {
	DisplayName               string   `json:"display_name"`
	Scope                     string   `json:"scope,omitempty"`
	ProjectID                 string   `json:"project_id,omitempty"`
	RuntimeID                 string   `json:"runtime_id"`
	Model                     string   `json:"model"`
	ReasoningEffort           string   `json:"reasoning_effort,omitempty"`
	SystemPrompt              string   `json:"system_prompt,omitempty"`
	DisableNativeOrchestrator *bool    `json:"disable_native_orchestrator,omitempty"`
	AllowDispatchSubissues    bool     `json:"allow_dispatch_subissues,omitempty"`
	ReadOnly                  bool     `json:"read_only,omitempty"`
	SessionPolicy             string   `json:"session_policy,omitempty"`
	Enabled                   *bool    `json:"enabled,omitempty"`
	Skills                    []string `json:"skills,omitempty"`
	SkillIDs                  []string `json:"skill_ids,omitempty"`
}

// Bool returns a pointer for AgentWrite flag fields.
func Bool(value bool) *bool { return &value }

// AgentNormalized is a validated AgentWrite with defaults applied.
type AgentNormalized struct {
	DisplayName               string
	Scope                     string
	ProjectID                 string
	RuntimeID                 string
	Model                     string
	ReasoningEffort           string
	SystemPrompt              string
	DisableNativeOrchestrator bool
	AllowDispatchSubissues    bool
	ReadOnly                  bool
	SessionPolicy             string
	Enabled                   bool
	Skills                    []string
}

// Normalize validates an Agent write and applies schema defaults.
func (w AgentWrite) Normalize() (AgentNormalized, error) {
	out := AgentNormalized{DisplayName: w.DisplayName, Scope: w.Scope, ProjectID: w.ProjectID,
		RuntimeID: w.RuntimeID, Model: w.Model, ReasoningEffort: w.ReasoningEffort,
		SystemPrompt: w.SystemPrompt, AllowDispatchSubissues: w.AllowDispatchSubissues, ReadOnly: w.ReadOnly,
		SessionPolicy: w.SessionPolicy}
	if !validBoundedDisplayName(out.DisplayName, 128) || !ValidRuntimeID(out.RuntimeID) ||
		!validBoundedDisplayName(out.Model, 128) || !utf8.ValidString(out.SystemPrompt) ||
		strings.IndexByte(out.SystemPrompt, 0) >= 0 || len(out.SystemPrompt) > MaxAgentSystemPromptBytes {
		return AgentNormalized{}, Invalid
	}
	if out.Scope == "" {
		out.Scope = "project"
	}
	if out.Scope != "project" && out.Scope != "global" {
		return AgentNormalized{}, Invalid
	}
	if out.ProjectID != "" && !ValidProjectID(out.ProjectID) {
		return AgentNormalized{}, Invalid
	}
	if out.Scope == "global" && out.ProjectID != "" {
		return AgentNormalized{}, Invalid
	}
	if out.ReasoningEffort != "" && !ValidReasoningEffort(out.ReasoningEffort) {
		return AgentNormalized{}, Invalid
	}
	if out.SessionPolicy == "" {
		out.SessionPolicy = "per_issue_warm"
	}
	if !ValidSessionPolicy(out.SessionPolicy) || (out.ReadOnly && out.AllowDispatchSubissues) {
		return AgentNormalized{}, Invalid
	}
	out.DisableNativeOrchestrator = true
	if w.DisableNativeOrchestrator != nil {
		out.DisableNativeOrchestrator = *w.DisableNativeOrchestrator
	}
	out.Enabled = true
	if w.Enabled != nil {
		out.Enabled = *w.Enabled
	}
	if len(w.Skills) > 0 && len(w.SkillIDs) > 0 {
		return AgentNormalized{}, Invalid
	}
	skills := w.Skills
	if len(skills) == 0 {
		skills = w.SkillIDs
	}
	if len(skills) > 64 {
		return AgentNormalized{}, Invalid
	}
	seen := make(map[string]bool, len(skills))
	out.Skills = make([]string, 0, len(skills))
	for _, skillID := range skills {
		if !ValidSkillID(skillID) || seen[skillID] {
			return AgentNormalized{}, Invalid
		}
		seen[skillID] = true
		out.Skills = append(out.Skills, skillID)
	}
	return out, nil
}

// Validate checks an AgentWrite.
func (w AgentWrite) Validate() error {
	_, err := w.Normalize()
	return err
}

// AgentSkillSummary is the bounded Skill summary attached to an Agent view.
type AgentSkillSummary struct {
	SkillID       string `json:"skill_id"`
	Position      int    `json:"position"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	ContentSHA256 string `json:"content_sha256"`
	Revision      int    `json:"revision"`
}

// Agent is one stored named worker with its runtime projection and skills.
type Agent struct {
	AgentID                   string              `json:"agent_id"`
	DisplayName               string              `json:"display_name"`
	Scope                     string              `json:"scope"`
	ProjectID                 string              `json:"project_id,omitempty"`
	RuntimeID                 string              `json:"runtime_id"`
	RuntimeStatus             string              `json:"runtime_status"`
	Model                     string              `json:"model"`
	ReasoningEffort           string              `json:"reasoning_effort,omitempty"`
	SystemPrompt              string              `json:"system_prompt"`
	DisableNativeOrchestrator bool                `json:"disable_native_orchestrator"`
	AllowDispatchSubissues    bool                `json:"allow_dispatch_subissues"`
	ReadOnly                  bool                `json:"read_only"`
	SessionPolicy             string              `json:"session_policy"`
	ConfigSHA256              string              `json:"config_sha256"`
	Enabled                   bool                `json:"enabled"`
	CreatedBy                 string              `json:"created_by"`
	CreatedAt                 time.Time           `json:"created_at"`
	UpdatedAt                 time.Time           `json:"updated_at"`
	Skills                    []AgentSkillSummary `json:"skills"`
}

// Validate checks one stored Agent view.
func (a Agent) Validate() error {
	if !ValidAgentID(a.AgentID) || !validBoundedDisplayName(a.DisplayName, 128) ||
		(a.Scope != "project" && a.Scope != "global") || (a.ProjectID != "" && !ValidProjectID(a.ProjectID)) ||
		(a.Scope == "global" && a.ProjectID != "") || !ValidRuntimeID(a.RuntimeID) ||
		!ValidRuntimeStatus(a.RuntimeStatus) || !validBoundedDisplayName(a.Model, 128) ||
		(a.ReasoningEffort != "" && !ValidReasoningEffort(a.ReasoningEffort)) ||
		!utf8.ValidString(a.SystemPrompt) || strings.IndexByte(a.SystemPrompt, 0) >= 0 ||
		len(a.SystemPrompt) > MaxAgentSystemPromptBytes || !ValidSessionPolicy(a.SessionPolicy) ||
		(a.ReadOnly && a.AllowDispatchSubissues) || !ValidDigest(a.ConfigSHA256) ||
		a.CreatedBy != "owner" || a.CreatedAt.IsZero() || a.UpdatedAt.IsZero() || a.Skills == nil {
		return Invalid
	}
	seen := make(map[string]bool, len(a.Skills))
	for i, skill := range a.Skills {
		if !ValidSkillID(skill.SkillID) || skill.Position != i || !validSkillText(skill.Name, 128, false) ||
			!validSkillText(skill.Description, 500, true) || !ValidDigest(skill.ContentSHA256) ||
			skill.Revision < 1 || seen[skill.SkillID] {
			return Invalid
		}
		seen[skill.SkillID] = true
	}
	return nil
}

// AgentSkillFingerprint is the ordered Skill contribution to Agent config_sha256.
type AgentSkillFingerprint struct {
	SkillID       string `json:"skill_id"`
	ContentSHA256 string `json:"content_sha256"`
}

// AgentConfigInput is the canonical fingerprint input for an Agent.
type AgentConfigInput struct {
	RuntimeID                 string
	Model                     string
	ReasoningEffort           string
	SystemPrompt              string
	DisableNativeOrchestrator bool
	AllowDispatchSubissues    bool
	ReadOnly                  bool
	SessionPolicy             string
	Skills                    []AgentSkillFingerprint
}

// AgentConfigSHA256 computes the configurable Agent fingerprint. Skills must
// already be ordered by mount position.
func AgentConfigSHA256(in AgentConfigInput) string {
	skills := in.Skills
	if skills == nil {
		skills = []AgentSkillFingerprint{}
	}
	payload := struct {
		RuntimeID                 string                  `json:"runtime_id"`
		Model                     string                  `json:"model"`
		ReasoningEffort           string                  `json:"reasoning_effort"`
		SystemPrompt              string                  `json:"system_prompt"`
		DisableNativeOrchestrator bool                    `json:"disable_native_orchestrator"`
		AllowDispatchSubissues    bool                    `json:"allow_dispatch_subissues"`
		ReadOnly                  bool                    `json:"read_only"`
		SessionPolicy             string                  `json:"session_policy"`
		Skills                    []AgentSkillFingerprint `json:"skills"`
	}{in.RuntimeID, in.Model, in.ReasoningEffort, in.SystemPrompt, in.DisableNativeOrchestrator,
		in.AllowDispatchSubissues, in.ReadOnly, in.SessionPolicy, skills}
	raw, _ := json.Marshal(payload)
	return Hash(raw)
}

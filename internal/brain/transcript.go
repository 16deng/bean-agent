package brain

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// MaxTranscriptBytes bounds the raw transcript read from disk.
	MaxTranscriptBytes = 8 << 20
	// MaxTranscriptEntryBytes bounds a single turn included in the prompt.
	MaxTranscriptEntryBytes = 2048
	// MinTranscriptTurns is the minimum structured turn count for extraction
	// when the working tree is clean.
	MinTranscriptTurns = 3
)

// TranscriptTurn is one parsed user/assistant turn from a native CLI JSONL.
type TranscriptTurn struct {
	Role string
	Text string
}

// FindTranscript locates the newest native structured JSONL session log for a
// CLI runtime. It never reads PTY bytes or shell history.
func FindTranscript(runtime, repoDir, homeDir string) string {
	runtime = strings.ToLower(strings.TrimSpace(runtime))
	if homeDir == "" {
		if h, err := os.UserHomeDir(); err == nil {
			homeDir = h
		}
	}
	if homeDir == "" {
		return ""
	}
	switch runtime {
	case "claude":
		abs, err := filepath.Abs(repoDir)
		if err != nil {
			return ""
		}
		encoded := encodeClaudeProjectPath(abs)
		dir := filepath.Join(homeDir, ".claude", "projects", encoded)
		return newestJSONLInDir(dir)
	case "codex":
		return newestJSONLInDir(filepath.Join(homeDir, ".codex", "sessions"))
	}
	return ""
}

func encodeClaudeProjectPath(absPath string) string {
	slash := filepath.ToSlash(absPath)
	var b strings.Builder
	for _, r := range slash {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

func newestJSONLInDir(dir string) string {
	type candidate struct {
		path string
		mod  int64
	}
	var found []candidate
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil {
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil || !info.Mode().IsRegular() {
			return nil
		}
		found = append(found, candidate{path: p, mod: info.ModTime().UnixNano()})
		return nil
	})
	if len(found) == 0 {
		return ""
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].mod != found[j].mod {
			return found[i].mod > found[j].mod
		}
		return found[i].path > found[j].path
	})
	return found[0].path
}

// ParseTranscript parses structured JSONL turns from Claude Code / Codex
// session logs. Unparseable lines are ignored; an empty result means the log
// is not a recognized structured transcript.
func ParseTranscript(data []byte) []TranscriptTurn {
	var turns []TranscriptTurn
	for _, rawLine := range bytes.Split(data, []byte{'\n'}) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(line, &obj); err != nil {
			continue
		}
		if turn, ok := turnFromObject(obj); ok {
			turns = append(turns, turn)
		}
	}
	return turns
}

func turnFromObject(obj map[string]any) (TranscriptTurn, bool) {
	// Claude Code: {"type":"user"|"assistant","message":{"role":..,"content":...}}
	if typ, _ := obj["type"].(string); typ == "user" || typ == "assistant" {
		text := ""
		if msg, ok := obj["message"].(map[string]any); ok {
			text = messageText(msg)
		}
		if text == "" {
			text = contentText(obj["content"])
		}
		if strings.TrimSpace(text) != "" {
			return TranscriptTurn{Role: typ, Text: text}, true
		}
	}
	// Codex: {"type":"response_item","payload":{"role":"user"|"assistant",...}}
	if payload, ok := obj["payload"].(map[string]any); ok {
		role := ""
		if ptype, _ := payload["type"].(string); ptype == "user_message" {
			role = "user"
		} else if ptype == "agent_message" {
			role = "assistant"
		} else if r, _ := payload["role"].(string); r == "user" || r == "assistant" {
			if ptype == "" || ptype == "message" {
				role = r
			}
		}
		if role != "" {
			text := messageText(payload)
			if text == "" {
				if m, ok := payload["message"].(string); ok {
					text = m
				}
			}
			if text == "" {
				text = contentText(payload["content"])
			}
			if strings.TrimSpace(text) != "" {
				return TranscriptTurn{Role: role, Text: text}, true
			}
		}
	}
	// Generic {"role":"user"|"assistant","content":...}
	if role, _ := obj["role"].(string); role == "user" || role == "assistant" {
		text := messageText(obj)
		if text == "" {
			text = contentText(obj["content"])
		}
		if strings.TrimSpace(text) != "" {
			return TranscriptTurn{Role: role, Text: text}, true
		}
	}
	return TranscriptTurn{}, false
}

func messageText(msg map[string]any) string {
	if s, ok := msg["content"].(string); ok {
		return s
	}
	if s := contentText(msg["content"]); s != "" {
		return s
	}
	if s, ok := msg["text"].(string); ok {
		return s
	}
	return ""
}

func contentText(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case []any:
		var parts []string
		for _, entry := range val {
			m, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := m["type"].(string); t == "text" || t == "input_text" || t == "output_text" {
				if s, _ := m["text"].(string); s != "" {
					parts = append(parts, s)
				}
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		if s, ok := val["text"].(string); ok {
			return s
		}
	}
	return ""
}

// FormatTranscriptTurns renders the most recent key turns within maxBytes.
func FormatTranscriptTurns(turns []TranscriptTurn, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = 12 << 10
	}
	var blocks []string
	total := 0
	for i := len(turns) - 1; i >= 0; i-- {
		t := turns[i]
		text := strings.TrimSpace(t.Text)
		if text == "" {
			continue
		}
		if len(text) > MaxTranscriptEntryBytes {
			text = truncateUTF8(text, MaxTranscriptEntryBytes) + "…"
		}
		block := t.Role + ": " + text
		if total+len(block)+1 > maxBytes && len(blocks) > 0 {
			break
		}
		blocks = append(blocks, block)
		total += len(block) + 1
	}
	// Reverse back to chronological order.
	for i, j := 0, len(blocks)-1; i < j; i, j = i+1, j-1 {
		blocks[i], blocks[j] = blocks[j], blocks[i]
	}
	return strings.Join(blocks, "\n")
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	// Do not split a multi-byte UTF-8 rune.
	cut := maxBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}

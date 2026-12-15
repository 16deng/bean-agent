package codex

import (
	"encoding/json"
	"io"
	"time"
	"unicode/utf8"
)

// TurnMetrics contains transport and App Server measurements for one attempted
// turn. The request byte count includes the JSONL newline when written and any
// partial write accepted by the transport. The text count is the UTF-8 size of
// the input before JSON escaping. Thread counts are complete RPC writes on this
// connection.
type TurnMetrics struct {
	TurnStartRequestBytes int64
	InputTextBytes        int
	ThreadStarts          int
	ThreadResumes         int

	// TimeToFirstAgentDelta measures from the first transport write for
	// turn/start to receipt of the first matching nonempty agent delta.
	// It is nil when a positive latency could not be observed.
	TimeToFirstAgentDelta *time.Duration
	// TokenUsage is the latest valid matching snapshot received before completion.
	TokenUsage *TokenUsageSnapshot
}

// TokenUsageSnapshot preserves the App Server's last and total usage counters.
type TokenUsageSnapshot struct {
	Last, Total        TokenCounts
	ModelContextWindow *int64
}

// TokenCounts is a reported breakdown. CacheWriteInputTokens is nil when omitted.
type TokenCounts struct {
	TotalTokens           int64
	InputTokens           int64
	CachedInputTokens     int64
	CacheWriteInputTokens *int64
	OutputTokens          int64
	ReasoningOutputTokens int64
}

type sessionMetrics struct {
	writer        io.Writer
	observe       func(TurnMetrics)
	turnStart     *turnMeasurement
	threadStarts  int
	threadResumes int
}

func (s *Session) setEncoder(w io.Writer, observe func(TurnMetrics)) {
	s.metrics = nil
	if observe != nil {
		s.metrics = &sessionMetrics{writer: w, observe: observe}
		w = s.metrics
	}
	s.enc = json.NewEncoder(w)
}

func (s *sessionMetrics) Write(p []byte) (int, error) {
	measurement := s.turnStart
	if measurement != nil && measurement.started.IsZero() {
		measurement.started = time.Now()
	}
	n, err := s.writer.Write(p)
	if measurement != nil {
		measurement.report.TurnStartRequestBytes += int64(n)
	}
	return n, err
}

func (s *sessionMetrics) finishRequest(method string, sent bool) {
	s.turnStart = nil
	if !sent {
		return
	}
	switch method {
	case "thread/start":
		s.threadStarts++
	case "thread/resume":
		s.threadResumes++
	}
}

type turnMeasurement struct {
	started time.Time
	report  TurnMetrics
}

func (s *sessionMetrics) beginTurn(text string) *turnMeasurement {
	if s == nil {
		return nil
	}
	textBytes := len(text)
	if !utf8.ValidString(text) {
		// JSON encodes each invalid UTF-8 byte as a replacement rune.
		textBytes = 0
		for _, r := range text {
			textBytes += utf8.RuneLen(r)
		}
	}
	s.turnStart = &turnMeasurement{
		report: TurnMetrics{InputTextBytes: textBytes, ThreadStarts: s.threadStarts, ThreadResumes: s.threadResumes},
	}
	return s.turnStart
}

func (m *turnMeasurement) firstDelta(p packet) {
	if m.report.TimeToFirstAgentDelta != nil || m.started.IsZero() || !p.readAt.After(m.started) || !utf8.Valid(p.Params) {
		return
	}
	elapsed := p.readAt.Sub(m.started)
	m.report.TimeToFirstAgentDelta = &elapsed
}

func (m *turnMeasurement) recordTokenUsage(params json.RawMessage, threadID, turnID string) {
	var notification struct {
		ThreadID, TurnID string
		TokenUsage       struct {
			Last, Total        wireTokenCounts
			ModelContextWindow *int64
		}
	}
	if !utf8.Valid(params) || json.Unmarshal(params, &notification) != nil ||
		notification.ThreadID != threadID || notification.TurnID != turnID {
		return
	}
	usage := notification.TokenUsage
	last, validLast := usage.Last.counts()
	total, validTotal := usage.Total.counts()
	if !validLast || !validTotal || usage.ModelContextWindow != nil && *usage.ModelContextWindow < 0 {
		return
	}
	m.report.TokenUsage = &TokenUsageSnapshot{Last: last, Total: total, ModelContextWindow: usage.ModelContextWindow}
}

type wireTokenCounts struct {
	TotalTokens           *int64
	InputTokens           *int64
	CachedInputTokens     *int64
	CacheWriteInputTokens json.RawMessage
	OutputTokens          *int64
	ReasoningOutputTokens *int64
}

func (w wireTokenCounts) counts() (TokenCounts, bool) {
	for _, n := range []*int64{w.TotalTokens, w.InputTokens, w.CachedInputTokens, w.OutputTokens, w.ReasoningOutputTokens} {
		if n == nil || *n < 0 {
			return TokenCounts{}, false
		}
	}
	var cacheWrite *int64
	if len(w.CacheWriteInputTokens) > 0 &&
		(json.Unmarshal(w.CacheWriteInputTokens, &cacheWrite) != nil || cacheWrite == nil || *cacheWrite < 0) {
		return TokenCounts{}, false
	}
	return TokenCounts{
		TotalTokens: *w.TotalTokens, InputTokens: *w.InputTokens, CachedInputTokens: *w.CachedInputTokens,
		CacheWriteInputTokens: cacheWrite, OutputTokens: *w.OutputTokens, ReasoningOutputTokens: *w.ReasoningOutputTokens,
	}, true
}

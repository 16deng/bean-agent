package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

type turnWire struct {
	bytes.Buffer
	afterWrite func()
}

func (w *turnWire) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	if after := w.afterWrite; after != nil {
		w.afterWrite = nil
		after()
	}
	return n, err
}

func turnUsagePacket(thread, turn, last, total string) packet {
	return packet{Method: "thread/tokenUsage/updated", Params: json.RawMessage(fmt.Sprintf(
		`{"threadId":%q,"turnId":%q,"tokenUsage":{"last":%s,"total":%s,"modelContextWindow":8192}}`, thread, turn, last, total))}
}

func TestTurnMetricsMeasureWireAndMatchedEvents(t *testing.T) {
	var wire turnWire
	var reports []TurnMetrics
	s := &Session{ID: "thread", rx: make(chan packet, 32)}
	s.setEncoder(&wire, func(m TurnMetrics) { reports = append(reports, m) })

	for n, method := range []string{"thread/start", "thread/resume", "thread/resume"} {
		s.rx <- packet{ID: json.RawMessage(fmt.Sprint(n + 1)), Result: json.RawMessage(`{}`)}
		if _, err := s.call(t.Context(), method, nil); err != nil {
			t.Fatal(err)
		}
	}
	beforeWire := wire.Len()
	const early = `{"totalTokens":11,"inputTokens":9,"cachedInputTokens":1,"outputTokens":2,"reasoningOutputTokens":0}`
	const last = `{"totalTokens":20,"inputTokens":13,"cachedInputTokens":6,"cacheWriteInputTokens":2,"outputTokens":7,"reasoningOutputTokens":3}`
	const total = `{"totalTokens":371,"inputTokens":301,"cachedInputTokens":170,"outputTokens":70,"reasoningOutputTokens":14}`
	var before, writtenAt, firstAt time.Time
	wire.afterWrite = func() {
		writtenAt = time.Now()
		firstAt = writtenAt.Add(5 * time.Second)
		const agentDelta = "item/agentMessage/delta"
		for _, params := range []string{
			`{"threadId":"other","turnId":"turn","itemId":"message","delta":"foreign"}`,
			`{"threadId":"thread","turnId":"other","itemId":"message","delta":"foreign"}`,
			`{"threadId":"thread","turnId":"turn","delta":"missing item"}`,
			`{"threadId":"thread","turnId":"turn","itemId":"message","delta":""}`,
			`{"threadId":"thread","turnId":"turn","itemId":"message","delta":1}`,
		} {
			s.rx <- packet{Method: agentDelta, Params: json.RawMessage(params), readAt: writtenAt.Add(time.Second)}
		}
		const delta = `{"threadId":"thread","turnId":"turn","itemId":"message","delta":"首段"}`
		// The first real delta arrives while call is still waiting for the turn ID.
		s.rx <- packet{Method: agentDelta, ID: json.RawMessage(`"server-request"`), Params: json.RawMessage(delta), readAt: writtenAt}
		s.rx <- packet{Method: agentDelta, Params: json.RawMessage(delta), readAt: before.Add(-time.Nanosecond)}
		s.rx <- packet{Method: agentDelta, Params: json.RawMessage(strings.Replace(delta, "首段", "\xff", 1)), readAt: writtenAt.Add(time.Second)}
		s.rx <- packet{Method: agentDelta, Params: json.RawMessage(delta), readAt: firstAt}
		s.rx <- turnUsagePacket("thread", "turn", early, early)
		s.rx <- packet{ID: json.RawMessage("4"), Result: json.RawMessage(`{"turn":{"id":"turn"}}`), readAt: firstAt.Add(time.Second)}
		s.rx <- packet{Method: agentDelta, Params: json.RawMessage(delta), readAt: firstAt.Add(2 * time.Second)}
		s.rx <- turnUsagePacket("thread", "turn", last, total)
		s.rx <- turnUsagePacket("thread", "turn", last, total)
		s.rx <- turnUsagePacket("other", "turn", early, early)
		s.rx <- turnUsagePacket("thread", "other", early, early)
		s.rx <- turnUsagePacket("thread", "", early, early)
		s.rx <- turnUsagePacket("thread", "turn", strings.Replace(early, `,"outputTokens":2`, "", 1), early)
		s.rx <- turnUsagePacket("thread", "turn", early, strings.Replace(early, `"inputTokens":9`, `"inputTokens":null`, 1))
		s.rx <- turnUsagePacket("thread", "turn", strings.Replace(early, `"cachedInputTokens":1`, `"cachedInputTokens":"1"`, 1), early)
		s.rx <- turnUsagePacket("thread", "turn", strings.Replace(early, `"outputTokens":2`, `"outputTokens":-2`, 1), early)
		s.rx <- turnUsagePacket("thread", "turn", strings.Replace(last, `"cacheWriteInputTokens":2`, `"cacheWriteInputTokens":null`, 1), early)
		request := turnUsagePacket("thread", "turn", early, early)
		request.ID = json.RawMessage(`"unexpected"`)
		s.rx <- request
		s.rx <- packet{Method: "item/completed", Params: json.RawMessage(`{"threadId":"thread","turnId":"turn","item":{"type":"agentMessage","text":"complete"}}`)}
		s.rx <- packet{Method: "turn/completed", Params: json.RawMessage(`{"threadId":"thread","turn":{"id":"turn","status":"completed"}}`)}
	}
	const input = "合 e\u0301 &\"\n\xff\xfe"
	before = time.Now()
	answer, err := s.Turn(t.Context(), input, nil)
	if err != nil || answer != "complete" || len(reports) != 1 {
		t.Fatalf("turn = %q, %v, reports = %d", answer, err, len(reports))
	}
	got := reports[0]
	request, after, ok := bytes.Cut(wire.Bytes()[beforeWire:], []byte{'\n'})
	if !ok || !bytes.Contains(after, []byte(`"id":"unexpected"`)) {
		t.Fatal("expected a turn request and the response to the unsupported server request")
	}
	var sent struct {
		Method string
		Params struct{ Input []struct{ Text string } }
	}
	if err := json.Unmarshal(request, &sent); err != nil || sent.Method != "turn/start" || len(sent.Params.Input) != 1 {
		t.Fatalf("expected a serialized text turn/start: %v", err)
	}
	if got.TurnStartRequestBytes != int64(len(request)+1) || got.InputTextBytes != len(sent.Params.Input[0].Text) ||
		got.ThreadStarts != 1 || got.ThreadResumes != 2 {
		t.Fatalf("transport metrics: %+v, want wire=%d, text=%d, 1 start, 2 resumes", got, len(request)+1, len(sent.Params.Input[0].Text))
	}
	if got.TimeToFirstAgentDelta == nil || *got.TimeToFirstAgentDelta < firstAt.Sub(writtenAt) || *got.TimeToFirstAgentDelta > firstAt.Sub(before) {
		t.Fatalf("first delta latency: %v, want elapsed time to the matching delta before acknowledgement", got.TimeToFirstAgentDelta)
	}
	usage := got.TokenUsage
	if usage == nil || usage.Last.TotalTokens != 20 || usage.Last.InputTokens != 13 || usage.Last.CachedInputTokens != 6 ||
		usage.Last.CacheWriteInputTokens == nil || *usage.Last.CacheWriteInputTokens != 2 || usage.Last.OutputTokens != 7 ||
		usage.Last.ReasoningOutputTokens != 3 || usage.Total.TotalTokens != 371 || usage.Total.CachedInputTokens != 170 ||
		usage.Total.CacheWriteInputTokens != nil || usage.ModelContextWindow == nil || *usage.ModelContextWindow != 8192 {
		t.Fatalf("expected the last valid usage snapshot with separate last and total values: %+v", usage)
	}

	// The next turn has a final message but no matching delta or usage event.
	s.rx <- packet{ID: json.RawMessage("5"), Result: json.RawMessage(`{"turn":{"id":"next"}}`)}
	s.rx <- turnUsagePacket("thread", "turn", last, total)
	s.rx <- packet{Method: "item/completed", Params: json.RawMessage(`{"threadId":"thread","turnId":"next","item":{"type":"agentMessage","text":"next answer"}}`)}
	s.rx <- packet{Method: "turn/completed", Params: json.RawMessage(`{"threadId":"thread","turn":{"id":"next","status":"completed"}}`)}
	answer, err = s.TurnWithUpdates(t.Context(), "", nil, nil)
	if err != nil || answer != "next answer" || len(reports) != 2 {
		t.Fatalf("next turn = %q, %v, reports = %d", answer, err, len(reports))
	}
	if got := reports[1]; got.TimeToFirstAgentDelta != nil || got.TokenUsage != nil || got.InputTextBytes != 0 ||
		got.TurnStartRequestBytes <= 0 || got.ThreadStarts != 1 || got.ThreadResumes != 2 {
		t.Fatalf("next turn should report its own request and leave absent events unset: %+v", got)
	}
}

type truncatedTurnWriter struct{}

func (truncatedTurnWriter) Write([]byte) (int, error) { return 7, io.ErrShortWrite }

func TestTurnMetricsReportOnlyBytesWrittenOnTransportFailure(t *testing.T) {
	var reports []TurnMetrics
	s := &Session{ID: "thread"}
	s.setEncoder(truncatedTurnWriter{}, func(m TurnMetrics) { reports = append(reports, m) })
	if _, err := s.Turn(t.Context(), "合", nil); !errors.Is(err, io.ErrShortWrite) || len(reports) != 1 {
		t.Fatalf("turn error = %v, reports = %d", err, len(reports))
	}
	if got := reports[0]; got.TurnStartRequestBytes != 7 || got.InputTextBytes != 3 || got.ThreadStarts != 0 ||
		got.ThreadResumes != 0 || got.TimeToFirstAgentDelta != nil || got.TokenUsage != nil {
		t.Fatalf("failed write should report its actual byte count with absent events: %+v", got)
	}
}

type turnRequestMarshaler func() []byte

func (m turnRequestMarshaler) MarshalJSON() ([]byte, error) { return m(), nil }

func TestTurnMetricsStartAtTransportWrite(t *testing.T) {
	var wire turnWire
	s := &Session{ID: "thread", rx: make(chan packet, 3)}
	s.setEncoder(&wire, func(TurnMetrics) {})
	measurement := s.metrics.beginTurn("test")
	const method = "item/agentMessage/delta"
	params := json.RawMessage(`{"threadId":"thread","turnId":"turn","itemId":"message","delta":"text"}`)

	request := turnRequestMarshaler(func() []byte {
		if !measurement.started.IsZero() {
			t.Fatal("turn transport clock started during JSON serialization")
		}
		s.rx <- packet{Method: method, Params: params, readAt: time.Now()}
		return []byte(`{"threadId":"thread","input":[]}`)
	})
	wire.afterWrite = func() {
		if measurement.started.IsZero() {
			t.Fatal("turn transport clock had not started at the first write")
		}
		s.rx <- packet{Method: method, Params: params, readAt: time.Now().Add(time.Millisecond)}
		s.rx <- packet{ID: json.RawMessage("1"), Result: json.RawMessage(`{"turn":{"id":"turn"}}`)}
	}
	if _, err := s.call(t.Context(), "turn/start", request); err != nil {
		t.Fatal(err)
	}
	if measurement.started.IsZero() || measurement.report.TurnStartRequestBytes != int64(wire.Len()) {
		t.Fatal("expected a transport timestamp and the bytes accepted by the writer")
	}
	if len(s.pending) != 2 {
		t.Fatalf("pending deltas before acknowledgement: got %d, want 2", len(s.pending))
	}
	measurement.firstDelta(s.pending[0])
	measurement.firstDelta(packet{Method: method, Params: params, readAt: measurement.started})
	if measurement.report.TimeToFirstAgentDelta != nil {
		t.Fatal("a delta without a positive transport latency set the measurement")
	}
	measurement.firstDelta(s.pending[1])
	want := s.pending[1].readAt.Sub(measurement.started)
	if got := measurement.report.TimeToFirstAgentDelta; got == nil || *got != want || want <= 0 {
		t.Fatalf("pending delta after the write: got %v, want %v", got, want)
	}
}

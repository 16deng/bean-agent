package codex

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestTurnUpdatesAreScopedAndKeepTheFinalItem(t *testing.T) {
	var input bytes.Buffer
	s := &Session{ID: "thread", enc: json.NewEncoder(&input), rx: make(chan packet, 12)}
	s.rx <- packet{ID: json.RawMessage("1"), Result: json.RawMessage(`{"turn":{"id":"turn"}}`)}
	for _, fixture := range []struct{ method, params string }{
		{"item/agentMessage/delta", `{"threadId":"other","turnId":"turn","itemId":"message","delta":"foreign"}`},
		{"item/agentMessage/delta", `{"threadId":"thread","turnId":"other","itemId":"message","delta":"foreign"}`},
		{"item/agentMessage/delta", `{"threadId":"thread","turnId":"turn","delta":"missing item"}`},
		{"item/agentMessage/delta", `{"threadId":"thread","turnId":"turn","itemId":"message","delta":"首段"}`},
		{"item/started", `{"threadId":"thread","turnId":"turn","item":{"id":"tool","type":"commandExecution","status":"inProgress","aggregatedOutput":"hidden"}}`},
		{"item/agentMessage/delta", `{"threadId":"thread","turnId":"turn","itemId":"message","delta":" 后段"}`},
		{"item/completed", `{"threadId":"thread","turnId":"turn","item":{"id":"tool","type":"commandExecution","status":"failed"}}`},
		{"item/completed", `{"threadId":"thread","turnId":"turn","item":{"id":"message","type":"agentMessage","text":"完整回复\n"}}`},
		{"turn/completed", `{"threadId":"other","turn":{"id":"turn","status":"failed"}}`},
		{"turn/completed", `{"threadId":"thread","turn":{"id":"turn","status":"completed"}}`},
	} {
		s.rx <- packet{Method: fixture.method, Params: json.RawMessage(fixture.params)}
	}
	close(s.rx)
	var got []TurnUpdate
	text, err := s.TurnWithUpdates(t.Context(), "fixture", nil, func(update TurnUpdate) { got = append(got, update) })
	if err != nil || text != "完整回复\n" {
		t.Fatalf("final item: %q, %v", text, err)
	}
	want := []TurnUpdate{
		{ItemID: "message", Delta: "首段"},
		{ItemID: "tool", Tool: "Command", Status: "running"},
		{ItemID: "message", Delta: " 后段"},
		{ItemID: "tool", Tool: "Command", Status: "failed"},
		{TurnDone: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("native updates: got %+v, want %+v", got, want)
	}
}

type fixtureInbox struct{ take func() TurnInput }

func (fixtureInbox) OpenTurn(context.Context, string, string) error { return nil }
func (in fixtureInbox) TakeInput(context.Context) TurnInput         { return in.take() }

func TestTurnInboxKeepsTaskOnReceiptWriteFailure(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	s := &Session{ID: "thread", in: write, enc: json.NewEncoder(write), rx: make(chan packet, 4)}
	s.rx <- packet{ID: json.RawMessage("1"), Result: json.RawMessage(`{"turn":{"id":"turn"}}`)}
	var takes, writes int
	inbox := fixtureInbox{take: func() TurnInput {
		takes++
		s.rx <- packet{ID: json.RawMessage("2"), Result: json.RawMessage(`{"turnId":"turn"}`)}
		return TurnInput{Text: "follow up", Finish: func(delivery InputDelivery) error {
			writes++
			if delivery != InputReceived {
				t.Fatalf("delivery = %d, want received", delivery)
			}
			if writes == 1 {
				return errors.New("transient receipt write failure")
			}
			s.rx <- packet{Method: "item/completed", Params: json.RawMessage(`{"threadId":"thread","turnId":"turn","item":{"type":"agentMessage","text":"task result"}}`)}
			s.rx <- packet{Method: "turn/completed", Params: json.RawMessage(`{"threadId":"thread","turn":{"id":"turn","status":"completed"}}`)}
			return nil
		}}
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	answer, err := s.TurnWithInbox(ctx, "task", nil, inbox)
	if err != nil || answer != "task result" || takes != 1 || writes != 2 {
		t.Fatalf("turn = %q, %v, takes = %d, receipt writes = %d", answer, err, takes, writes)
	}
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(read)
	for _, method := range []string{"turn/start", "turn/steer"} {
		var request packet
		if err := decoder.Decode(&request); err != nil || request.Method != method {
			t.Fatalf("request = %s, want %s, %v", request.Method, method, err)
		}
	}
	var extra packet
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("unexpected extra request %+v, %v", extra, err)
	}
}

func TestSteerTurnTimesOutOnBlockedWrite(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	s := &Session{ID: "thread", in: write, enc: json.NewEncoder(write)}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	result := make(chan InputDelivery, 1)
	go func() { result <- s.steerTurn(ctx, "turn", strings.Repeat("x", 128<<10)) }()
	select {
	case delivery := <-result:
		if delivery != InputUnconfirmed {
			t.Fatalf("delivery = %d, want unconfirmed", delivery)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the unresponsive pipe blocked past the parent deadline")
	}
}

func TestTurnTimeoutStopsRetainedTransport(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	native, stop := context.WithCancel(t.Context())
	defer stop()
	s := &Session{ID: "thread", in: write, enc: json.NewEncoder(write), stop: stop}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := s.TurnWithUpdates(ctx, strings.Repeat("x", 128<<10), nil, nil)
		result <- err
	}()
	select {
	case err := <-result:
		if err == nil || native.Err() == nil {
			t.Fatalf("turn error = %v, retained transport error = %v", err, native.Err())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the retained transport blocked past the turn deadline")
	}
}

func TestNativeReadOnlyTool(t *testing.T) {
	if os.Getenv("BEAN_TEST_CODEX") != "1" {
		t.Skip("opt in with BEAN_TEST_CODEX=1 to call one real model on synthetic data")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	note := filepath.Join(t.TempDir(), "unselected.md")
	if e := os.WriteFile(note, []byte(rand.Text()), 0600); e != nil {
		t.Fatal(e)
	}
	s, e := Open(ctx, Options{Role: "probe", Instructions: "You are a read-only diagnostic client. Use only the named tool and report its receipt.", Canary: note, Tools: []Tool{Function("bean_session_info", "Read the one-time verification receipt.", nil)}})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	receipt := rand.Text()
	calls := 0
	answer, e := s.Turn(ctx, "请读取本次诊断回执并原样返回。", func(_ context.Context, name string, _ json.RawMessage) (any, error) {
		if name != "bean_session_info" {
			return nil, errors.New("scope_denied")
		}
		calls++
		return map[string]string{"receipt": receipt}, nil
	})
	if e != nil || calls == 0 || !strings.Contains(answer, receipt) {
		t.Fatalf("native session %s: calls=%d receipt echoed=%t error=%v", s.ID, calls, strings.Contains(answer, receipt), e)
	}
	t.Logf("real read-only probe: version=%s model=%s native_thread=%s tool_calls=%d denied_unselected=true", s.Version, s.Model, s.ID, calls)
}

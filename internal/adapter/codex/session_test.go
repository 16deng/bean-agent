package codex

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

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

//go:build linux || darwin

package outbox

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestRefusedReceiptKeepsCode(t *testing.T) {
	box, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	p, err := box.Save(Key{1, "trial"}, []byte("package ledger\n"))
	if err != nil {
		t.Fatal(err)
	}
	ok := fmt.Sprintf(`{"run_id":1,"attempt_id":"trial","sha256":"%s","status":"applied"}`, p.Hash)
	written := fmt.Sprintf(`{"run_id":1,"attempt_id":"trial","sha256":"%s","actual_path":"bean-deliveries/run-1/ledger/range.go"}`, p.Hash)
	for _, tc := range []struct {
		valid  bool
		status int
		file   string
	}{
		{false, 200, written}, {true, 202, written},
		{true, 200, strings.Replace(written, "{", `{"actual_path":"ledger/range.go",`, 1)},
		{true, 200, strings.Replace(written, "bean-deliveries/run-1/", "", 1)},
	} {
		var sent atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sent.Add(1)
			switch {
			case r.Method == "PUT" && r.URL.Path == "/v1/runs/1/attempts/trial/complete":
				if tc.valid {
					fmt.Fprint(w, ok)
				} else {
					fmt.Fprint(w, strings.Replace(ok, "trial", "old", 1))
				}
			case tc.valid && r.Method == "PUT" && r.URL.Path == "/v1/runs/1/attempts/trial/publish":
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.file)
			default:
				t.Error("unexpected request", r.Method, r.URL.Path)
			}
		}))
		_, err := box.Resend(t.Context(), client.Client{Addr: strings.TrimPrefix(srv.URL, "http://"), Token: "test"}, p.Key)
		srv.Close()
		v, readErr := box.Load(p.Key)
		want := int32(1)
		if tc.valid {
			want = 2
		}
		if err == nil || sent.Load() != want || readErr != nil || !bytes.Equal(v.Code, p.Code) {
			t.Fatalf("invalid receipt affected pending code: %v %v", err, readErr)
		}
	}
}

func TestWaitResendRefusesAnotherPendingVersion(t *testing.T) {
	dir := t.TempDir()
	box, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	k := Key{Run: 1, Attempt: "original"}
	if _, err = box.Save(k, []byte("package ledger\n")); err != nil {
		t.Fatal(err)
	}
	rel, _ := k.dir()
	changed := []byte("package ledger\n\nconst LocalChange = true\n")
	digest := domain.Hash(changed)
	var sent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if sent.Add(1) != 1 {
			t.Error("waiting retry sent a different candidate")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := os.WriteFile(filepath.Join(dir, rel, "candidate.go"), changed, 0600); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel, "sha256"), []byte(digest), 0600); err != nil {
			t.Error(err)
		}
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()

	_, err = box.WaitResend(t.Context(), client.Client{Addr: strings.TrimPrefix(srv.URL, "http://"), Token: "fixture"}, k)
	if !errors.Is(err, domain.Changed) || sent.Load() != 1 {
		t.Fatalf("expected changed-outbox refusal without retransmission: %v, sent %d", err, sent.Load())
	}
	pending, err := box.Load(k)
	if err != nil || !bytes.Equal(pending.Code, changed) {
		t.Fatal("changed local bytes were not retained")
	}
}

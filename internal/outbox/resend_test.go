//go:build linux || darwin

package outbox

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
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

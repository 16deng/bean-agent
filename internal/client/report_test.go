package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestReportCodingResult(t *testing.T) {
	code := []byte("package ledger\n")
	hash := domain.Hash(code)
	ok := fmt.Sprintf(`{"run_id":1,"attempt_id":"trial","sha256":"%s","status":"applied"}`, hash)
	for _, tc := range []struct {
		name, reply string
		status      int
		accepted    bool
	}{
		{"first", ok, 200, true}, {"again", strings.Replace(ok, "applied", "already_applied", 1), 200, true},
		{"wrong run", strings.Replace(ok, ":1,", ":2,", 1), 200, false},
		{"wrong attempt", strings.Replace(ok, "trial", "old", 1), 200, false},
		{"wrong hash", strings.Replace(ok, hash, domain.Hash(nil), 1), 200, false},
		{"signed", strings.Replace(ok, "applied", "accepted", 1), 200, false},
		{"duplicate", strings.Replace(ok, "{", `{"status":"applied",`, 1), 200, false},
		{"extra", strings.Replace(ok, "{", `{"other":true,`, 1), 200, false},
		{"incomplete", ok[:len(ok)-1], 200, false}, {"trailing", ok + "{}", 200, false},
		{"wrong HTTP status", ok, 201, false}, {"conflict", `{"error":"attempt_mismatch"}`, 409, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent.Add(1)
				var body struct {
					Candidate []byte
					SHA256    string
				}
				if r.Method != "PUT" || r.URL.Path != "/v1/runs/1/attempts/trial/complete" ||
					json.NewDecoder(r.Body).Decode(&body) != nil || !bytes.Equal(body.Candidate, code) || body.SHA256 != hash {
					t.Error("incorrect result submission")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.reply)
			}))
			defer s.Close()
			c := Client{Addr: strings.TrimPrefix(s.URL, "http://"), Token: "test"}
			r, e := c.Report(t.Context(), 1, "trial", hash, code)
			if (e == nil) != tc.accepted || errors.Is(e, ErrNoReply) || sent.Load() != 1 ||
				(tc.accepted && (r.Run != 1 || r.Attempt != "trial" || r.Hash != hash || !strings.Contains(tc.reply, r.State))) {
				t.Fatal(r, e, sent.Load())
			}
		})
	}
}

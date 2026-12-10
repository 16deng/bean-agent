package client

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestWriteReceiptRequiresExactFile(t *testing.T) {
	hash := domain.Hash([]byte("package ledger\n"))
	ok := fmt.Sprintf(`{"run_id":1,"attempt_id":"a","sha256":"%s","actual_path":"%s"}`, hash, domain.CodingFile(1))
	for _, tc := range []struct {
		status int
		body   string
	}{
		{202, ok}, {200, strings.Replace(ok, "{", `{"actual_path":"ledger/range.go",`, 1)},
		{200, strings.Replace(ok, domain.CodingFile(1), "ledger/range.go", 1)}, {200, ok + "{}"},
		{200, strings.Replace(ok, hash, domain.Hash(nil), 1)}, {200, strings.Replace(ok, `"a"`, `"b"`, 1)},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); fmt.Fprint(w, tc.body) }))
		c := Client{Addr: strings.TrimPrefix(s.URL, "http://"), Token: "test"}
		if _, err := c.PublishCode(t.Context(), 1, "a", hash); err == nil {
			t.Error("accepted uncertain write response", tc)
		}
		s.Close()
	}
}

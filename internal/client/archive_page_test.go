package client

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestArchivedVersions(t *testing.T) {
	digest := func(n int) string { return fmt.Sprintf("%064x", n) }
	after := digest(0)
	hashes := make([]string, domain.ArchivePageSize+1)
	for i := range hashes {
		hashes[i] = digest(i + 1)
	}
	full := hashes[:domain.ArchivePageSize]
	page := func(h []string, next string) domain.ArchivePage {
		return domain.ArchivePage{Run: 7, Attempt: "old", Hashes: h, Next: next}
	}
	body := func(p domain.ArchivePage) string {
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	continued := page(full, full[len(full)-1])
	terminal := page(full, "")
	empty := page([]string{}, "")
	short := body(page(hashes[:1], ""))
	for _, tc := range []struct {
		name, after, body string
		want              *domain.ArchivePage
	}{
		{"continued", after, body(continued), &continued},
		{"terminal full", after, body(terminal), &terminal},
		{"empty first page", "", body(empty), &empty},
		{"wrong run", after, strings.Replace(short, `"run_id":7`, `"run_id":8`, 1), nil},
		{"wrong attempt", after, strings.Replace(short, `"old"`, `"other"`, 1), nil},
		{"missing next", after, strings.Replace(short, `,"next_after":""`, "", 1), nil},
		{"extra field", after, `{"extra":0,` + short[1:], nil},
		{"duplicate field", after, `{"run_id":7,` + short[1:], nil},
		{"null next", after, strings.Replace(short, `"next_after":""`, `"next_after":null`, 1), nil},
		{"numeric next", after, strings.Replace(short, `"next_after":""`, `"next_after":0`, 1), nil},
		{"null hashes", after, body(page(nil, "")), nil},
		{"null hash", after, strings.Replace(short, `"`+hashes[0]+`"`, "null", 1), nil},
		{"not digest", after, body(page([]string{"bad"}, "")), nil},
		{"unsorted hashes", after, body(page([]string{hashes[1], hashes[0]}, "")), nil},
		{"duplicate hashes", after, body(page([]string{hashes[0], hashes[0]}, "")), nil},
		{"equal to cursor", after, body(page([]string{after}, "")), nil},
		{"before cursor", hashes[1], short, nil},
		{"overflow", after, body(page(hashes, "")), nil},
		{"short continuation", after, body(page(hashes[:1], hashes[0])), nil},
		{"wrong continuation", after, body(page(full, full[0])), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := "/v1/threads/ledger/deliveries/7/attempts/old/late"
			if tc.after != "" {
				path += "?after=" + tc.after
			}
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != path {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.RequestURI())
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer s.Close()
			c := Client{Addr: strings.TrimPrefix(s.URL, "http://"), Token: "test"}
			got, err := c.ArchivedVersions(t.Context(), 7, "old", tc.after)
			if tc.want == nil {
				if err != invalidReply || !reflect.DeepEqual(got, domain.ArchivePage{}) {
					t.Fatalf("got %+v, %v; want zero page and invalid reply", got, err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, *tc.want) {
				t.Fatalf("got %+v, %v; want %+v", got, err, *tc.want)
			}
		})
	}
}

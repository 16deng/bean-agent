package control

import (
	"net/http/httptest"
	"testing"
)

func TestParseBrainIfMatch(t *testing.T) {
	cases := []struct {
		values []string
		want   int
		ok     bool
	}{
		{[]string{"0"}, 0, true},
		{[]string{"3"}, 3, true},
		{[]string{`"3"`}, 3, true},
		{[]string{`W/"7"`}, 7, true},
		{[]string{" 12 "}, 12, true},
		{nil, 0, false},
		{[]string{""}, 0, false},
		{[]string{"-1"}, 0, false},
		{[]string{"+1"}, 0, false},
		{[]string{"01"}, 0, false},
		{[]string{"1", "2"}, 0, false},
		{[]string{"*"}, 0, false},
		{[]string{"1,2"}, 0, false},
		{[]string{`"1`}, 0, false},
		{[]string{"2147483648"}, 0, false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest("PUT", "/v2/projects/p/brain", nil)
		for _, v := range tc.values {
			req.Header.Add("If-Match", v)
		}
		got, err := parseBrainIfMatch(req)
		if tc.ok {
			if err != nil || got != tc.want {
				t.Fatalf("headers %v -> %d err=%v, want %d", tc.values, got, err, tc.want)
			}
		} else if err == nil {
			t.Fatalf("headers %v accepted as %d", tc.values, got)
		}
	}
}

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestDeliveryDiffLinePositions(t *testing.T) {
	for _, tc := range []struct {
		name, input, output string
		removed, added      []lineChange
	}{
		{"unchanged", "same\nsame\n", "same\nsame\n", []lineChange{}, []lineChange{}},
		{"blank line", "same\nsame\n", "same\n\nsame\n", []lineChange{}, []lineChange{{2, "\n"}}},
		{"final LF added", "head\nlast", "head\nlast\n", []lineChange{{2, "last"}}, []lineChange{{2, "last\n"}}},
		{"final LF removed", "head\nlast\n", "head\nlast", []lineChange{{2, "last\n"}}, []lineChange{{2, "last"}}},
		{"separate changes", "head\nold\nrepeat\nrepeat\nlast\n", "head\nrepeat\nnew\nrepeat\nlast",
			[]lineChange{{2, "old\n"}, {5, "last\n"}}, []lineChange{{3, "new\n"}, {5, "last"}}},
		{"tie among repeated lines", "same\nleft\nsame\nright\n", "same\nright\nsame\nleft\n",
			[]lineChange{{2, "left\n"}, {3, "same\n"}}, []lineChange{{3, "same\n"}, {4, "left\n"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			removed, added := lineChanges(tc.input, tc.output)
			if !reflect.DeepEqual(removed, tc.removed) || !reflect.DeepEqual(added, tc.added) {
				t.Fatalf("got removed=%#v added=%#v", removed, added)
			}
		})
	}
}

func TestDeliveryDiffManyLinesAtSizeLimit(t *testing.T) {
	removed, added := lineChanges(strings.Repeat("\n", domain.MaxReport), strings.Repeat("x\n", domain.MaxReport/2))
	if len(removed) != domain.MaxReport || len(added) != domain.MaxReport/2 {
		t.Fatalf("got %d removed and %d added", len(removed), len(added))
	}
	if removed[len(removed)-1] != (lineChange{domain.MaxReport, "\n"}) ||
		added[len(added)-1] != (lineChange{domain.MaxReport / 2, "x\n"}) {
		t.Fatal("wrong final line positions")
	}
}

func TestDeliveryDiffRejectsUnverifiedInspection(t *testing.T) {
	input, file := []byte("# original-only-canary\n"), []byte("# delivered\n")
	valid := domain.Inspection{
		Delivery: domain.Delivery{
			Thread: domain.Thread, Run: 7, Issue: 1, Revision: 1, RunState: "succeeded", IssueState: "awaiting_acceptance",
			WriteState: "written", ActualPath: domain.VersionFile(7), InputHash: domain.Hash(input), OutputHash: domain.Hash(file),
		},
		Spec:  domain.Spec{Path: domain.Report, Operation: domain.FirstLine, Acceptor: "main", Title: "delivered", Output: domain.VersionPath},
		Input: input, Candidate: file, File: file,
	}
	encode := func(changes func(*domain.Inspection)) []byte {
		t.Helper()
		v := valid
		changes(&v)
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	receipt := encode(func(*domain.Inspection) {})
	arrayInput := encode(func(v *domain.Inspection) {
		v.Input = []byte("x")
		v.InputHash = domain.Hash(v.Input)
	})
	arrayInput = bytes.Replace(arrayInput, []byte(`"input":"eA=="`), []byte(`"input":[120]`), 1)
	ambiguousSpec := bytes.Replace(receipt, []byte(`"spec":{`), []byte(`"spec":{"path":"other.md",`), 1)
	for _, tc := range []struct {
		name      string
		status    int
		body      []byte
		want      error
		truncated bool
	}{
		{name: "wrong ledger", body: encode(func(v *domain.Inspection) { v.Thread = "other" }), want: domain.BadArtifact},
		{name: "wrong run", body: encode(func(v *domain.Inspection) { v.Run = 8 }), want: domain.BadArtifact},
		{name: "wrong path", body: encode(func(v *domain.Inspection) { v.ActualPath = domain.VersionFile(8) }), want: domain.BadArtifact},
		{name: "candidate path", body: encode(func(v *domain.Inspection) { v.ActualPath = domain.CandidateFile(v.Run) }), want: domain.BadArtifact},
		{name: "not written", body: encode(func(v *domain.Inspection) { v.WriteState = "pending" }), want: domain.Pending},
		{name: "only candidate", body: encode(func(v *domain.Inspection) { v.File = nil }), want: domain.Pending},
		{name: "wrong input bytes", body: encode(func(v *domain.Inspection) { v.Input = file }), want: domain.BadArtifact},
		{name: "wrong actual bytes", body: encode(func(v *domain.Inspection) { v.File = input }), want: domain.BadArtifact},
		{name: "too big", body: encode(func(v *domain.Inspection) {
			v.Input = bytes.Repeat([]byte("x"), domain.MaxReport+1)
			v.InputHash = domain.Hash(v.Input)
		}), want: domain.BadArtifact},
		{name: "invalid UTF-8", body: encode(func(v *domain.Inspection) {
			v.File = []byte{0xff}
			v.OutputHash = domain.Hash(v.File)
		}), want: domain.BadArtifact},
		{name: "invalid JSON", body: []byte(`{"original-only-canary"`), want: domain.BadArtifact},
		{name: "wrong JSON type", body: []byte(`{"run_id":"original-only-canary"}`), want: domain.BadArtifact},
		{name: "non-base64 input", body: arrayInput, want: domain.BadArtifact},
		{name: "ambiguous run", body: append([]byte(`{"run_id":8,`), receipt[1:]...), want: domain.BadArtifact},
		{name: "ambiguous spec", body: ambiguousSpec, want: domain.BadArtifact},
		{name: "partial success status", status: http.StatusPartialContent, body: receipt, want: domain.BadArtifact},
		{name: "arbitrary server error", status: http.StatusBadGateway, body: []byte(`{"error":"original-only-canary"}`), want: domain.BadArtifact},
		{name: "incomplete body", body: receipt, want: client.ErrNoReply, truncated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const token = "test-diff-token"
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/threads/ledger/deliveries/7" || r.Header.Get("Authorization") != "Bearer "+token {
					t.Error("diff did not use the authenticated inspection route")
				}
				if tc.truncated {
					w.Header().Set("Content-Length", strconv.Itoa(len(tc.body)+1))
				}
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = w.Write(tc.body)
			}))
			defer s.Close()
			var stdout bytes.Buffer
			c := client.Client{Addr: s.Listener.Addr().String(), Token: token}
			if err := showDiff(t.Context(), c, 7, &stdout); err != tc.want || stdout.Len() != 0 {
				t.Fatalf("want %v and empty output, got err=%v and %d bytes", tc.want, err, stdout.Len())
			}
		})
	}
}

func deliveryDiffCommand(t *testing.T, addr, token, run string) ([]byte, string, error) {
	t.Helper()
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), prog, "diff", run)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + addr, "BEAN_TOKEN=" + token}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	return stdout, stderr.String(), err
}

func expectDeliveryDiff(t *testing.T, f *fixture, token string, want deliveryDiff) []byte {
	t.Helper()
	stdout, stderr, err := deliveryDiffCommand(t, f.addr, token, strconv.Itoa(want.Run))
	if err != nil || stderr != "" {
		t.Fatalf("diff failed: %v %s", err, stderr)
	}
	var got deliveryDiff
	if err := json.Unmarshal(stdout, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("diff = %s, want %#v: %v", stdout, want, err)
	}
	return stdout
}

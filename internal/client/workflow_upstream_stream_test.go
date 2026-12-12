package client

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/16deng/bean-agent/internal/domain"
)

type upstreamTransport struct {
	status int
	body   func() io.Reader
}

func (r upstreamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	return &http.Response{Request: req, StatusCode: r.status, Body: io.NopCloser(r.body())}, nil
}

func (r upstreamTransport) device(t testing.TB) DeviceClient {
	previous := httpClient
	stub := *previous
	stub.Transport = r
	httpClient = &stub
	t.Cleanup(func() { httpClient = previous })
	return DeviceClient{addr: "patch.test", ticket: domain.Hash([]byte("synthetic ticket"))}
}

const upstreamPrefix = `{"upstream_patches":[`

func upstreamFixture() (domain.WorkflowStartRequest, string) {
	r := domain.WorkflowStartRequest{RunID: "run_" + domain.Hash([]byte("run")), Attempt: 1,
		Revision: 2, Digest: domain.Hash([]byte("plan")), Harness: "qa", BaseCommit: strings.Repeat("a", 40)}
	return r, fmt.Sprintf(`],"project_id":"qa","plan_revision":2,"plan_digest":%q,"run_id":%q,"attempt":1,"harness":"qa","base_commit":%q}`, r.Digest, r.RunID, r.BaseCommit)
}

func TestWorkflowPatchStream(t *testing.T) {
	request, suffix := upstreamFixture()
	value := "𝄞  {\n\t}[\\\"}]  \uFFFD"
	patch := domain.WorkflowUpstreamPatch{
		WorkflowUpstreamDelivery: domain.WorkflowUpstreamDelivery{IssueKey: "i", DeliveryID: "d", Digest: domain.Hash(nil)},
		PatchText:                value, PatchSHA: domain.Hash([]byte(value)),
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		t.Fatal(err)
	}
	item := string(raw)
	valid := upstreamPrefix + item + suffix
	pad := strings.Repeat(" ", domain.MaxWorkflowDeliveryJSON-len(item))
	broken := func(s string) io.Reader {
		return io.MultiReader(strings.NewReader(s), iotest.ErrReader(io.ErrUnexpectedEOF))
	}
	for _, tc := range []struct {
		name   string
		status int
		body   io.Reader
		want   error
	}{
		{"single byte reads", 200, iotest.OneByteReader(strings.NewReader(" \n" + valid + "\r\n ")), nil},
		{"split escapes", 200, iotest.OneByteReader(strings.NewReader(strings.Replace(valid, "𝄞", `\ud834\udd1e`, 1))), nil},
		{"item exactly at limit", 200, strings.NewReader(upstreamPrefix + "{" + pad + item[1:] + suffix), nil},
		{"item one byte over", 200, strings.NewReader(upstreamPrefix + "{ " + pad + item[1:] + suffix), invalidReply},
		{"outer whitespace", 200, strings.NewReader(upstreamPrefix + pad + pad + item + suffix + pad), nil},
		{"invalid UTF-8 selector", 200, strings.NewReader(strings.Replace(valid, `"harness":"qa"`, `"harness":"q`+"\xff"+`"`, 1)), invalidReply},
		{"late scope mismatch", 200, strings.NewReader(strings.Replace(valid, `"attempt":1`, `"attempt":2`, 1)), invalidReply},
		{"duplicate list", 200, strings.NewReader(valid[:len(valid)-1] + `,"\u0075pstream_patches":[]}`), invalidReply},
		{"duplicate field", 200, strings.NewReader(upstreamPrefix + item[:len(item)-1] + `,"\u0070atch_text":""}` + suffix), invalidReply},
		{"missing field after first item", 200, strings.NewReader(upstreamPrefix + item + `,{}` + suffix), invalidReply},
		{"non-integer selection", 200, strings.NewReader(strings.Replace(valid, `"attempt":1`, `"attempt":1e0`, 1)), invalidReply},
		{"EOF with final bytes", 200, iotest.DataErrReader(strings.NewReader(valid)), nil},
		{"premature EOF", 200, broken(upstreamPrefix + item), ErrNoReply},
		{"error after object", 200, broken(valid), ErrNoReply},
		{"error with final bytes", 200, iotest.DataErrReader(broken(valid)), ErrNoReply},
		{"wrong success status", 206, strings.NewReader(valid), invalidReply},
		{"conflict", 409, strings.NewReader(fmt.Sprintf(`{"error":%q}`, domain.Stale)), domain.Stale},
		{"incomplete conflict", 409, broken(fmt.Sprintf(`{"error":%q}`, domain.Stale)), invalidReply},
		{"private fault", 409, strings.NewReader(`{"error":"private"}`), invalidReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := upstreamTransport{tc.status, func() io.Reader { return tc.body }}.device(t)
			got, err := d.ReadWorkflowExecuteUpstreamPatches(t.Context(), "qa", request)
			if err != tc.want || err != nil && got != nil || err == nil && (len(got) != 1 || got[0] != patch) {
				t.Fatalf("got %d patches, error %v; expected error %v", len(got), err, tc.want)
			}
		})
	}
}

func TestWorkflowPatchStreamPreservesOuterFormatting(t *testing.T) {
	request, suffix := upstreamFixture()
	first := domain.WorkflowUpstreamPatch{
		WorkflowUpstreamDelivery: domain.WorkflowUpstreamDelivery{IssueKey: "i1", DeliveryID: "d1", Digest: domain.Hash(nil)},
		PatchText:                "notes\n", PatchSHA: domain.Hash([]byte("notes\n")),
	}
	second := first
	second.IssueKey, second.DeliveryID = "i2", "d2"
	encoded, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	next, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	// Preserve ordinary whitespace in a full-sized, valid patch object.
	item := "{" + strings.Repeat(" ", domain.MaxWorkflowDeliveryJSON-len(encoded)) + string(encoded[1:])
	for _, separator := range []string{" ", "\n", "\t", "\r\n"} {
		for _, more := range []bool{false, true} {
			t.Run(fmt.Sprintf("%q/more=%t", separator, more), func(t *testing.T) {
				body := upstreamPrefix + item + separator
				want := []domain.WorkflowUpstreamPatch{first}
				if more {
					body += "," + string(next)
					want = append(want, second)
				}
				d := upstreamTransport{200, func() io.Reader { return strings.NewReader(body + suffix) }}.device(t)
				got, err := d.ReadWorkflowExecuteUpstreamPatches(t.Context(), "qa", request)
				if err != nil || !slices.Equal(got, want) {
					t.Fatalf("got %d patches, error %v; want %d unchanged patches", len(got), err, len(want))
				}
			})
		}
	}
}

func TestWorkflowPatchStreamStopsEarly(t *testing.T) {
	request, _ := upstreamFixture()
	for _, tc := range []struct {
		name, prefix string
		status       int
		want         error
	}{
		{"oversized patch", upstreamPrefix + `{"patch_text":"`, 200, invalidReply},
		{"oversized selector", `{"project_id":"`, 200, invalidReply},
		{"unexpected status", upstreamPrefix, 206, invalidReply},
		{"denied", upstreamPrefix, 403, domain.Denied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.NewReader(tc.prefix + strings.Repeat("x", 3*domain.MaxWorkflowDeliveryJSON))
			d := upstreamTransport{tc.status, func() io.Reader { return body }}.device(t)
			got, err := d.ReadWorkflowExecuteUpstreamPatches(t.Context(), "qa", request)
			if err != tc.want || got != nil || body.Len() == 0 {
				t.Fatalf("returned %d patches, error %v, unread %d", len(got), err, body.Len())
			}
		})
	}
}

// Feed the real Device client one shared synthetic payload without allocating
// the complete wire response in the fixture.
func BenchmarkWorkflowExecuteUpstreamPatches(b *testing.B) {
	request, suffix := upstreamFixture()
	text := strings.Repeat("x", 1_000_000)
	sha := domain.Hash([]byte(text))
	for _, count := range []int{1, 32, 128} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			parts := []string{upstreamPrefix}
			for i := range count {
				if i > 0 {
					parts = append(parts, ",")
				}
				parts = append(parts, fmt.Sprintf(`{"issue_key":"i%d","delivery_id":"d%d","delivery_digest":%q,"patch_sha256":%q,"patch_text":"`,
					i, i, domain.Hash([]byte(fmt.Sprint(i))), sha), text, `"}`)
			}
			parts = append(parts, suffix)
			d := upstreamTransport{200, func() io.Reader {
				var readers []io.Reader
				for _, part := range parts {
					readers = append(readers, strings.NewReader(part))
				}
				return io.MultiReader(readers...)
			}}.device(b)
			b.ReportAllocs()
			b.SetBytes(int64(count * len(text)))
			for b.Loop() {
				got, err := d.ReadWorkflowExecuteUpstreamPatches(b.Context(), "qa", request)
				if err != nil || len(got) != count || got[count-1].PatchText != text {
					b.Fatalf("got %d patches and %v", len(got), err)
				}
			}
		})
	}
}

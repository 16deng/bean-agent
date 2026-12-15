package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

// An HTTP plan fits in 16 KiB and each issue needs at least these fields.
// One issue is the requesting issue, leaving room for the reply envelope.
const maxWorkflowPatchCount = (16 << 10) / len(`{"issue_key":"a","title":"a","role":"a"}`)
const maxWorkflowPatchReply = maxWorkflowPatchCount * domain.MaxWorkflowDeliveryJSON

// ReadWorkflowExecuteUpstreamPatches returns the signed dependency closure in
// execution order. The control service checks each full Delivery digest. The
// worker receives only the pinned locator and independently checks patch bytes.
func (d DeviceClient) ReadWorkflowExecuteUpstreamPatches(ctx context.Context, projectID string, request domain.WorkflowStartRequest) ([]domain.WorkflowUpstreamPatch, error) {
	if !domain.ValidProjectID(projectID) || request.Validate() != nil {
		return nil, domain.Invalid
	}
	if d.addr == "" || !domain.ValidDigest(d.ticket) {
		return nil, domain.InvalidDeviceTicket
	}
	path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/execute-upstream-patches",
		url.PathEscape(projectID), url.PathEscape(request.RunID), request.Attempt)
	var status int
	patches, err := withResponse(ctx, d.addr, http.MethodPost, path, request, "Device "+d.ticket, true, func(res *http.Response) ([]domain.WorkflowUpstreamPatch, error) {
		status = res.StatusCode
		switch status {
		case http.StatusOK:
			return readWorkflowPatches(res.Body, projectID, request)
		case http.StatusConflict:
			// Only a conflict needs its fault body to select the Device error.
			_, err := readReply(res, http.StatusOK, true, nil, maxWorkflowPatchReply)
			return nil, err
		default:
			return nil, invalidReply
		}
	})
	if err != nil {
		return nil, workflowDeviceTransitionError(status, err)
	}
	return patches, nil
}

// Keep the JSON decoder's lookahead bounded, even for a single oversized
// string or a long run of whitespace. The wire limit counts every byte.
// Only whitespace outside strings and patch objects may be coalesced.
type workflowPatchStream struct {
	body                   io.LimitedReader
	err                    error
	quoted, escaped, space bool
	depth, size            int
}

func (s *workflowPatchStream) Read(p []byte) (int, error) {
	for s.err == nil {
		var n int
		n, s.err = s.body.Read(p)
		if s.err != nil && s.err != io.EOF {
			return 0, s.err
		}
		w := 0
		for _, b := range p[:n] {
			// The outer object contains scalar selectors and one array.
			// At depth two count the whole patch, including both braces.
			if s.depth < 2 && !s.quoted {
				space := b == ' ' || b == '\r' || b == '\n' || b == '\t'
				if space && s.space {
					continue
				}
				s.space = space
				switch b {
				case '{', '}', '[', ']', ':', ',':
					s.size = 0
				}
			}
			s.size++
			if s.size > domain.MaxWorkflowDeliveryJSON {
				s.err = invalidReply
				return 0, s.err
			}
			switch {
			case s.escaped:
				s.escaped = false
			case s.quoted && b == '\\':
				s.escaped = true
			case b == '"':
				s.quoted = !s.quoted
			case !s.quoted && b == '{':
				s.depth++
			case !s.quoted && b == '}':
				s.depth--
				if s.depth == 1 {
					// The patch's closing brace has already been counted.
					// Any following whitespace belongs to the envelope.
					s.size = 0
				}
			}
			p[w] = b
			w++
		}
		if w > 0 {
			return w, nil
		}
	}
	return 0, s.err
}

func readWorkflowPatches(body io.Reader, project string, request domain.WorkflowStartRequest) ([]domain.WorkflowUpstreamPatch, error) {
	stream := &workflowPatchStream{body: io.LimitedReader{R: body, N: int64(maxWorkflowPatchReply) + 1}}
	dec := json.NewDecoder(stream)
	dec.UseNumber()
	patches, err := decodeWorkflowPatches(dec, project, request)
	if stream.body.N == 0 {
		return nil, invalidReply
	}
	if stream.err != nil && stream.err != io.EOF && stream.err != invalidReply {
		return nil, ErrNoReply
	}
	if err != nil || stream.err != io.EOF {
		return nil, invalidReply
	}
	return patches, nil
}

func decodeWorkflowPatches(dec *json.Decoder, project string, request domain.WorkflowStartRequest) ([]domain.WorkflowUpstreamPatch, error) {
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil, invalidReply
	}
	// All field names, selectors and patch locators must match ASCII.
	// Only patch_text permits Unicode and is checked before unquoting.
	fields := map[string]any{
		"project_id": project, "plan_revision": json.Number(strconv.Itoa(request.Revision)), "plan_digest": request.Digest,
		"run_id": request.RunID, "attempt": json.Number(strconv.Itoa(request.Attempt)), "harness": request.Harness, "base_commit": request.BaseCommit,
	}
	var patches []domain.WorkflowUpstreamPatch
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return nil, invalidReply
		}
		if name == "upstream_patches" && patches == nil {
			patches, err = decodeWorkflowPatchList(dec)
			if err != nil {
				return nil, err
			}
			continue
		}
		want, ok := fields[name]
		if !ok {
			return nil, invalidReply
		}
		if got, err := dec.Token(); err != nil || got != want {
			return nil, invalidReply
		}
		delete(fields, name)
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') || len(fields) != 0 || patches == nil {
		return nil, invalidReply
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, invalidReply
	}
	return patches, nil
}

func decodeWorkflowPatchList(dec *json.Decoder) ([]domain.WorkflowUpstreamPatch, error) {
	if token, err := dec.Token(); err != nil || token != json.Delim('[') {
		return nil, invalidReply
	}
	patches := make([]domain.WorkflowUpstreamPatch, 0)
	issues, deliveries := make(map[string]bool), make(map[string]bool)
	var text json.RawMessage
	for dec.More() {
		if token, err := dec.Token(); err != nil || token != json.Delim('{') || len(patches) >= maxWorkflowPatchCount {
			return nil, invalidReply
		}
		var patch domain.WorkflowUpstreamPatch
		fields := map[string]any{
			"issue_key": &patch.IssueKey, "delivery_id": &patch.DeliveryID, "delivery_digest": &patch.Digest,
			"patch_sha256": &patch.PatchSHA, "patch_text": &text,
		}
		for dec.More() {
			key, err := dec.Token()
			name, ok := key.(string)
			if err != nil || !ok || fields[name] == nil || dec.Decode(fields[name]) != nil {
				return nil, invalidReply
			}
			delete(fields, name)
		}
		if token, err := dec.Token(); err != nil || token != json.Delim('}') || len(fields) != 0 ||
			!domain.ValidRequestKey(patch.IssueKey) || issues[patch.IssueKey] ||
			!domain.ValidRequestKey(patch.DeliveryID) || deliveries[patch.DeliveryID] || !domain.ValidDigest(patch.Digest) {
			return nil, invalidReply
		}
		// Preserve exact text, including empty patches, without accepting
		// malformed Unicode escapes that encoding/json would silently replace.
		value, err := domain.DecodeWorkflowStoppedEvidence(text)
		// Reuse the encoded string's buffer for hashing the decoded bytes.
		if err != nil || strings.ContainsRune(value, 0) || domain.Hash(append(text[:0], value...)) != patch.PatchSHA {
			return nil, invalidReply
		}
		patch.PatchText = value
		issues[patch.IssueKey], deliveries[patch.DeliveryID] = true, true
		patches = append(patches, patch)
	}
	if token, err := dec.Token(); err != nil || token != json.Delim(']') {
		return nil, invalidReply
	}
	return patches, nil
}

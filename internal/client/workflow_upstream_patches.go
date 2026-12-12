package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

// An HTTP plan fits in 16 KiB and each issue needs at least these fields.
// One issue is the requesting issue, leaving room for the reply envelope.
const maxWorkflowPatchCount = (16 << 10) / len(`{"issue_key":"a","title":"a","role":"a"}`)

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
	raw, err := (Client{Addr: d.addr}).requestWithReplyLimit(ctx, http.MethodPost, path, request, http.StatusOK,
		"Device "+d.ticket, true, &status, maxWorkflowPatchCount*domain.MaxWorkflowDeliveryJSON)
	if err != nil {
		return nil, workflowDeviceTransitionError(status, err)
	}
	var project string
	var selection domain.WorkflowStartRequest
	var patches workflowPatchList
	if !utf8.Valid(raw) || !exactFields(raw, map[string]any{
		"project_id": &project, "plan_revision": &selection.Revision, "plan_digest": &selection.Digest,
		"run_id": &selection.RunID, "attempt": &selection.Attempt, "harness": &selection.Harness,
		"base_commit": &selection.BaseCommit, "upstream_patches": &patches,
	}) || project != projectID || selection != request {
		return nil, invalidReply
	}
	return patches, nil
}

type workflowPatchList []domain.WorkflowUpstreamPatch

func (out *workflowPatchList) UnmarshalJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('[') {
		return invalidReply
	}
	patches := make(workflowPatchList, 0)
	issues, deliveries := make(map[string]bool), make(map[string]bool)
	for dec.More() {
		var item, text json.RawMessage
		var patch domain.WorkflowUpstreamPatch
		if len(patches) >= maxWorkflowPatchCount || dec.Decode(&item) != nil || len(item) > domain.MaxWorkflowDeliveryJSON ||
			!exactFields(item, map[string]any{
				"issue_key": &patch.IssueKey, "delivery_id": &patch.DeliveryID, "delivery_digest": &patch.Digest,
				"patch_sha256": &patch.PatchSHA, "patch_text": &text,
			}) || !domain.ValidRequestKey(patch.IssueKey) || issues[patch.IssueKey] ||
			!domain.ValidRequestKey(patch.DeliveryID) || deliveries[patch.DeliveryID] || !domain.ValidDigest(patch.Digest) {
			return invalidReply
		}
		// Preserve exact text, including empty patches, without accepting
		// malformed Unicode escapes that encoding/json would silently replace.
		value, err := domain.DecodeWorkflowStoppedEvidence(text)
		if err != nil || strings.ContainsRune(value, 0) || domain.Hash([]byte(value)) != patch.PatchSHA {
			return invalidReply
		}
		patch.PatchText = value
		issues[patch.IssueKey], deliveries[patch.DeliveryID] = true, true
		patches = append(patches, patch)
	}
	if token, err := dec.Token(); err != nil || token != json.Delim(']') {
		return invalidReply
	}
	*out = patches
	return nil
}

package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

const maxSteerListReply = 512 << 10

func decodeRunSteer(raw []byte, projectID, runID string, attempt int) (domain.RunSteer, error) {
	var steer domain.RunSteer
	var delivered *time.Time
	if !utf8.Valid(raw) || !exactFields(raw, map[string]any{
		"id": &steer.ID, "project_id": &steer.ProjectID, "run_id": &steer.RunID,
		"attempt": &steer.Attempt, "issue_id": &steer.IssueID, "actor": &steer.Actor,
		"text": &steer.Text, "status": &steer.Status, "fallback_reason": &steer.FallbackReason,
		"created_at": &steer.CreatedAt, "updated_at": &steer.UpdatedAt, "delivered_at": &delivered,
	}) {
		return domain.RunSteer{}, invalidReply
	}
	steer.DeliveredAt = delivered
	if steer.Validate(projectID) != nil || steer.RunID != runID || steer.Attempt != attempt {
		return domain.RunSteer{}, invalidReply
	}
	return steer, nil
}

func decodeRunSteers(raw []byte, projectID, runID string, attempt, limit int) ([]domain.RunSteer, error) {
	var items []json.RawMessage
	if !utf8.Valid(raw) || json.Unmarshal(raw, &items) != nil || items == nil || len(items) > limit {
		return nil, invalidReply
	}
	steers := make([]domain.RunSteer, len(items))
	seen := make(map[int64]bool, len(items))
	for i, rawItem := range items {
		steer, err := decodeRunSteer(rawItem, projectID, runID, attempt)
		if err != nil || seen[steer.ID] {
			return nil, invalidReply
		}
		seen[steer.ID] = true
		steers[i] = steer
	}
	return steers, nil
}

func runSteerAttemptPath(projectID, runID string, attempt int) (string, error) {
	if !domain.ValidProjectID(projectID) || !domain.ValidRequestKey(runID) ||
		attempt < 1 || attempt > 2147483647 {
		return "", domain.Invalid
	}
	return "/v2/projects/" + url.PathEscape(projectID) + "/runs/" + url.PathEscape(runID) +
		"/attempts/" + strconv.Itoa(attempt) + "/steers", nil
}

// CreateRunSteer submits one bounded mid-run steer as owner or main. The
// server may answer fallback_queued when the attempt cannot safely receive it.
func (c Client) CreateRunSteer(ctx context.Context, projectID, runID string, attempt int, req domain.SteerCreateRequest) (domain.RunSteer, error) {
	path, err := runSteerAttemptPath(projectID, runID, attempt)
	if err != nil || req.Validate() != nil {
		return domain.RunSteer{}, domain.Invalid
	}
	raw, err := c.requestWithReplyLimit(ctx, http.MethodPost, path, req, http.StatusOK, "Bearer "+c.Token, true, nil, maxSteerListReply)
	if err != nil {
		return domain.RunSteer{}, err
	}
	return decodeRunSteer(raw, projectID, runID, attempt)
}

// ListRunSteers returns bounded steering history for one execute attempt.
func (c Client) ListRunSteers(ctx context.Context, projectID, runID string, attempt int) ([]domain.RunSteer, error) {
	path, err := runSteerAttemptPath(projectID, runID, attempt)
	if err != nil {
		return nil, err
	}
	raw, err := c.requestWithReplyLimit(ctx, http.MethodGet, path, nil, http.StatusOK, "Bearer "+c.Token, true, nil, maxSteerListReply)
	if err != nil {
		return nil, err
	}
	return decodeRunSteers(raw, projectID, runID, attempt, domain.MaxRunSteerList)
}

// PendingRunSteers fetches queued steers for the authenticated running attempt.
func (d DeviceClient) PendingRunSteers(ctx context.Context, projectID string, request domain.WorkflowStartRequest) ([]domain.RunSteer, error) {
	path, err := runSteerAttemptPath(projectID, request.RunID, request.Attempt)
	if err != nil || request.Validate() != nil {
		return nil, domain.Invalid
	}
	var status int
	raw, err := (Client{Addr: d.addr}).request(ctx, http.MethodPost, path+"/pending", request, http.StatusOK, "Device "+d.ticket, true, &status)
	if err != nil {
		return nil, workflowDeviceTransitionError(status, err)
	}
	return decodeRunSteers(raw, projectID, request.RunID, request.Attempt, domain.MaxRunSteersPerAttempt)
}

type steerStatePayload struct {
	Revision       int    `json:"revision"`
	Digest         string `json:"digest"`
	Harness        string `json:"harness"`
	BaseCommit     string `json:"base_commit"`
	Status         string `json:"status"`
	FallbackReason string `json:"fallback_reason,omitempty"`
}

// ReportRunSteerState reports the honest delivery outcome for one queued steer.
func (d DeviceClient) ReportRunSteerState(ctx context.Context, projectID string, request domain.WorkflowStartRequest, steerID int64, req domain.SteerStateRequest) (domain.RunSteer, error) {
	base, err := runSteerAttemptPath(projectID, request.RunID, request.Attempt)
	if err != nil || request.Validate() != nil || steerID < 1 || req.Validate() != nil {
		return domain.RunSteer{}, domain.Invalid
	}
	payload := steerStatePayload{
		Revision: request.Revision, Digest: request.Digest, Harness: request.Harness,
		BaseCommit: request.BaseCommit, Status: req.Status, FallbackReason: req.FallbackReason,
	}
	path := base + "/" + strconv.FormatInt(steerID, 10) + "/state"
	var status int
	raw, err := (Client{Addr: d.addr}).request(ctx, http.MethodPut, path, payload, http.StatusOK, "Device "+d.ticket, true, &status)
	if err != nil {
		return domain.RunSteer{}, workflowDeviceTransitionError(status, err)
	}
	steer, err := decodeRunSteer(raw, projectID, request.RunID, request.Attempt)
	if err != nil || steer.ID != steerID {
		return domain.RunSteer{}, invalidReply
	}
	return steer, nil
}

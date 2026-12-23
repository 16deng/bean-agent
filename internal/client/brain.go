package client

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

const maxBrainReply = domain.MaxBrainSyncPayloadBytes + 16<<10

func decodeBrainSyncView(raw []byte, projectID string) (domain.BrainSyncView, error) {
	var view domain.BrainSyncView
	var payload json.RawMessage
	if !utf8.Valid(raw) || !exactFields(raw, map[string]any{
		"project_id": &view.ProjectID, "project_slug": &view.ProjectSlug, "revision": &view.Revision,
		"updated_at": &view.UpdatedAt, "payload": &payload,
	}) || len(payload) == 0 {
		return domain.BrainSyncView{}, invalidReply
	}
	snapshot, err := domain.DecodeBrainSnapshot(payload)
	if err != nil {
		return domain.BrainSyncView{}, invalidReply
	}
	view.Payload = snapshot
	if view.Validate(projectID) != nil {
		return domain.BrainSyncView{}, invalidReply
	}
	return view, nil
}

// GetBrain returns the central Brain snapshot. A project without a stored
// snapshot yields domain.Missing.
func (c Client) GetBrain(ctx context.Context, projectID string) (domain.BrainSyncView, error) {
	if !domain.ValidProjectID(projectID) {
		return domain.BrainSyncView{}, domain.Invalid
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/brain"
	raw, err := c.requestWithReplyLimit(ctx, http.MethodGet, path, nil, http.StatusOK, "Bearer "+c.Token, true, nil, maxBrainReply)
	if err != nil {
		return domain.BrainSyncView{}, err
	}
	return decodeBrainSyncView(raw, projectID)
}

// PutBrain writes a snapshot guarded by expectedRevision (0 creates). A stale
// revision returns *domain.BrainSyncConflict carrying the stored snapshot.
func (c Client) PutBrain(ctx context.Context, projectID string, expectedRevision int, projectSlug string, snapshot domain.BrainSnapshot) (domain.BrainSyncView, error) {
	if !domain.ValidProjectID(projectID) || expectedRevision < 0 || expectedRevision > math.MaxInt32 ||
		!domain.ValidBrainSyncSlug(projectSlug) || snapshot.Validate() != nil {
		return domain.BrainSyncView{}, domain.Invalid
	}
	write := domain.BrainSyncWrite{ProjectSlug: projectSlug, Payload: snapshot}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/brain"
	raw, status, err := c.brainPut(ctx, path, expectedRevision, write)
	if err != nil {
		return domain.BrainSyncView{}, err
	}
	switch status {
	case http.StatusOK:
		return decodeBrainSyncView(raw, projectID)
	case http.StatusConflict:
		var fault domain.Fault
		var currentRaw json.RawMessage
		if !utf8.Valid(raw) || !exactFields(raw, map[string]any{"error": &fault, "current": &currentRaw}) ||
			fault != domain.Stale || len(currentRaw) == 0 {
			return domain.BrainSyncView{}, invalidReply
		}
		current, decodeErr := decodeBrainSyncView(currentRaw, projectID)
		if decodeErr != nil {
			return domain.BrainSyncView{}, invalidReply
		}
		return domain.BrainSyncView{}, &domain.BrainSyncConflict{Current: current}
	default:
		return domain.BrainSyncView{}, brainStatusError(status, raw)
	}
}

func (c Client) brainPut(ctx context.Context, path string, expectedRevision int, body any) ([]byte, int, error) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(body); err != nil {
		return nil, 0, domain.Invalid
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPut, "http://"+c.Addr+path, &buf)
	if err != nil {
		return nil, 0, ErrNoReply
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("If-Match", strconv.Itoa(expectedRevision))
	res, err := httpClient.Do(req)
	if err != nil {
		return nil, 0, ErrNoReply
	}
	defer res.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(res.Body, maxBrainReply+1))
	if readErr != nil {
		return nil, res.StatusCode, ErrNoReply
	}
	if len(raw) > maxBrainReply {
		return nil, res.StatusCode, invalidReply
	}
	return raw, res.StatusCode, nil
}

func brainStatusError(status int, raw []byte) error {
	var fault domain.Fault
	if utf8.Valid(raw) && exactFields(raw, map[string]any{"error": &fault}) {
		switch fault {
		case domain.Invalid, domain.Denied, domain.InvalidDeviceTicket, domain.Missing, domain.Unavailable, domain.Stale:
			return fault
		}
	}
	switch status {
	case http.StatusBadRequest:
		return domain.Invalid
	case http.StatusUnauthorized:
		return domain.InvalidDeviceTicket
	case http.StatusForbidden:
		return domain.Denied
	case http.StatusNotFound:
		return domain.Missing
	case http.StatusNotImplemented:
		return domain.Unavailable
	}
	return invalidReply
}

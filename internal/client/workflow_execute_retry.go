package client

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

// RetryWorkflowExecute sends one explicit owner adjudication. The caller keeps
// the original request and key to recover a receipt after an uncertain reply.
func (c Client) RetryWorkflowExecute(ctx context.Context, projectID string, r domain.WorkflowExecuteRetryRequest) (domain.WorkflowExecuteRetryReceipt, error) {
	if !domain.ValidProjectID(projectID) || r.Validate() != nil {
		return domain.WorkflowExecuteRetryReceipt{}, domain.Invalid
	}
	path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/execute-retry",
		url.PathEscape(projectID), url.PathEscape(r.PreviousRunID), r.PreviousAttempt)
	var status int
	raw, err := c.response(ctx, http.MethodPut, path, r, http.StatusOK, &status)
	if err == ErrNoReply {
		return domain.WorkflowExecuteRetryReceipt{}, err
	}
	if err != nil {
		return domain.WorkflowExecuteRetryReceipt{}, workflowExecuteRetryFault(raw, status)
	}

	var receipt domain.WorkflowExecuteRetryReceipt
	var upstream []json.RawMessage
	var evidence json.RawMessage
	fields := workflowRunReceiptFields(&receipt.WorkflowRunReceipt, &upstream)
	fields["base_commit"] = &receipt.BaseCommit
	fields["previous_run_id"] = &receipt.PreviousRunID
	fields["previous_attempt"] = &receipt.PreviousAttempt
	fields["stopped_evidence"] = &evidence
	fields["checked_by"] = &receipt.CheckedBy
	fields["checked_at"] = &receipt.CheckedAt
	if !utf8.Valid(raw) || !exactFields(raw, fields) || receipt.ProjectID != projectID || receipt.PlanRevision != r.Revision ||
		receipt.PlanDigest != r.Digest || receipt.IssueKey != r.IssueKey || receipt.IdempotencyKey != r.IdempotencyKey ||
		receipt.RequestPayloadSHA256 != r.PayloadDigest(projectID) || receipt.Kind != "execute" ||
		receipt.Attempt < 2 || receipt.Attempt > math.MaxInt32 || receipt.Attempt-1 != r.PreviousAttempt ||
		receipt.BaseCommit != r.BaseCommit || receipt.PreviousRunID != r.PreviousRunID || receipt.PreviousAttempt != r.PreviousAttempt ||
		receipt.RunID == r.PreviousRunID || receipt.CheckedBy != "owner" || receipt.CreatedAt.IsZero() ||
		!receipt.CheckedAt.Equal(receipt.CreatedAt) || upstream == nil {
		return domain.WorkflowExecuteRetryReceipt{}, invalidReply
	}
	issueID := "issue_" + domain.Hash(fmt.Appendf(nil, "%s:%d:%s", projectID, r.Revision, r.IssueKey))
	runID := "run_" + domain.Hash([]byte(issueID+":execute:"+strconv.Itoa(receipt.Attempt)))
	if receipt.IssueID != issueID || receipt.RunID != runID {
		return domain.WorkflowExecuteRetryReceipt{}, invalidReply
	}
	receipt.StoppedEvidence, err = domain.DecodeWorkflowStoppedEvidence(evidence)
	if err != nil || receipt.StoppedEvidence != r.StoppedEvidence {
		return domain.WorkflowExecuteRetryReceipt{}, invalidReply
	}
	receipt.UpstreamDeliveries, err = decodeWorkflowUpstreamDeliveries(upstream)
	if err != nil {
		return domain.WorkflowExecuteRetryReceipt{}, err
	}
	return receipt, nil
}

func workflowExecuteRetryFault(raw []byte, status int) error {
	var fault domain.Fault
	if !exactFields(raw, map[string]any{"error": &fault}) {
		return invalidReply
	}
	var want int
	switch fault {
	case domain.Fault("unauthenticated"):
		want = http.StatusUnauthorized
	case domain.Invalid:
		want = http.StatusBadRequest
	case domain.Denied:
		want = http.StatusForbidden
	case domain.Missing:
		want = http.StatusNotFound
	case domain.Stale, domain.WrongState, domain.WrongAttempt, domain.BadArtifact, domain.KeyConflict:
		want = http.StatusConflict
	case domain.Unavailable:
		want = http.StatusNotImplemented
	case domain.Fault("internal_error"):
		want = http.StatusInternalServerError
	default:
		return invalidReply
	}
	if status != want {
		return invalidReply
	}
	return fault
}

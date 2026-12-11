package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) ClaimReserved(ctx context.Context, run int, attempt string) (w domain.Work, err error) {
	if run < 1 || !domain.ValidRequestKey(attempt) {
		return w, domain.Invalid
	}
	b, err := c.call(ctx, "POST", fmt.Sprintf("/v1/runs/%d/attempts/%s/claim", run, attempt), nil, http.StatusOK)
	if err != nil {
		return w, err
	}
	var spec, source json.RawMessage
	if !receiptFields(b, map[string]any{"run_id": &w.Run, "attempt_id": &w.Attempt, "spec": &spec, "input": &w.Input, "input_sha256": &w.InputHash},
		map[string]any{"knowledge_source": &source}) ||
		w.Run != run || w.Attempt != attempt || len(w.Input) == 0 || domain.Hash(w.Input) != w.InputHash {
		return domain.Work{}, domain.BadArtifact
	}
	fields := map[string]any{"path": &w.Spec.Path, "operation": &w.Spec.Operation, "title": &w.Spec.Title, "acceptor": &w.Spec.Acceptor,
		"output_path": &w.Spec.Output, "goal": &w.Spec.Goal, "test_suite_sha256": &w.Spec.Suite}
	if source == nil {
		if !exactFields(spec, fields) {
			return domain.Work{}, domain.BadArtifact
		}
		return w, nil
	}
	var ref domain.ProjectMarkdownReceipt
	var reviewer json.RawMessage
	fields["knowledge_sha256"] = &w.Spec.KnowledgeHash
	if !receiptFields(spec, fields, map[string]any{"reviewer": &reviewer}) ||
		(reviewer != nil && (json.Unmarshal(reviewer, &w.Spec.Reviewer) != nil || w.Spec.Reviewer != "owner")) || w.Spec.Validate() != nil ||
		!exactFields(source, map[string]any{"alias": &ref.Alias, "version": &ref.Version, "sha256": &ref.Digest}) ||
		ref.Validate() != nil || ref.Digest != w.Spec.KnowledgeHash {
		return domain.Work{}, domain.BadArtifact
	}
	w.KnowledgeSource = &ref
	return w, nil
}

func (c Client) InspectRun(ctx context.Context, run int) (v domain.Inspection, err error) {
	b, err := c.call(ctx, "GET", fmt.Sprintf("/v1/threads/ledger/deliveries/%d", run), nil, http.StatusOK)
	if err != nil {
		return v, err
	}
	err = json.Unmarshal(b, &v)
	if err != nil || v.Thread != domain.Thread || v.Run != run {
		return domain.Inspection{}, domain.BadArtifact
	}
	return v, nil
}

// Confirm only the fresh, pre-delivery state of this coding attempt.
func attemptState(raw []byte, run int, attempt, hash, state string) (d domain.Delivery, ok bool) {
	ok = exactFields(raw, map[string]any{"thread_id": &d.Thread, "run_id": &d.Run, "issue_id": &d.Issue, "revision": &d.Revision,
		"run_state": &d.RunState, "issue_state": &d.IssueState, "write_state": &d.WriteState, "input_sha256": &d.InputHash, "attempt_id": &d.Attempt}) &&
		d.Thread == domain.Thread && d.Run == run && d.Attempt == attempt && d.InputHash == hash && d.RunState == state &&
		d.Issue > 0 && d.Revision > 0 && d.IssueState == "open" && d.WriteState == "pending"
	return d, ok
}

// StartWork reports a definite refusal separately from an unknown outcome.
func (c Client) StartWork(ctx context.Context, run int, attempt, hash string) (refused bool, err error) {
	if run < 1 || !domain.ValidRequestKey(attempt) || !domain.ValidDigest(hash) {
		return true, domain.Invalid
	}
	var status int
	b, err := c.response(ctx, "POST", fmt.Sprintf("/v1/runs/%d/attempts/%s/start", run, attempt), map[string]string{"sha256": hash}, http.StatusOK, &status)
	if err != nil {
		switch status {
		case 400, 401, 403, 404, 409:
			return true, err
		}
		return false, err
	}
	if _, ok := attemptState(b, run, attempt, hash, "running"); !ok {
		return false, domain.BadArtifact
	}
	return false, nil
}

func (c Client) RecordLoss(ctx context.Context, run int, attempt, hash string) error {
	if run < 1 || !domain.ValidRequestKey(attempt) || !domain.ValidDigest(hash) {
		return domain.Invalid
	}
	b, err := c.call(ctx, "PUT", fmt.Sprintf("/v1/runs/%d/attempts/%s/lost", run, attempt), nil, http.StatusOK)
	if err != nil {
		return err
	}
	if _, ok := attemptState(b, run, attempt, hash, "needs_check"); !ok {
		return domain.BadArtifact
	}
	return nil
}

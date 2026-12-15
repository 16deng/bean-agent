package control

import (
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) registerWorkflowRuns(mux *http.ServeMux) {
	mux.HandleFunc("PUT /v2/projects/{project_id}/plans/{revision}/issues/{issue_key}/run-requests/{key}", h.auth(http.StatusOK, h.delegateWorkflowRun))
	mux.HandleFunc("PUT /v2/projects/{project_id}/plans/{revision}/issues/{issue_key}/review-requests/{key}", h.auth(http.StatusOK, h.delegateWorkflowReview))
	mux.HandleFunc("PUT /v2/projects/{project_id}/plans/{revision}/issues/{issue_key}/rework-requests/{key}", h.auth(http.StatusOK, h.delegateWorkflowRework))
}

func workflowDeliveryInput(w http.ResponseWriter, r *http.Request) (string, domain.WorkflowRunRequest, domain.WorkflowDeliverySelection, error) {
	revision, err := postgres.Revision(r.PathValue("revision"))
	if err != nil {
		return "", domain.WorkflowRunRequest{}, domain.WorkflowDeliverySelection{}, err
	}
	var body domain.WorkflowDeliverySelection
	if err := input(w, r, &body); err != nil {
		return "", domain.WorkflowRunRequest{}, domain.WorkflowDeliverySelection{}, err
	}
	return r.PathValue("project_id"), domain.WorkflowRunRequest{
		Revision: revision, Digest: body.PlanDigest, IssueKey: r.PathValue("issue_key"), IdempotencyKey: r.PathValue("key"),
	}, body, nil
}

func (h handler) delegateWorkflowRework(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	projectID, run, delivery, err := workflowDeliveryInput(w, r)
	if err != nil {
		return nil, err
	}
	return h.store.DelegateWorkflowRework(r.Context(), actor, projectID, domain.WorkflowReworkRequest{
		WorkflowRunRequest: run, DeliveryID: delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
	})
}

func (h handler) delegateWorkflowReview(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	projectID, run, delivery, err := workflowDeliveryInput(w, r)
	if err != nil {
		return nil, err
	}
	return h.store.DelegateWorkflowReview(r.Context(), actor, projectID, domain.WorkflowReviewRequest{
		WorkflowRunRequest: run, DeliveryID: delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
	})
}

func (h handler) delegateWorkflowRun(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	revision, err := postgres.Revision(r.PathValue("revision"))
	if err != nil {
		return nil, err
	}
	var body struct {
		Digest string `json:"digest"`
	}
	if err := input(w, r, &body); err != nil {
		return nil, err
	}
	return h.store.DelegateWorkflowRun(r.Context(), actor, r.PathValue("project_id"), domain.WorkflowRunRequest{
		Revision: revision, Digest: body.Digest, IssueKey: r.PathValue("issue_key"), IdempotencyKey: r.PathValue("key"),
	})
}

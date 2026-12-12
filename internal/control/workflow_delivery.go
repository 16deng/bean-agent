package control

import (
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

func (h handler) workflowDelivery(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	return h.store.WorkflowDelivery(r.Context(), actor, r.PathValue("project_id"), r.PathValue("delivery_id"))
}

func (h handler) acceptWorkflowDelivery(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	var body domain.WorkflowAcceptanceRequest
	if err := input(w, r, &body); err != nil {
		return nil, err
	}
	return h.store.AcceptWorkflowDelivery(r.Context(), actor, r.PathValue("project_id"), r.PathValue("delivery_id"), body.DeliveryDigest)
}

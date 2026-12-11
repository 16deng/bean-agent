package control

import "net/http"

func (h handler) workflowDelivery(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	return h.store.WorkflowDelivery(r.Context(), actor, r.PathValue("project_id"), r.PathValue("delivery_id"))
}

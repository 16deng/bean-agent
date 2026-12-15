package control

import (
	"net/http"
	"net/url"

	"github.com/16deng/bean-agent/internal/domain"
)

func (h handler) workflowWorkNote(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	params, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(params) != 1 || len(params["delivery_digest"]) != 1 {
		return nil, domain.Invalid
	}
	return h.store.AcceptedWorkflowWorkNote(r.Context(), actor, r.PathValue("project_id"), r.PathValue("delivery_id"), params.Get("delivery_digest"))
}

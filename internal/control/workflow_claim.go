package control

import (
	"net/http"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

func (h handler) claimWorkflowExecute(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	ticket, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Device ")
	if !ok || h.admitWorkflow == nil {
		return nil, domain.Denied
	}
	var request domain.WorkflowClaimRequest
	if err := input(w, r, &request); err != nil {
		return nil, err
	}
	request.RunID = r.PathValue("run_id")
	return h.store.ClaimWorkflowRun(r.Context(), ticket, r.PathValue("project_id"), request, h.admitWorkflow)
}

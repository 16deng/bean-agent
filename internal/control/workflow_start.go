package control

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) startWorkflowExecute(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	ticket, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Device ")
	if !ok || h.admitWorkflow == nil {
		return nil, domain.Denied
	}
	rawAttempt := r.PathValue("attempt")
	attempt, err := postgres.Revision(rawAttempt)
	if err != nil || strconv.Itoa(attempt) != rawAttempt {
		return nil, domain.Invalid
	}
	var request domain.WorkflowStartRequest
	if err := input(w, r, &request); err != nil {
		return nil, err
	}
	request.RunID, request.Attempt = r.PathValue("run_id"), attempt
	return h.store.StartWorkflowExecute(r.Context(), ticket, r.PathValue("project_id"), request, h.admitWorkflow)
}

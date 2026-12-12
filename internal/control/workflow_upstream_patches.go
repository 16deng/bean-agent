package control

import (
	"fmt"
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

func (h handler) readWorkflowExecuteUpstreamPatches(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	ticket, request, err := h.workflowExecutionInput(w, r)
	if err != nil {
		return nil, err
	}
	projectID := r.PathValue("project_id")
	path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/execute-upstream-patches", projectID, request.RunID, request.Attempt)
	if r.URL.RequestURI() != path {
		return nil, domain.Invalid
	}
	patches, err := h.store.ReadWorkflowExecuteUpstreamPatches(r.Context(), ticket, projectID, request, h.admitWorkflow)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"project_id": projectID, "plan_revision": request.Revision, "plan_digest": request.Digest,
		"run_id": request.RunID, "attempt": request.Attempt, "harness": request.Harness,
		"base_commit": request.BaseCommit, "upstream_patches": patches,
	}, nil
}

package control

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

const maxWorkflowCompletionBody = 1 << 20

func (h handler) completeWorkflowExecute(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	ticket, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Device ")
	if !ok {
		return nil, domain.Denied
	}
	var completion domain.WorkflowExecuteCompletion
	if err := limitedInput(w, r, &completion, maxWorkflowCompletionBody); err != nil {
		return nil, err
	}
	if completion.ProjectID != r.PathValue("project_id") || completion.RunID != r.PathValue("run_id") ||
		strconv.Itoa(completion.Attempt) != r.PathValue("attempt") || completion.CompletionKey != r.PathValue("key") {
		return nil, domain.Invalid
	}
	// Run Git outside the database locks. The store checks the result against
	// the frozen scope inside the commit and can replay a stored receipt.
	paths, patchErr := project.WorkflowPatchPaths(r.Context(), completion.PatchText)
	return h.store.CompleteWorkflowExecute(r.Context(), ticket, completion, func(_ string, scope []string, _ string) error {
		if patchErr != nil {
			return patchErr
		}
		return domain.CheckWorkflowWritePaths(scope, paths)
	})
}

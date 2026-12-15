package control

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

func (h handler) readWorkflowKnowledgeLayer(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	ticket, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Device ")
	if !ok {
		return nil, domain.Denied
	}
	var body domain.WorkflowKnowledgeReadInput
	if err := input(w, r, &body); err != nil {
		return nil, err
	}
	request := domain.WorkflowKnowledgeRequest(body)
	if request.ProjectID != r.PathValue("project_id") || request.RunID != r.PathValue("run_id") ||
		strconv.Itoa(request.Attempt) != r.PathValue("attempt") {
		return nil, domain.Invalid
	}
	layer, err := h.store.ReadWorkflowKnowledgeLayer(r.Context(), ticket, request)
	if err != nil {
		return nil, err
	}
	return struct {
		domain.WorkflowKnowledgeRequest
		LayerHash string `json:"layer_sha256"`
		Bytes     int    `json:"bytes"`
		Content   []byte `json:"content"`
	}{layer.WorkflowKnowledgeRequest, layer.LayerHash, layer.Bytes, []byte(layer.Text)}, nil
}

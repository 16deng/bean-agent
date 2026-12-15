package control

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) acceptWorkflowCombination(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	projectID, digest := r.PathValue("project_id"), r.PathValue("evidence_digest")
	revision, err := postgres.Revision(r.PathValue("revision"))
	if err != nil || !domain.ValidProjectID(projectID) || !domain.ValidDigest(digest) {
		return nil, domain.Invalid
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/plans/" + strconv.Itoa(revision) + "/combination-evidence/" + digest + "/accept"
	if r.URL.EscapedPath() != path {
		return nil, domain.Invalid
	}
	var body domain.WorkflowCombinationAcceptPayload
	if err := input(w, r, &body); err != nil {
		return nil, err
	}
	return h.store.AcceptWorkflowCombination(r.Context(), actor, domain.WorkflowCombinationAcceptRequest{
		ProjectID: projectID, PlanRevision: revision, PlanDigest: body.PlanDigest,
		CombinedPatchSHA256: body.CombinedPatchSHA256, EvidenceDigest: digest,
	})
}

package control

import (
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

func checkpointSeq(r *http.Request) (int64, error) {
	seq, err := domain.ParseEventCursor(r.PathValue("seq"))
	if err != nil || seq == 0 {
		return 0, domain.Invalid
	}
	return seq, nil
}

func (h handler) checkpoint(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	seq, err := checkpointSeq(r)
	if err != nil {
		return nil, err
	}
	return h.store.ApprovalCheckpoint(r.Context(), seq)
}

func (h handler) retryCheckpoint(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	seq, err := checkpointSeq(r)
	if err != nil {
		return nil, err
	}
	return h.store.RetryApprovalCheckpoint(r.Context(), actor, seq)
}

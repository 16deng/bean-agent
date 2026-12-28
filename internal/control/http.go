package control

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

type action func(http.ResponseWriter, *http.Request, string) (any, error)

type deviceTicketKey struct{}

func deviceTicketFromRequest(r *http.Request) string {
	ticket, _ := r.Context().Value(deviceTicketKey{}).(string)
	return ticket
}

type routeAccess int

const (
	accessOwnerMain routeAccess = iota
	accessWorker
	accessDevice
)

type handler struct {
	store         *postgres.Store
	keys          map[string][32]byte
	host          *project.Host
	admitWorkflow func(domain.WorkflowClaimScope) bool
}

func New(s *postgres.Store, owner, main, worker string, host *project.Host) (http.Handler, error) {
	return NewWithWorkflowAdmission(s, owner, main, worker, host, nil)
}

// NewWithWorkflowAdmission accepts a control-side policy backed by verified
// Harness profiles. A nil policy denies V2 discovery and claims.
func NewWithWorkflowAdmission(s *postgres.Store, owner, main, worker string, host *project.Host, admit func(domain.WorkflowClaimScope) bool) (http.Handler, error) {
	if len(owner) < 32 || len(main) < 32 || owner == main {
		return nil, errors.New("configure two distinct random tokens of at least 32 bytes")
	}
	h := handler{
		store: s,
		keys: map[string][32]byte{
			"owner": sha256.Sum256([]byte(owner)),
			"main":  sha256.Sum256([]byte(main)),
		},
		host: host, admitWorkflow: admit,
	}
	if worker != "" || host != nil {
		if len(worker) < 32 || worker == owner || worker == main {
			return nil, errors.New("configure a separate random worker token of at least 32 bytes")
		}
		h.keys["worker"] = sha256.Sum256([]byte(worker))
	}
	mux := http.NewServeMux()
	h.registerProjects(mux)
	h.registerWorkflowPlans(mux)
	h.registerWorkflowRuns(mux)
	h.registerWorkflowSessions(mux)
	h.registerWorkflowNotes(mux)
	h.registerBrain(mux)
	h.registerInbox(mux)
	h.registerAgentRuntime(mux)
	mux.HandleFunc("POST /v2/projects/{project_id}/eligible-runs", h.route(http.StatusOK, true, h.listWorkflowEligibleRuns))
	mux.HandleFunc("PUT /v2/projects/{project_id}/runs/{run_id}/claim", h.route(http.StatusOK, true, h.claimWorkflowExecute))
	mux.HandleFunc("PUT /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/review-claim", h.route(http.StatusOK, true, h.claimWorkflowReview))
	mux.HandleFunc("PUT /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/review-start", h.route(http.StatusOK, true, h.startWorkflowReview))
	mux.HandleFunc("PUT /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/review-heartbeat", h.route(http.StatusOK, true, h.heartbeatWorkflowReview))
	mux.HandleFunc("PUT /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/start", h.route(http.StatusOK, true, h.startWorkflowExecute))
	mux.HandleFunc("POST /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/execute-upstream-patches", h.route(http.StatusOK, true, h.readWorkflowExecuteUpstreamPatches))
	mux.HandleFunc("PUT /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/heartbeat", h.route(http.StatusOK, true, h.heartbeatWorkflowExecute))
	mux.HandleFunc("PUT /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/execute-retry", h.auth(http.StatusOK, h.retryWorkflowExecute))
	mux.HandleFunc("PUT /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/completion-requests/{key}", h.route(http.StatusOK, true, h.completeWorkflowExecute))
	mux.HandleFunc("PUT /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/review-completion-requests/{key}", h.route(http.StatusOK, true, h.completeWorkflowReview))
	mux.HandleFunc("POST /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/knowledge-reads", h.route(http.StatusOK, true, h.readWorkflowKnowledgeLayer))
	mux.HandleFunc("POST /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/execute-input-manifest", h.route(http.StatusOK, true, h.readWorkflowExecuteManifest))
	mux.HandleFunc("GET /v2/projects/{project_id}/deliveries/{delivery_id}", h.auth(http.StatusOK, h.workflowDelivery))
	mux.HandleFunc("GET /v2/projects/{project_id}/deliveries/{delivery_id}/work-note", h.auth(http.StatusOK, h.workflowWorkNote))
	mux.HandleFunc("POST /v2/projects/{project_id}/deliveries/{delivery_id}/accept", h.auth(http.StatusOK, h.acceptWorkflowDelivery))
	mux.HandleFunc("GET /v2/main", h.auth(http.StatusOK, h.mainStatus))
	mux.HandleFunc("POST /v2/main", h.auth(http.StatusOK, h.handoff))
	mux.HandleFunc("POST /v1/pairings", h.auth(201, h.pairDevice))
	mux.HandleFunc("POST /v1/pairings/redeem", h.redeemDevice)
	mux.HandleFunc("POST /v1/devices/{id}/revoke", h.auth(200, h.revokeDevice))
	return mux, nil
}

func jsonReply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func (h handler) auth(success int, fn action) http.HandlerFunc {
	return h.route(success, false, fn)
}
func (h handler) route(success int, worker bool, fn action) http.HandlerFunc {
	mode := accessOwnerMain
	if worker {
		mode = accessWorker
	}
	return h.serve(success, mode, fn)
}

func (h handler) deviceRoute(success int, fn action) http.HandlerFunc {
	return h.serve(success, accessDevice, fn)
}

func (h handler) serve(success int, mode routeAccess, fn action) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values("Authorization")
		if len(values) != 1 {
			jsonReply(w, 401, map[string]string{"error": "unauthenticated"})
			return
		}
		actor := ""
		if ticket, ok := strings.CutPrefix(values[0], "Device "); ok {
			identity, err := h.store.Device(r.Context(), ticket)
			if err == domain.InvalidDeviceTicket {
				jsonReply(w, 401, map[string]string{"error": string(domain.InvalidDeviceTicket)})
				return
			}
			if err != nil || identity.Thread != domain.Thread || identity.Role != "worker" || !domain.ValidRequestKey(identity.Device) {
				jsonReply(w, 501, map[string]string{"error": string(domain.Unavailable)})
				return
			}
			actor = "worker"
			if mode == accessOwnerMain {
				jsonReply(w, 403, map[string]string{"error": string(domain.Denied)})
				return
			}
			// Device-only routes recover the verified ticket for store-side
			// lockWorkflowDevice identity derivation.
			r = r.WithContext(context.WithValue(r.Context(), deviceTicketKey{}, ticket))
		} else {
			var err error
			actor, r, err = h.authenticate(r)
			if err != nil {
				jsonReply(w, 500, map[string]string{"error": "internal_error"})
				return
			}
			if actor == "" {
				jsonReply(w, 401, map[string]string{"error": "unauthenticated"})
				return
			}
			if mode == accessDevice || (actor == "worker") != (mode == accessWorker) {
				jsonReply(w, 403, map[string]string{"error": string(domain.Denied)})
				return
			}
		}
		v, err := fn(w, r, actor)
		if err != nil {
			code, msg := 500, "internal_error"
			var conflict *domain.BrainSyncConflict
			if errors.As(err, &conflict) {
				jsonReply(w, http.StatusConflict, map[string]any{"error": domain.Stale, "current": conflict.Current})
				return
			}
			var f domain.Fault
			if errors.As(err, &f) {
				msg = string(f)
				switch f {
				case domain.InvalidDeviceTicket:
					code = 401
				case domain.Invalid:
					code = 400
				case domain.Denied:
					code = 403
				case domain.Missing:
					code = 404
				case domain.AlreadyPaired, domain.ReviewRequired, domain.Unapproved, domain.Stale, domain.Pending, domain.Changed, domain.WrongState, domain.BadArtifact, domain.KeyConflict, domain.InUse, domain.WrongAttempt, domain.KnowledgeBudget, domain.LateArchived, domain.FollowBlocked, domain.FollowObservationBlocked:
					code = 409
				case domain.Unavailable:
					code = 501
				}
			}
			jsonReply(w, code, map[string]string{"error": msg})
			return
		}
		jsonReply(w, success, v)
	}
}
func input(w http.ResponseWriter, r *http.Request, out any) error {
	return limitedInput(w, r, out, 16384)
}

func limitedInput(w http.ResponseWriter, r *http.Request, out any, limit int64) error {
	b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if e != nil || !utf8.Valid(b) || strings.TrimSpace(string(b)) == "null" {
		return domain.Invalid
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if dec.Decode(out) != nil || dec.Decode(new(any)) != io.EOF {
		return domain.Invalid
	}
	return nil
}

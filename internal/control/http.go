package control

import (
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
type handler struct {
	store         *postgres.Store
	keys          map[string][32]byte
	host          *project.Host
	observer      *postgres.FollowObserver
	admitWorkflow func(domain.WorkflowClaimScope) bool
}

func New(s *postgres.Store, owner, main, worker string, host *project.Host) (http.Handler, error) {
	return NewWithFollowObserver(s, owner, main, worker, host, nil)
}

// NewWithFollowObserver accepts a separately provisioned local observer.
func NewWithFollowObserver(s *postgres.Store, owner, main, worker string, host *project.Host, observer *postgres.FollowObserver) (http.Handler, error) {
	return NewWithWorkflowAdmission(s, owner, main, worker, host, observer, nil)
}

// NewWithWorkflowAdmission accepts a control-side policy backed by verified
// Harness profiles. A nil policy denies V2 discovery and claims.
func NewWithWorkflowAdmission(s *postgres.Store, owner, main, worker string, host *project.Host, observer *postgres.FollowObserver, admit func(domain.WorkflowClaimScope) bool) (http.Handler, error) {
	if len(owner) < 32 || len(main) < 32 || owner == main {
		return nil, errors.New("configure two distinct random tokens of at least 32 bytes")
	}
	h := handler{
		store: s,
		keys: map[string][32]byte{
			"owner": sha256.Sum256([]byte(owner)),
			"main":  sha256.Sum256([]byte(main)),
		},
		host: host, observer: observer, admitWorkflow: admit,
	}
	if worker != "" || host != nil {
		if len(worker) < 32 || worker == owner || worker == main {
			return nil, errors.New("configure a separate random worker token of at least 32 bytes")
		}
		h.keys["worker"] = sha256.Sum256([]byte(worker))
	}
	mux := http.NewServeMux()
	h.registerProjectMarkdown(mux)
	h.registerWorkflowNotes(mux)
	h.registerWorkNotes(mux)
	h.registerProjects(mux)
	h.registerWorkflowPlans(mux)
	h.registerWorkflowRuns(mux)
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
	mux.HandleFunc("POST /v1/pairings", h.auth(201, h.pairDevice))
	mux.HandleFunc("POST /v1/pairings/redeem", h.redeemDevice)
	mux.HandleFunc("POST /v1/devices/{id}/revoke", h.auth(200, h.revokeDevice))
	mux.HandleFunc("POST /v1/plans/ledger/revisions", h.auth(201, h.draft))
	mux.HandleFunc("GET /v1/plans/ledger/revisions/{rev}", h.auth(200, h.plan))
	mux.HandleFunc("POST /v1/plans/ledger/revisions/{rev}/approve", h.auth(200, h.approve))
	mux.HandleFunc("GET /v1/threads/ledger/main", h.auth(200, h.mainStatus))
	mux.HandleFunc("POST /v1/threads/ledger/main", h.auth(200, h.handoff))
	mux.HandleFunc("PUT /v1/threads/ledger/follow-selections/{rev}", h.auth(200, h.selectFollow))
	mux.HandleFunc("POST /v1/threads/ledger/follow-claim", h.auth(200, h.claimFollow))
	mux.HandleFunc("GET /v1/threads/ledger/follow-presence", h.auth(200, h.followPresence))
	mux.HandleFunc("POST /v1/threads/ledger/comments", h.auth(201, h.comment))
	mux.HandleFunc("GET /v1/threads/ledger", h.auth(200, h.status))
	mux.HandleFunc("GET /v1/threads/ledger/events", h.auth(200, h.events))
	mux.HandleFunc("GET /v1/threads/ledger/checkpoints/{seq}", h.auth(200, h.checkpoint))
	mux.HandleFunc("POST /v1/threads/ledger/checkpoints/{seq}/retry", h.auth(200, h.retryCheckpoint))
	mux.HandleFunc("GET /v1/threads/ledger/comments", h.auth(200, h.comments))
	mux.HandleFunc("GET /v1/threads/ledger/native-sessions", h.auth(200, h.nativeSessions))
	mux.HandleFunc("GET /v1/threads/ledger/native-sessions/observation-authority", h.auth(200, h.nativeObservationAuthority))
	mux.HandleFunc("GET /v1/threads/ledger/native-sessions/{launch_id}", h.auth(200, h.nativeSession))
	mux.HandleFunc("PUT /v1/threads/ledger/native-sessions/{launch_id}", h.auth(200, h.observeNative))
	mux.HandleFunc("POST /v1/runs", h.auth(201, h.run))
	mux.HandleFunc("PUT /v1/threads/ledger/run-requests/{key}", h.auth(200, h.run))
	mux.HandleFunc("GET /v1/threads/ledger/pending-deliveries", h.auth(200, h.pendingDesk))
	mux.HandleFunc("GET /v1/threads/ledger/deliveries", h.auth(200, h.inbox))
	mux.HandleFunc("GET /v1/threads/ledger/deliveries/{run}", h.auth(200, h.inspect))
	mux.HandleFunc("GET /v1/threads/ledger/deliveries/{run}/attempts/{attempt}/late", h.auth(200, h.archiveVersions))
	mux.HandleFunc("GET /v1/threads/ledger/deliveries/{run}/attempts/{attempt}/late/{hash}", h.auth(200, h.archivedCode))
	mux.HandleFunc("GET /v1/threads/ledger/deliveries/{run}/review-input/{attempt}/{sha}", h.auth(200, h.reviewInput))
	mux.HandleFunc("POST /v1/threads/ledger/deliveries/{run}/review", h.auth(200, h.review))
	mux.HandleFunc("GET /v1/threads/ledger/deliveries/{run}/review", h.auth(200, h.reviewStatus))
	mux.HandleFunc("POST /v1/threads/ledger/deliveries/{run}/rework", h.auth(200, h.rework))
	mux.HandleFunc("GET /v1/threads/ledger/deliveries/{run}/versions", h.auth(200, h.reviewVersions))
	mux.HandleFunc("GET /v1/threads/ledger/deliveries/{run}/conflicts", h.auth(200, h.conflicts))
	mux.HandleFunc("GET /v1/threads/ledger/deliveries/{run}/conflicts/{attempt}/{sha}", h.auth(200, h.conflict))
	mux.HandleFunc("POST /v1/runs/{run}/accept", h.auth(200, h.accept))
	mux.HandleFunc("POST /v1/runs/{run}/attempts/{attempt}/retry", h.auth(200, h.retry))
	mux.HandleFunc("POST /v1/runs/{run}/claim", h.route(200, true, h.claim))
	mux.HandleFunc("POST /v1/runs/{run}/attempts/{attempt}/claim", h.route(200, true, h.claim))
	mux.HandleFunc("GET /v1/runs/{run}/attempts/{attempt}/knowledge/{hash}", h.route(200, true, h.knowledge))
	mux.HandleFunc("GET /v1/runs/{run}/attempts/{attempt}/knowledge/{hash}/layers/{level}", h.route(200, true, h.knowledgeLayer))
	mux.HandleFunc("GET /v1/runs/{run}/attempts/{attempt}/inputs", h.route(200, true, h.codingInputs))
	mux.HandleFunc("GET /v1/runs/{run}/attempts/{attempt}/inputs/manifest", h.route(200, true, h.codingInputManifest))
	mux.HandleFunc("POST /v1/runs/{run}/start", h.route(200, true, h.start))
	mux.HandleFunc("POST /v1/runs/{run}/attempts/{attempt}/start", h.route(200, true, h.start))
	mux.HandleFunc("POST /v1/runs/{run}/complete", h.route(200, true, h.complete))
	mux.HandleFunc("PUT /v1/runs/{run}/attempts/{attempt}/complete", h.route(200, true, h.result))
	mux.HandleFunc("POST /v1/runs/{run}/publish", h.route(200, true, h.publish))
	mux.HandleFunc("PUT /v1/runs/{run}/attempts/{attempt}/publish", h.route(200, true, h.publishResult))
	mux.HandleFunc("PUT /v1/runs/{run}/attempts/{attempt}/lost", h.auth(200, h.lost))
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
		} else {
			var err error
			actor, r, err = h.authenticate(r)
			if err != nil {
				jsonReply(w, 500, map[string]string{"error": "internal_error"})
				return
			}
		}
		if actor == "" {
			jsonReply(w, 401, map[string]string{"error": "unauthenticated"})
			return
		}
		if (actor == "worker") != worker {
			jsonReply(w, 403, map[string]string{"error": string(domain.Denied)})
			return
		}
		v, err := fn(w, r, actor)
		if err != nil {
			code, msg := 500, "internal_error"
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
				case domain.AlreadyPaired, domain.ReviewRequired, domain.Unapproved, domain.Stale, domain.Pending, domain.Changed, domain.WrongState, domain.BadArtifact, domain.KeyConflict, domain.WrongAttempt, domain.KnowledgeBudget, domain.LateArchived:
					code = 409
				case domain.FollowBlocked, domain.FollowObservationBlocked:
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
func (h handler) draft(w http.ResponseWriter, r *http.Request, a string) (any, error) {
	var s domain.DraftInput
	if e := input(w, r, &s); e != nil {
		return nil, e
	}
	return h.store.Draft(r.Context(), a, s)
}
func (h handler) plan(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	n, e := postgres.Revision(r.PathValue("rev"))
	if e != nil {
		return nil, e
	}
	return h.store.Plan(r.Context(), n)
}
func (h handler) approve(w http.ResponseWriter, r *http.Request, a string) (any, error) {
	if a != "owner" {
		return nil, domain.Denied
	}
	rev, e := postgres.Revision(r.PathValue("rev"))
	if e != nil {
		return nil, e
	}
	var b struct {
		Digest string `json:"sha256"`
	}
	if e = input(w, r, &b); e != nil || !domain.ValidDigest(b.Digest) {
		return nil, domain.Invalid
	}
	return h.store.Approve(r.Context(), a, domain.Selection{Revision: rev, Digest: b.Digest})
}
func (h handler) comment(w http.ResponseWriter, r *http.Request, a string) (any, error) {
	var b struct {
		Body string `json:"body"`
	}
	if e := input(w, r, &b); e != nil || strings.TrimSpace(b.Body) == "" || strings.ContainsRune(b.Body, 0) || len(b.Body) > 4096 {
		return nil, domain.Invalid
	}
	return map[string]string{"kind": "comment"}, h.store.Comment(r.Context(), a, b.Body)
}
func (h handler) status(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	return h.store.Status(r.Context())
}

func (h handler) run(w http.ResponseWriter, r *http.Request, a string) (any, error) {
	key := r.PathValue("key")
	if r.Method == http.MethodPut && !domain.ValidRequestKey(key) {
		return nil, domain.Invalid
	}
	var b domain.Selection
	if e := input(w, r, &b); e != nil || b.Revision < 1 || b.Revision > 2147483647 || !domain.ValidDigest(b.Digest) {
		return nil, domain.Invalid
	}
	return h.store.RequestRun(r.Context(), b, a, h.host, key)
}

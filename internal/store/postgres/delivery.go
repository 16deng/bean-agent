package postgres

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/16deng/bean-agent/internal/coding"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/jackc/pgx/v5"
)

func (s *Store) Bind(ctx context.Context, host *project.Host) error {
	t, e := s.Pool.Exec(ctx, "UPDATE bean_thread SET bound_root=$1 WHERE bound_root IS NULL OR bound_root=$1", host.Identity())
	if e == nil && t.RowsAffected() != 1 {
		return domain.Denied
	}
	return e
}
func event(ctx context.Context, tx pgx.Tx, rev, run int, kind, actor string) error {
	_, e := tx.Exec(ctx, "INSERT INTO bean_events(revision,run_id,kind,actor) VALUES($1,$2,$3,$4)", rev, run, kind, actor)
	return e
}
func lockThread(ctx context.Context, tx pgx.Tx) error {
	var id string
	if err := tx.QueryRow(ctx, "SELECT id FROM bean_thread FOR UPDATE").Scan(&id); err != nil {
		return err
	}
	return checkMainFence(ctx, tx)
}
func (s *Store) RequestRun(ctx context.Context, sel domain.Selection, actor string, host *project.Host, key string) (domain.Delivery, error) {
	var d domain.Delivery
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if e := lockThread(ctx, tx); e != nil {
			return e
		}
		// Replay the enqueue receipt even if work or approval has since advanced.
		// Only a fresh request may read the project or create an issue.
		if key != "" {
			var firstActor string
			var first domain.Selection
			var raw []byte
			e := tx.QueryRow(ctx, "SELECT actor,revision,plan_digest,receipt FROM bean_run_requests WHERE thread_id=$1 AND request_key=$2", domain.Thread, key).Scan(&firstActor, &first.Revision, &first.Digest, &raw)
			switch {
			case errors.Is(e, pgx.ErrNoRows):
			case e != nil:
				return e
			case actor != firstActor:
				return domain.Denied
			case sel != first:
				return domain.KeyConflict
			default:
				return json.Unmarshal(raw, &d)
			}
		}
		p, e := readPlan(ctx, tx, sel.Revision)
		if e != nil {
			return e
		}
		if e = p.Authorizes(sel); e != nil {
			return e
		}
		var uncertain bool
		if e = tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM bean_runs WHERE revision=$1 AND state IN ('needs_check','retry_ready','retry_preparing','retry_running'))", sel.Revision).Scan(&uncertain); e != nil {
			return e
		}
		if uncertain {
			return domain.WrongState
		}
		if host == nil {
			return domain.Unavailable
		}
		src, e := host.Read(p.Spec.Path)
		if e != nil {
			return domain.Pending
		}
		if p.Spec.Operation == coding.Operation {
			if !bytes.Equal(src, coding.Baseline) {
				return domain.Changed
			}
		} else if _, e = domain.EditHeading(src, p.Spec.Title); e != nil {
			return e
		}
		var id int
		if e = tx.QueryRow(ctx, "INSERT INTO bean_runs(revision,input_body,input_digest) VALUES ($1,$2,$3) RETURNING id", sel.Revision, src, domain.Hash(src)).Scan(&id); e != nil {
			return e
		}
		if _, e = tx.Exec(ctx, "INSERT INTO bean_issues(run_id) VALUES ($1)", id); e != nil {
			return e
		}
		if e = event(ctx, tx, sel.Revision, id, "queued", actor); e != nil {
			return e
		}
		result, e := lookup(ctx, tx, id)
		d = result.Delivery
		if e != nil || key == "" {
			return e
		}
		raw, e := json.Marshal(d)
		if e != nil {
			return e
		}
		_, e = tx.Exec(ctx, "INSERT INTO bean_run_requests(thread_id,request_key,actor,revision,plan_digest,run_id,receipt) VALUES ($1,$2,$3,$4,$5,$6,$7)", domain.Thread, key, actor, sel.Revision, sel.Digest, id, raw)
		return e
	})
	return d, err
}

type record struct {
	domain.Inspection
	active             bool
	archived           bool
	retried            bool
	knowledgeBytesUsed int
	boundRoot          string
}

func (v record) dbState(state string) string {
	if v.retried {
		return "retry_" + state
	}
	return state
}

func lookup(ctx context.Context, q queryer, id int) (record, error) {
	var v record
	v.Thread = domain.Thread
	var grade []byte
	var planDigest string
	err := q.QueryRow(ctx, `SELECT r.id,i.id,r.revision,r.state,i.state,r.input_digest,coalesce(r.candidate_digest,''),i.candidate_path,i.actual_path,i.write_state,coalesce(i.accepted_by,''),coalesce(i.accepted_digest,''),
  r.input_body,r.candidate,p.title,p.acceptor,p.output_path,(coalesce(t.active=p.revision,false) AND NOT i.archived AND p.approved_by IS NOT NULL),i.archived,p.source_path,p.operation,p.goal,p.suite_digest,p.knowledge_digest,r.test_result,coalesce(r.attempt_id,''),p.reviewer,p.follow,n.receipt,
  p.knowledge_manifest,p.digest,r.knowledge_bytes_used,COALESCE(t.bound_root,'')
  FROM bean_runs r JOIN bean_delivery_issues i ON i.run_id=r.id JOIN bean_context_specs p ON p.revision=r.revision
  LEFT JOIN bean_plan_note_receipts n ON n.revision=p.revision CROSS JOIN bean_thread t WHERE r.id=$1`, id).Scan(
		&v.Run, &v.Issue, &v.Revision, &v.RunState, &v.IssueState, &v.InputHash, &v.OutputHash, &v.CandidatePath,
		&v.ActualPath, &v.WriteState, &v.AcceptedBy, &v.AcceptedHash, &v.Input, &v.Candidate, &v.Spec.Title, &v.Spec.Acceptor,
		&v.Spec.Output, &v.active, &v.archived, &v.Spec.Path, &v.Spec.Operation, &v.Spec.Goal, &v.Spec.Suite, &v.Spec.KnowledgeHash,
		&grade, &v.Attempt, &v.Spec.Reviewer, &v.Spec.Follow, &v.KnowledgeSource, &v.KnowledgeManifest, &planDigest,
		&v.knowledgeBytesUsed, &v.boundRoot)
	if err == nil {
		err = bindManifest(&v.Spec, v.KnowledgeManifest, planDigest)
	}
	if err == nil && len(grade) > 0 {
		err = json.Unmarshal(grade, &v.Tests)
	}
	switch v.RunState {
	case "retry_ready":
		v.retried = true
	case "retry_preparing", "retry_running", "retry_succeeded":
		v.retried = true
		v.RunState = v.RunState[len("retry_"):]
	}
	if errors.Is(err, pgx.ErrNoRows) {
		err = domain.Missing
	}
	return v, err
}

// All single-project state transitions take the same lock as approvals. A new
// approval cannot slip between checking the active revision and issuing work.
func (s *Store) change(ctx context.Context, id int, fn func(pgx.Tx, record) error) (record, error) {
	var out record
	e := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if e := lockThread(ctx, tx); e != nil {
			return e
		}
		v, e := lookup(ctx, tx, id)
		if e != nil {
			return e
		}
		if e = fn(tx, v); e != nil {
			return e
		}
		out, e = lookup(ctx, tx, id)
		return e
	})
	return out, e
}
func (s *Store) Claim(ctx context.Context, id int, reserved string, host *project.Host) (domain.Work, error) {
	if reserved != "" && !domain.ValidRequestKey(reserved) {
		return domain.Work{}, domain.Invalid
	}
	v, e := s.change(ctx, id, func(tx pgx.Tx, v record) error {
		if !v.active {
			return domain.Unapproved
		}
		if v.RunState == "retry_ready" {
			if reserved == "" || reserved != v.Attempt {
				return domain.WrongAttempt
			}
			if err := retryFiles(host, v); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "UPDATE bean_runs SET state='retry_preparing' WHERE id=$1", id)
			return err
		}
		if reserved != "" {
			return domain.WrongState
		}
		if v.RunState != "queued" {
			return domain.WrongState
		}
		_, e := tx.Exec(ctx, "UPDATE bean_runs SET state='preparing',attempt_id=$2 WHERE id=$1", id, rand.Text())
		return e
	})
	return domain.Work{Run: v.Run, Attempt: v.Attempt, Spec: v.Spec, Input: v.Input, InputHash: v.InputHash,
		KnowledgeSource: v.KnowledgeSource, KnowledgeManifest: v.KnowledgeManifest}, e
}
func (s *Store) Start(ctx context.Context, id int, hash, attempt string, host *project.Host) (domain.Delivery, error) {
	if attempt != "" && !domain.ValidRequestKey(attempt) {
		return domain.Delivery{}, domain.Invalid
	}
	v, e := s.change(ctx, id, func(tx pgx.Tx, v record) error {
		if (attempt == "" && v.retried) || (attempt != "" && v.Attempt != attempt) {
			return domain.WrongAttempt
		}
		if !v.active {
			return domain.Unapproved
		}
		if v.RunState != "preparing" {
			return domain.WrongState
		}
		if hash != v.InputHash {
			return domain.BadArtifact
		}
		if v.retried {
			if e := retryFiles(host, v); e != nil {
				return e
			}
		}
		if _, e := tx.Exec(ctx, "UPDATE bean_runs SET state=$2 WHERE id=$1", id, v.dbState("running")); e != nil {
			return e
		}
		return event(ctx, tx, v.Revision, id, "started", "worker")
	})
	return v.Delivery, e
}
func (s *Store) Complete(ctx context.Context, id int, candidate []byte) (domain.Delivery, error) {
	return s.complete(ctx, id, candidate, "")
}

func (s *Store) complete(ctx context.Context, id int, candidate []byte, attempt string) (domain.Delivery, error) {
	original, err := lookup(ctx, s.Pool, id)
	if err != nil {
		return domain.Delivery{}, err
	}
	if (attempt == "" && original.retried) || (attempt != "" && original.Attempt != attempt) {
		return domain.Delivery{}, domain.WrongAttempt
	}
	if original.RunState != "running" {
		return domain.Delivery{}, domain.WrongState
	}
	var grade []byte
	if original.Spec.Operation == coding.Operation {
		if original.Spec.Suite != coding.SuiteHash() {
			return domain.Delivery{}, domain.BadArtifact
		}
		if !coding.Safe(candidate) {
			return domain.Delivery{}, domain.BadArtifact
		}
		red, e := coding.Test(ctx, original.Input)
		if e != nil {
			return domain.Delivery{}, e
		}
		green, e := coding.Test(ctx, candidate)
		if e != nil {
			return domain.Delivery{}, e
		}
		if red.Exit != 1 || green.Exit != 0 {
			return domain.Delivery{}, domain.BadArtifact
		}
		grade, _ = json.Marshal(coding.Checks{Before: red, After: green, Suite: original.Spec.Suite})
	}
	v, e := s.change(ctx, id, func(tx pgx.Tx, v record) error {
		if (attempt == "" && v.retried) || (attempt != "" && v.Attempt != attempt) {
			return domain.WrongAttempt
		}
		if v.RunState != "running" {
			return domain.WrongState
		}
		if v.Spec.Operation != coding.Operation {
			expect, e := domain.EditHeading(v.Input, v.Spec.Title)
			if e != nil || !bytes.Equal(expect, candidate) {
				return domain.BadArtifact
			}
		}
		if _, e := tx.Exec(ctx, "UPDATE bean_runs SET candidate=$1,candidate_digest=$2,state=$5,test_result=$4 WHERE id=$3", candidate, domain.Hash(candidate), id, grade, v.dbState("succeeded")); e != nil {
			return e
		}
		if _, e := tx.Exec(ctx, "UPDATE bean_issues SET state='awaiting_acceptance' WHERE run_id=$1", id); e != nil {
			return e
		}
		return event(ctx, tx, v.Revision, id, "delivered", "worker")
	})
	return v.Delivery, e
}
func (s *Store) Inspect(ctx context.Context, id int, host *project.Host) (domain.Inspection, error) {
	tx, e := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return domain.Inspection{}, e
	}
	defer tx.Rollback(ctx)
	v, e := lookup(ctx, tx, id)
	if e != nil {
		return v.Inspection, e
	}
	if v.archived {
		// Rework archives this metadata only after verifying the actual file.
		// Serve the exact historical bytes without depending on that path again.
		if v.WriteState == "written" && v.ActualPath == domain.CodingFile(v.Run) &&
			v.Candidate != nil && domain.Hash(v.Candidate) == v.OutputHash {
			v.File = v.Candidate
		}
	} else if host != nil && v.ActualPath != "" {
		if b, e := host.Read(v.ActualPath); e == nil && domain.Hash(b) == v.OutputHash {
			v.File = b
		}
	}
	rows, e := tx.Query(ctx, "SELECT "+checkColumns+`, COALESCE((SELECT digest FROM bean_late_results
		WHERE run_id=c.run_id AND attempt_id=c.previous_attempt ORDER BY id DESC LIMIT 1),'')
		FROM bean_retry_checks c WHERE run_id=$1 ORDER BY id`, id)
	if e != nil {
		return v.Inspection, e
	}
	defer rows.Close()
	for rows.Next() {
		var c domain.RetryCheck
		if err := rows.Scan(append(checkFields(&c), &c.ArchivedHash)...); err != nil {
			return v.Inspection, err
		}
		v.RetryChecks = append(v.RetryChecks, c)
	}
	if e = rows.Err(); e != nil {
		return v.Inspection, e
	}
	return v.Inspection, tx.Commit(ctx)
}
func (s *Store) Inbox(ctx context.Context) ([]int, error) {
	rows, e := s.Pool.Query(ctx, "SELECT id FROM bean_runs ORDER BY id")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	ids := []int{}
	for rows.Next() {
		var id int
		if e = rows.Scan(&id); e != nil {
			return nil, e
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
func (s *Store) Publish(ctx context.Context, id int, host *project.Host) (domain.Delivery, error) {
	return s.publish(ctx, id, host, "", "")
}

func (s *Store) publish(ctx context.Context, id int, host *project.Host, attempt, hash string) (domain.Delivery, error) {
	var result error
	v, e := s.change(ctx, id, func(tx pgx.Tx, v record) error {
		if attempt == "" && v.retried {
			return domain.WrongAttempt
		}
		if attempt != "" {
			if v.Attempt != attempt {
				return domain.WrongAttempt
			}
			if v.Spec.Operation != coding.Operation || v.OutputHash != hash {
				return domain.BadArtifact
			}
		}
		if !v.active {
			return domain.Unapproved
		}
		if v.RunState != "succeeded" {
			return domain.WrongState
		}
		if v.IssueState == "accepted" {
			return nil
		}
		if host == nil {
			return domain.Pending
		}
		path, state, candidate := "", "written", v.CandidatePath
		current, readErr := host.Read(v.Spec.Path)
		switch {
		case readErr == nil && v.Spec.Output == "" && bytes.Equal(current, v.Candidate):
			path = v.Spec.Path
		case readErr != nil:
			result = domain.Pending
		case domain.Hash(current) != v.InputHash:
			if e := s.recordConflict(ctx, tx, v, current); e != nil {
				return e
			}
			result = domain.Changed
		case v.Spec.Output == domain.VersionPath || v.Spec.Output == coding.OutputPath:
			dest := fmt.Sprintf("bean-deliveries/run-%d/%s", id, v.Spec.Path)
			if err := host.Publish(dest, v.Candidate); err == nil {
				path = dest
			} else {
				result = domain.Pending
			}
		default:
			result = domain.Pending // Existing user files have no exclusive write guarantee.
		}
		if result != nil {
			state = result.Error()
			dest := fmt.Sprintf("bean-candidates/run-%d/%s", id, v.Spec.Path)
			if host.Publish(dest, v.Candidate) == nil {
				candidate = dest
			}
		}
		_, e := tx.Exec(ctx, "UPDATE bean_issues SET actual_path=$1,write_state=$2,candidate_path=$3 WHERE run_id=$4", path, state, candidate, id)
		return e
	})
	if e == nil {
		e = result
	}
	if e == nil && attempt != "" {
		if host == nil || v.WriteState != "written" || v.ActualPath != domain.CodingFile(id) {
			return domain.Delivery{}, domain.Pending
		}
		original, err := host.Read(v.Spec.Path)
		if err != nil || !bytes.Equal(original, v.Input) {
			return domain.Delivery{}, domain.Changed
		}
		actual, err := host.Read(v.ActualPath)
		if err != nil || !bytes.Equal(actual, v.Candidate) || domain.Hash(actual) != hash {
			return domain.Delivery{}, domain.Changed
		}
	}
	return v.Delivery, e
}

// PublishResult acknowledges the bytes read at the approved path, including
// when a previous write has already been signed and its receipt is historical.
func (s *Store) PublishResult(ctx context.Context, id int, host *project.Host, attempt, hash string) (domain.WriteReceipt, error) {
	if !domain.ValidRequestKey(attempt) || !domain.ValidDigest(hash) {
		return domain.WriteReceipt{}, domain.Invalid
	}
	d, err := s.publish(ctx, id, host, attempt, hash)
	if err != nil {
		return domain.WriteReceipt{}, err
	}
	return domain.WriteReceipt{Run: d.Run, Attempt: d.Attempt, Hash: d.OutputHash, Path: d.ActualPath}, nil
}
func (s *Store) Accept(ctx context.Context, id int, hash, actor string, host *project.Host) (domain.Delivery, error) {
	v, e := s.change(ctx, id, func(tx pgx.Tx, v record) error {
		if actor != v.Spec.Acceptor {
			return domain.Denied
		}
		// A signed receipt is historical. Only a new acceptance needs a current approval.
		if v.IssueState == "accepted" {
			if hash != v.AcceptedHash {
				return domain.BadArtifact
			}
			return nil
		}
		if !v.active {
			return domain.Unapproved
		}
		if v.RunState != "succeeded" || v.ActualPath == "" || host == nil {
			return domain.Pending
		}
		if v.OutputHash != hash {
			return domain.BadArtifact
		}
		if err := requireReview(ctx, tx, v); err != nil {
			return err
		}
		b, e := host.Read(v.ActualPath)
		if e != nil || !bytes.Equal(b, v.Candidate) {
			return domain.Pending
		}
		if v.Spec.Output != "" {
			current, e := host.Read(v.Spec.Path)
			if e != nil || domain.Hash(current) != v.InputHash {
				return domain.Changed
			}
		}
		if _, e = tx.Exec(ctx, "UPDATE bean_issues SET state='accepted',accepted_by=$1,accepted_digest=$2 WHERE run_id=$3", actor, hash, id); e != nil {
			return e
		}
		return event(ctx, tx, v.Revision, id, "accepted", actor)
	})
	return v.Delivery, e
}

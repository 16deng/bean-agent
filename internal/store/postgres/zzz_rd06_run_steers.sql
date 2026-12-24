-- Stage 3 slice 5b: mid-run steering queue for one execute attempt.
-- Parent-row serialization (SELECT bean_v2_runs FOR UPDATE) bounds accepted
-- steers to ten; degraded rows are retained as fallback_queued.
CREATE TABLE run_steers (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project_id text NOT NULL REFERENCES bean_projects(project_id) ON DELETE CASCADE,
    run_id text NOT NULL REFERENCES bean_v2_runs(run_id) ON DELETE CASCADE,
    attempt int NOT NULL CHECK (attempt >= 1),
    issue_id text NOT NULL,
    actor text NOT NULL CHECK (actor IN ('owner', 'main')),
    content text NOT NULL CHECK (
        char_length(content) BETWEEN 1 AND 2000
        AND position(chr(0) in content) = 0
    ),
    status text NOT NULL CHECK (status IN (
        'queued', 'fallback_queued', 'written_to_pty', 'delivery_unknown'
    )),
    fallback_reason text NOT NULL DEFAULT '' CHECK (fallback_reason IN (
        '', 'run_ended', 'limit_reached', 'agent_blocked', 'worker_attached', 'unsafe_terminal'
    )),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    delivered_at timestamptz,
    CHECK ((status = 'fallback_queued') = (fallback_reason <> '')),
    CHECK ((status = 'written_to_pty') = (delivered_at IS NOT NULL)),
    FOREIGN KEY (project_id, issue_id) REFERENCES bean_v2_issues(project_id, issue_id) ON DELETE CASCADE
);

CREATE INDEX run_steers_attempt_idx ON run_steers (project_id, run_id, attempt, id);
CREATE INDEX run_steers_pending_idx ON run_steers (run_id, attempt, id) WHERE status = 'queued';

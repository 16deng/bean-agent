-- Stage 2 slice 4a: last reported agent status per execute run attempt.
-- Owned by the control plane and updated atomically with execute heartbeats.
CREATE TABLE bean_v2_run_status (
    run_id text PRIMARY KEY REFERENCES bean_v2_runs(run_id) ON DELETE CASCADE,
    attempt int NOT NULL CHECK (attempt >= 1),
    agent_state text NOT NULL CHECK (agent_state IN ('working', 'blocked', 'idle', 'done', 'unknown')),
    state_source text NOT NULL CHECK (state_source IN ('hook', 'pty', 'none')),
    summary text NOT NULL DEFAULT '' CHECK (char_length(summary) <= 160),
    attach_session text NOT NULL DEFAULT '' CHECK (char_length(attach_session) <= 64),
    pty_rows int NOT NULL DEFAULT 0 CHECK (pty_rows >= 0 AND pty_rows <= 500),
    pty_cols int NOT NULL DEFAULT 0 CHECK (pty_cols >= 0 AND pty_cols <= 1000),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX bean_v2_run_status_updated_idx ON bean_v2_run_status(updated_at DESC);

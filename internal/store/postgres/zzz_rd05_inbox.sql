-- Stage 3 slice 5a: human-decision Inbox with six-kind whitelist, active
-- deduplication and snooze state.
CREATE TABLE inbox_items (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project_id text NOT NULL REFERENCES bean_projects(project_id) ON DELETE CASCADE,
    issue_id text NOT NULL,
    kind text NOT NULL CHECK (kind IN (
        'approval_required', 'agent_blocked', 'awaiting_accept',
        'review_failed', 'run_failed', 'pr_attention'
    )),
    dedupe_key text NOT NULL CHECK (
        char_length(dedupe_key) BETWEEN 1 AND 200
        AND dedupe_key ~ '^[A-Za-z0-9:._-]+$'
    ),
    title text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 200),
    summary text NOT NULL DEFAULT '' CHECK (char_length(summary) <= 1000),
    status text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'snoozed', 'resolved')),
    snoozed_until timestamptz,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    resolved_at timestamptz,
    resolved_note text NOT NULL DEFAULT '' CHECK (char_length(resolved_note) <= 400),
    CHECK ((status = 'snoozed') = (snoozed_until IS NOT NULL)),
    CHECK ((status = 'resolved') = (resolved_at IS NOT NULL)),
    FOREIGN KEY (project_id, issue_id) REFERENCES bean_v2_issues(project_id, issue_id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX inbox_items_active_dedupe
    ON inbox_items (dedupe_key) WHERE status IN ('open', 'snoozed');

CREATE INDEX inbox_items_project_status_idx
    ON inbox_items (project_id, status, created_at DESC, id DESC);

CREATE TABLE bean_approval_checkpoints (
    event_seq bigint PRIMARY KEY REFERENCES bean_events(thread_seq),
    content bytea NOT NULL,
    digest text NOT NULL,
    state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','written','conflict')),
    actual_path text NOT NULL DEFAULT '',
    problem text NOT NULL DEFAULT '',
    retry_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((state = 'written') = (actual_path <> ''))
);

CREATE INDEX bean_approval_checkpoints_pending
    ON bean_approval_checkpoints(retry_at, event_seq) WHERE state = 'pending';

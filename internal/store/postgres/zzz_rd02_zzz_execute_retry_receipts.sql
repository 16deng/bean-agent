CREATE TABLE bean_v2_execute_retry_receipts (
    previous_run_id text PRIMARY KEY,
    issue_id text NOT NULL,
    previous_attempt int NOT NULL CHECK (previous_attempt >= 1),
    next_run_id text NOT NULL UNIQUE,
    next_attempt int NOT NULL CHECK (next_attempt::bigint = previous_attempt::bigint + 1),
    base_commit text NOT NULL CHECK (base_commit ~ '^([0-9a-f]{40}|[0-9a-f]{64})$'),
    stopped_evidence text NOT NULL CHECK (octet_length(stopped_evidence) BETWEEN 1 AND 512 AND btrim(stopped_evidence) <> ''),
    checked_by text NOT NULL CHECK (checked_by = 'owner'),
    checked_at timestamptz NOT NULL,
    FOREIGN KEY (previous_run_id, issue_id, previous_attempt) REFERENCES bean_v2_runs(run_id, issue_id, attempt),
    FOREIGN KEY (next_run_id, issue_id, next_attempt) REFERENCES bean_v2_runs(run_id, issue_id, attempt)
);

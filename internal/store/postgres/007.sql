ALTER TABLE bean_runs DROP CONSTRAINT bean_runs_state_check;
ALTER TABLE bean_runs ADD CHECK (state IN ('queued','preparing','running','needs_check','retry_ready','succeeded'));
CREATE TABLE bean_retry_checks (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id bigint NOT NULL REFERENCES bean_runs(id),
    previous_attempt text NOT NULL,
    next_attempt text NOT NULL UNIQUE,
    input_digest text NOT NULL,
    evidence text NOT NULL,
    checked_by text NOT NULL CHECK (checked_by = 'owner'),
    checked_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE(run_id, previous_attempt),
    CHECK (previous_attempt <> next_attempt)
);

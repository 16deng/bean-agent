-- A historical attempt may report more than one digest. These bytes never
-- become the current Run's result or an input to its acceptance tests.
CREATE TABLE bean_late_results (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id bigint NOT NULL,
    attempt_id text NOT NULL,
    digest text NOT NULL,
    source bytea NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY(run_id, attempt_id) REFERENCES bean_retry_checks(run_id, previous_attempt),
    UNIQUE(run_id, attempt_id, digest)
);

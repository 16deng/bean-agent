-- A readable report can be empty or contain non-text bytes. Missing files
-- have no observed bytes and are never entered here.
CREATE TABLE bean_conflicts (
    issue_id bigint NOT NULL REFERENCES bean_issues(id),
    run_id bigint NOT NULL REFERENCES bean_runs(id),
    attempt_id text NOT NULL,
    current_digest text NOT NULL,
    path text NOT NULL CHECK (path = 'reports/monthly.md'),
    base_digest text NOT NULL,
    candidate_digest text NOT NULL,
    base_bytes bytea NOT NULL,
    current_bytes bytea NOT NULL,
    candidate_bytes bytea NOT NULL,
    CHECK (octet_length(current_bytes) <= 8192 AND encode(sha256(current_bytes),'hex') = current_digest),
    CHECK (octet_length(base_bytes) <= 8192 AND encode(sha256(base_bytes),'hex') = base_digest),
    CHECK (octet_length(candidate_bytes) <= 8192 AND encode(sha256(candidate_bytes),'hex') = candidate_digest),
    PRIMARY KEY (run_id,attempt_id,current_digest)
);

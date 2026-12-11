CREATE TABLE bean_work_notes (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    issue_id bigint NOT NULL REFERENCES bean_issues(id),
    run_id bigint NOT NULL REFERENCES bean_runs(id),
    attempt_id text NOT NULL CHECK (attempt_id ~ '^[A-Za-z0-9_-]{1,96}$'),
    request_key text NOT NULL CHECK (request_key ~ '^[A-Za-z0-9_-]{1,96}$'),
    digest text NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
    markdown bytea NOT NULL CHECK (octet_length(markdown) BETWEEN 1 AND 8192),
    UNIQUE (run_id, attempt_id, request_key)
);

CREATE INDEX bean_work_notes_issue_page ON bean_work_notes (issue_id, id);

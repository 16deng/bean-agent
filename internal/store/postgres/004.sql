CREATE TABLE bean_run_requests (
    thread_id text NOT NULL REFERENCES bean_thread(id),
    request_key text NOT NULL CHECK (request_key ~ '^[A-Za-z0-9_-]{1,96}$'),
    actor text NOT NULL,
    revision integer NOT NULL REFERENCES bean_specs(revision),
    plan_digest text NOT NULL,
    run_id bigint NOT NULL UNIQUE REFERENCES bean_runs(id),
    receipt jsonb NOT NULL,
    PRIMARY KEY (thread_id, request_key)
);

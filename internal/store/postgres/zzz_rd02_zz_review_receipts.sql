CREATE TABLE bean_v2_review_receipts (
    run_id text PRIMARY KEY,
    issue_id text NOT NULL,
    attempt int NOT NULL CHECK (attempt > 1),
    delivery_id text NOT NULL,
    delivery_digest text NOT NULL CHECK (delivery_digest ~ '^[0-9a-f]{64}$'),
    completion_key text NOT NULL,
    payload_sha256 text NOT NULL CHECK (payload_sha256 ~ '^[0-9a-f]{64}$'),
    verdict text NOT NULL CHECK (verdict IN ('approved', 'rejected')),
    reason text NOT NULL CHECK (octet_length(reason) BETWEEN 1 AND 8192),
    worker_device text NOT NULL,
    archived boolean NOT NULL,
    recorded_at timestamptz NOT NULL,
    FOREIGN KEY (run_id, issue_id, attempt)
        REFERENCES bean_v2_runs(run_id, issue_id, attempt),
    FOREIGN KEY (issue_id, run_id, delivery_id, delivery_digest)
        REFERENCES bean_v2_runs(issue_id, run_id, target_delivery_id, target_delivery_sha256)
);

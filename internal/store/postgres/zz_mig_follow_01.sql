-- review_001.sql made bean_review_specs the underlying table.
-- Keep the older compatibility view projections unchanged.
ALTER TABLE bean_review_specs ADD COLUMN follow text NOT NULL DEFAULT ''
    CHECK (follow = '' OR (follow = 'verify_delivered_once_300s'
        AND operation = 'replace_first_heading_only'
        AND source_path = 'reports/monthly.md'
        AND output_path = 'bean-deliveries/run-{run_id}/reports/monthly.md'));

CREATE TABLE bean_follow_selections (
    revision integer PRIMARY KEY REFERENCES bean_review_specs(revision),
    plan_sha256 text NOT NULL CHECK (plan_sha256 ~ '^[0-9a-f]{64}$'),
    run_id bigint NOT NULL REFERENCES bean_runs(id),
    selected_by text NOT NULL CHECK (selected_by = 'owner'),
    UNIQUE (revision, plan_sha256, run_id)
);

CREATE TABLE bean_follow_receipts (
    revision integer PRIMARY KEY REFERENCES bean_follow_selections(revision),
    plan_sha256 text NOT NULL,
    run_id bigint NOT NULL,
    attempt_id text NOT NULL CHECK (attempt_id <> ''),
    candidate_sha256 text NOT NULL CHECK (candidate_sha256 ~ '^[0-9a-f]{64}$'),
    main_name text NOT NULL CHECK (main_name <> ''),
    main_epoch integer NOT NULL REFERENCES bean_main_terms(epoch),
    observation_source text NOT NULL CHECK (observation_source <> ''),
    checked_at timestamptz NOT NULL,
    FOREIGN KEY (revision, plan_sha256, run_id)
        REFERENCES bean_follow_selections(revision, plan_sha256, run_id)
);

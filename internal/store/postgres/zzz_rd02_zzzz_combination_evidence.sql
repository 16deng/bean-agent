CREATE TABLE bean_v2_combination_evidence (
    project_id text NOT NULL,
    plan_revision int NOT NULL,
    evidence_sha256 text NOT NULL CHECK (evidence_sha256 ~ '^[0-9a-f]{64}$'),
    evidence_json jsonb NOT NULL CHECK (jsonb_typeof(evidence_json) = 'object'),
    checks_passed boolean NOT NULL,
    recorded_by text NOT NULL CHECK (recorded_by = 'owner'),
    recorded_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, plan_revision, evidence_sha256),
    FOREIGN KEY (project_id, plan_revision) REFERENCES bean_v2_plans(project_id, revision)
);

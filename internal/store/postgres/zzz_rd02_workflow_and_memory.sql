CREATE TABLE bean_v2_plans (
    project_id text NOT NULL REFERENCES bean_projects(project_id),
    revision int NOT NULL CHECK (revision >= 1),
    digest text NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
    spec_json jsonb NOT NULL CHECK (jsonb_typeof(spec_json) = 'object'),
    status text NOT NULL CHECK (status IN ('draft', 'approved', 'superseded')),
    created_by text NOT NULL CHECK (created_by IN ('owner', 'main')),
    approved_by text CHECK (approved_by = 'owner'),
    approved_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, revision),
    CHECK ((approved_by IS NULL) = (approved_at IS NULL)),
    CHECK (status <> 'approved' OR approved_by IS NOT NULL)
);

CREATE UNIQUE INDEX bean_v2_plans_one_approved ON bean_v2_plans(project_id) WHERE status = 'approved';

CREATE TABLE bean_v2_issues (
    issue_id text PRIMARY KEY,
    project_id text NOT NULL,
    plan_revision int NOT NULL,
    issue_key text NOT NULL,
    parent_issue_key text,
    title text NOT NULL,
    role text NOT NULL,
    depends_on text[] NOT NULL DEFAULT '{}',
    write_paths text[] NOT NULL,
    checks_json jsonb NOT NULL CHECK (jsonb_typeof(checks_json) = 'array'),
    knowledge_manifest jsonb,
    current_delivery_id text,
    status text NOT NULL CHECK (status IN ('pending', 'ready', 'running', 'in_review', 'rework', 'awaiting_accept', 'accepted', 'needs_check')),
    FOREIGN KEY (project_id, plan_revision) REFERENCES bean_v2_plans(project_id, revision),
    UNIQUE (project_id, plan_revision, issue_key),
    UNIQUE (project_id, issue_id),
    FOREIGN KEY (project_id, plan_revision, parent_issue_key)
        REFERENCES bean_v2_issues(project_id, plan_revision, issue_key) DEFERRABLE INITIALLY DEFERRED,
    CHECK (parent_issue_key <> issue_key)
);

CREATE TABLE bean_v2_runs (
    run_id text PRIMARY KEY,
    issue_id text NOT NULL REFERENCES bean_v2_issues(issue_id),
    attempt int NOT NULL CHECK (attempt >= 1),
    kind text NOT NULL CHECK (kind IN ('execute', 'review')),
    idempotency_key text NOT NULL,
    request_payload_sha256 text NOT NULL CHECK (request_payload_sha256 ~ '^[0-9a-f]{64}$'),
    target_delivery_id text,
    target_delivery_sha256 text CHECK (target_delivery_sha256 ~ '^[0-9a-f]{64}$'),
    upstream_deliveries_json jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(upstream_deliveries_json) = 'array'),
    worker_device text,
    harness text,
    native_session_id text,
    tmux_target text,
    last_heartbeat_at timestamptz,
    status text NOT NULL CHECK (status IN ('queued', 'claimed', 'running', 'completed', 'failed', 'needs_check')),
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (issue_id, attempt),
    UNIQUE (issue_id, idempotency_key),
    UNIQUE (run_id, issue_id, attempt),
    UNIQUE (issue_id, run_id),
    UNIQUE (issue_id, run_id, target_delivery_id, target_delivery_sha256),
    CHECK ((target_delivery_id IS NULL) = (target_delivery_sha256 IS NULL)),
    CHECK ((kind = 'review') = (target_delivery_id IS NOT NULL))
);

CREATE TABLE bean_v2_deliveries (
    delivery_id text PRIMARY KEY,
    run_id text NOT NULL,
    issue_id text NOT NULL,
    attempt int NOT NULL,
    completion_key text NOT NULL,
    payload_sha256 text NOT NULL CHECK (payload_sha256 ~ '^[0-9a-f]{64}$'),
    patch_text text NOT NULL,
    patch_sha256 text NOT NULL CHECK (patch_sha256 ~ '^[0-9a-f]{64}$'),
    delivery_digest text NOT NULL CHECK (delivery_digest ~ '^[0-9a-f]{64}$'),
    checks_json jsonb NOT NULL,
    summary text NOT NULL,
    review_run_id text,
    review_verdict text CHECK (review_verdict IN ('approved', 'rejected')),
    review_reason text,
    reviewed_by text,
    accepted_by text,
    accepted_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (run_id, issue_id, attempt) REFERENCES bean_v2_runs(run_id, issue_id, attempt),
    FOREIGN KEY (issue_id, review_run_id, delivery_id, delivery_digest)
        REFERENCES bean_v2_runs(issue_id, run_id, target_delivery_id, target_delivery_sha256),
    UNIQUE (run_id, attempt),
    UNIQUE (issue_id, delivery_id),
    UNIQUE (issue_id, delivery_id, delivery_digest)
);

ALTER TABLE bean_v2_issues ADD FOREIGN KEY (issue_id, current_delivery_id)
    REFERENCES bean_v2_deliveries(issue_id, delivery_id);
ALTER TABLE bean_v2_runs ADD FOREIGN KEY (issue_id, target_delivery_id, target_delivery_sha256)
    REFERENCES bean_v2_deliveries(issue_id, delivery_id, delivery_digest);

CREATE TABLE bean_v2_notes (
    project_id text NOT NULL REFERENCES bean_projects(project_id),
    alias text NOT NULL,
    version int NOT NULL CHECK (version >= 1),
    content text NOT NULL CHECK (octet_length(content) <= 8192),
    sha256 text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    source_json jsonb NOT NULL,
    created_by text NOT NULL CHECK (created_by = 'owner'),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, alias, version),
    UNIQUE (project_id, alias, version, sha256)
);

CREATE TABLE bean_v2_shared_notes (
    project_id text NOT NULL,
    alias text NOT NULL,
    version int NOT NULL,
    sha256 text NOT NULL,
    PRIMARY KEY (project_id, alias, version, sha256),
    FOREIGN KEY (project_id, alias, version, sha256) REFERENCES bean_v2_notes(project_id, alias, version, sha256)
);

CREATE TABLE bean_v2_work_notes (
    note_id text PRIMARY KEY,
    project_id text NOT NULL,
    issue_id text NOT NULL,
    run_id text NOT NULL,
    body text NOT NULL CHECK (octet_length(body) <= 8192),
    created_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (project_id, issue_id) REFERENCES bean_v2_issues(project_id, issue_id),
    FOREIGN KEY (issue_id, run_id) REFERENCES bean_v2_runs(issue_id, run_id)
);

CREATE TABLE bean_v2_knowledge_reads (
    id bigserial PRIMARY KEY,
    run_id text NOT NULL REFERENCES bean_v2_runs(run_id),
    note_sha256 text NOT NULL CHECK (note_sha256 ~ '^[0-9a-f]{64}$'),
    level text NOT NULL CHECK (level IN ('title', 'summary', 'full')),
    layer_sha256 text NOT NULL CHECK (layer_sha256 ~ '^[0-9a-f]{64}$'),
    bytes_read int NOT NULL CHECK (bytes_read >= 0),
    created_at timestamptz NOT NULL DEFAULT now()
);

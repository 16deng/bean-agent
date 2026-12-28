-- Stage 1 slice 1: Runtime, Skill, named Agent bindings and per-issue session
-- tables, plus the backward-compatible columns needed by later slices.
--
-- Worker-reported Runtime config_json is non-sensitive metadata only. All
-- provider credentials stay on the worker host and never enter PostgreSQL.

CREATE TABLE bean_v2_runtimes (
    runtime_id text PRIMARY KEY CHECK (runtime_id ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    device text NOT NULL CHECK (device ~ '^[A-Za-z0-9_-]{1,96}$'),
    driver text NOT NULL CHECK (driver IN (
        'claude', 'codebuddy', 'codex', 'opencode', 'pi', 'agy', 'custom'
    )),
    display_name text NOT NULL CHECK (char_length(display_name) <= 128 AND char_length(btrim(display_name)) > 0),
    config_json jsonb NOT NULL DEFAULT '{}' CHECK (
        jsonb_typeof(config_json) = 'object' AND pg_column_size(config_json) <= 16384
    ),
    capabilities_json jsonb NOT NULL DEFAULT '{}' CHECK (
        jsonb_typeof(capabilities_json) = 'object' AND pg_column_size(capabilities_json) <= 16384
    ),
    orchestrator_disable_level text NOT NULL CHECK (
        orchestrator_disable_level IN ('hard', 'tool_filter', 'soft')
    ),
    status text NOT NULL DEFAULT 'online' CHECK (status IN ('online', 'offline', 'disabled')),
    last_seen_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX bean_v2_runtimes_device_idx ON bean_v2_runtimes (device, status);

CREATE TABLE bean_v2_skills (
    skill_id text PRIMARY KEY CHECK (skill_id ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    name text NOT NULL CHECK (char_length(name) <= 128 AND char_length(btrim(name)) > 0),
    description text NOT NULL DEFAULT '' CHECK (char_length(description) <= 500),
    skill_md text NOT NULL CHECK (octet_length(skill_md) BETWEEN 1 AND 65536),
    files_json jsonb NOT NULL DEFAULT '{}' CHECK (
        jsonb_typeof(files_json) = 'object' AND pg_column_size(files_json) <= 524288
    ),
    content_sha256 text NOT NULL CHECK (content_sha256 ~ '^[0-9a-f]{64}$'),
    revision int NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_by text NOT NULL CHECK (created_by = 'owner'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE bean_v2_agents (
    agent_id text PRIMARY KEY CHECK (agent_id ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    display_name text NOT NULL CHECK (char_length(display_name) <= 128 AND char_length(btrim(display_name)) > 0),
    scope text NOT NULL DEFAULT 'project' CHECK (scope IN ('project', 'global')),
    project_id text REFERENCES bean_projects(project_id) ON DELETE CASCADE,
    runtime_id text NOT NULL REFERENCES bean_v2_runtimes(runtime_id),
    model text NOT NULL CHECK (char_length(model) <= 128 AND char_length(btrim(model)) > 0),
    reasoning_effort text CHECK (reasoning_effort IN ('low', 'medium', 'high', 'max')),
    system_prompt text NOT NULL DEFAULT '' CHECK (octet_length(system_prompt) <= 32768),
    disable_native_orchestrator boolean NOT NULL DEFAULT true,
    allow_dispatch_subissues boolean NOT NULL DEFAULT false,
    read_only boolean NOT NULL DEFAULT false,
    session_policy text NOT NULL DEFAULT 'per_issue_warm' CHECK (
        session_policy IN ('per_issue_warm', 'fresh_per_run', 'long_lived')
    ),
    config_sha256 text NOT NULL CHECK (config_sha256 ~ '^[0-9a-f]{64}$'),
    enabled boolean NOT NULL DEFAULT true,
    created_by text NOT NULL CHECK (created_by = 'owner'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK (scope <> 'global' OR project_id IS NULL),
    CHECK (NOT (read_only AND allow_dispatch_subissues))
);

CREATE INDEX bean_v2_agents_runtime_idx ON bean_v2_agents (runtime_id) WHERE enabled;

CREATE TABLE bean_v2_agent_skills (
    agent_id text NOT NULL REFERENCES bean_v2_agents(agent_id) ON DELETE CASCADE,
    skill_id text NOT NULL REFERENCES bean_v2_skills(skill_id) ON DELETE RESTRICT,
    position int NOT NULL CHECK (position >= 0),
    PRIMARY KEY (agent_id, skill_id),
    UNIQUE (agent_id, position)
);

CREATE TABLE bean_v2_issue_sessions (
    project_id text NOT NULL,
    issue_id text NOT NULL,
    agent_id text NOT NULL REFERENCES bean_v2_agents(agent_id) ON DELETE CASCADE,
    runtime_id text NOT NULL REFERENCES bean_v2_runtimes(runtime_id),
    native_session_id text NOT NULL CHECK (char_length(native_session_id) <= 256 AND char_length(btrim(native_session_id)) > 0),
    config_sha256 text NOT NULL CHECK (config_sha256 ~ '^[0-9a-f]{64}$'),
    turn_count int NOT NULL DEFAULT 1 CHECK (turn_count >= 1),
    last_used_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (issue_id, agent_id),
    FOREIGN KEY (project_id, issue_id) REFERENCES bean_v2_issues(project_id, issue_id) ON DELETE CASCADE
);

ALTER TABLE bean_v2_plans
    ADD COLUMN plan_kind text NOT NULL DEFAULT 'formal' CHECK (plan_kind IN ('formal', 'quick')),
    ADD COLUMN quick_idempotency_key text CHECK (quick_idempotency_key ~ '^[A-Za-z0-9._:-]{1,128}$'),
    ADD COLUMN quick_payload_sha256 text CHECK (quick_payload_sha256 ~ '^[0-9a-f]{64}$'),
    ADD CONSTRAINT bean_v2_plans_quick_idempotency_check CHECK (
        (plan_kind = 'formal' AND quick_idempotency_key IS NULL AND quick_payload_sha256 IS NULL)
        OR (plan_kind = 'quick' AND quick_idempotency_key IS NOT NULL AND quick_payload_sha256 IS NOT NULL)
    );

DROP INDEX bean_v2_plans_one_approved;
CREATE UNIQUE INDEX bean_v2_plans_one_approved
    ON bean_v2_plans(project_id)
    WHERE status = 'approved' AND plan_kind = 'formal';

CREATE UNIQUE INDEX bean_v2_plans_quick_idem_idx
    ON bean_v2_plans(project_id, quick_idempotency_key)
    WHERE plan_kind = 'quick';

ALTER TABLE bean_v2_issues
    ADD COLUMN assigned_agent_id text REFERENCES bean_v2_agents(agent_id),
    ADD COLUMN reviewer_agent_id text REFERENCES bean_v2_agents(agent_id),
    ADD COLUMN approval_mode text NOT NULL DEFAULT 'strict' CHECK (approval_mode IN ('fast', 'strict')),
    ADD COLUMN write_scope text NOT NULL DEFAULT 'scoped',
    ADD CONSTRAINT bean_v2_issues_distinct_review_agent CHECK (
        assigned_agent_id IS NULL OR reviewer_agent_id IS NULL OR assigned_agent_id <> reviewer_agent_id
    ),
    ADD CONSTRAINT bean_v2_issues_write_scope_check CHECK (
        write_scope IN ('scoped', 'repo_worktree')
        AND (write_scope <> 'repo_worktree' OR (approval_mode = 'fast' AND cardinality(write_paths) = 0))
    );

ALTER TABLE bean_v2_runs
    ADD COLUMN target_agent_id text REFERENCES bean_v2_agents(agent_id),
    ADD COLUMN model_snapshot text,
    ADD COLUMN reasoning_effort_snapshot text CHECK (
        reasoning_effort_snapshot IN ('low', 'medium', 'high', 'max')
    ),
    ADD COLUMN agent_config_sha256 text CHECK (agent_config_sha256 ~ '^[0-9a-f]{64}$');

ALTER TABLE inbox_items
    ALTER COLUMN issue_id DROP NOT NULL,
    ADD COLUMN plan_revision int CHECK (plan_revision >= 1),
    ADD CONSTRAINT inbox_items_plan_fk
        FOREIGN KEY (project_id, plan_revision)
        REFERENCES bean_v2_plans(project_id, revision) ON DELETE CASCADE,
    ADD CONSTRAINT inbox_items_target_check CHECK (
        (kind = 'approval_required' AND ((issue_id IS NOT NULL) <> (plan_revision IS NOT NULL)))
        OR (kind <> 'approval_required' AND issue_id IS NOT NULL AND plan_revision IS NULL)
    );

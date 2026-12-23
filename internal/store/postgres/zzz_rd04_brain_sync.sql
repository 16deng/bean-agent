-- Stage 2 slice 4c: optimistic-locked central Brain snapshots per project.
-- The payload is a bounded JSON BrainSnapshot owned by internal/domain.
CREATE TABLE bean_v2_brain (
    project_id text PRIMARY KEY REFERENCES bean_projects(project_id) ON DELETE CASCADE,
    project_slug text NOT NULL DEFAULT '' CHECK (
        project_slug = '' OR (
            char_length(project_slug) <= 128
            AND project_slug ~ '^[a-z0-9][a-z0-9.-]*$'
            AND position('..' in project_slug) = 0
        )
    ),
    revision int NOT NULL CHECK (revision >= 1),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    payload jsonb NOT NULL CHECK (jsonb_typeof(payload) = 'object' AND pg_column_size(payload) <= 98304)
);

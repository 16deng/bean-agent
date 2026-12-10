ALTER TABLE bean_thread ADD COLUMN bound_root text;
ALTER TABLE bean_revisions ADD COLUMN output_path text NOT NULL DEFAULT ''
    CHECK (output_path IN ('', 'bean-deliveries/run-{run_id}/reports/monthly.md'));
ALTER TABLE bean_runs ADD COLUMN input_body bytea NOT NULL,
    ADD COLUMN input_digest text NOT NULL,
    ADD COLUMN state text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','preparing','running','succeeded')),
    ADD COLUMN candidate bytea,
    ADD COLUMN candidate_digest text;
CREATE TABLE bean_issues (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id bigint NOT NULL UNIQUE REFERENCES bean_runs(id),
    state text NOT NULL DEFAULT 'open' CHECK (state IN ('open','awaiting_acceptance','accepted')),
    write_state text NOT NULL DEFAULT 'pending',
    candidate_path text NOT NULL DEFAULT '',
    actual_path text NOT NULL DEFAULT '',
    accepted_by text,
    accepted_digest text,
    CHECK ((state='accepted') = (accepted_by IS NOT NULL AND accepted_digest IS NOT NULL))
);
ALTER TABLE bean_events ADD COLUMN run_id bigint REFERENCES bean_runs(id);

-- A BA-01 service cannot display an output_path. Its old table name exposes
-- only plans that it can present and approve in full.
ALTER TABLE bean_revisions RENAME TO bean_plan_revisions;
CREATE VIEW bean_revisions AS
    SELECT revision,title,acceptor,digest,approved_by,approved_at
    FROM bean_plan_revisions WHERE output_path='' WITH LOCAL CHECK OPTION;

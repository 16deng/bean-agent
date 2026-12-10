ALTER TABLE bean_plan_revisions DROP CONSTRAINT bean_revisions_output_path_check;
ALTER TABLE bean_plan_revisions ADD COLUMN source_path text NOT NULL DEFAULT 'reports/monthly.md',
    ADD COLUMN operation text NOT NULL DEFAULT 'replace_first_heading_only',
    ADD COLUMN goal text NOT NULL DEFAULT '',
    ADD COLUMN suite_digest text NOT NULL DEFAULT '',
    ADD CHECK ((operation='replace_first_heading_only' AND source_path='reports/monthly.md' AND output_path IN ('','bean-deliveries/run-{run_id}/reports/monthly.md') AND goal='' AND suite_digest='')
        OR (operation='repair_month_filter' AND source_path='ledger/range.go' AND output_path='bean-deliveries/run-{run_id}/ledger/range.go' AND goal<>'' AND suite_digest<>''));
ALTER TABLE bean_runs ADD COLUMN test_result jsonb;
ALTER TABLE bean_plan_revisions RENAME TO bean_specs;
CREATE VIEW bean_plan_revisions AS
    SELECT revision,title,acceptor,digest,approved_by,approved_at,output_path
    FROM bean_specs WHERE operation='replace_first_heading_only' WITH LOCAL CHECK OPTION;

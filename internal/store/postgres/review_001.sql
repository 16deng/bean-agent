-- Previous servers cannot show the reviewer or enforce its decision.
ALTER TABLE bean_task_specs RENAME TO bean_review_specs;
ALTER TABLE bean_review_specs ADD COLUMN reviewer text NOT NULL DEFAULT ''
    CHECK (reviewer='' OR (reviewer='owner' AND acceptor='main' AND operation='repair_month_filter'));
CREATE VIEW bean_task_specs AS
    SELECT revision,title,acceptor,digest,approved_by,approved_at,output_path,source_path,operation,goal,suite_digest,knowledge_digest,knowledge_text
    FROM bean_review_specs WHERE reviewer='' WITH LOCAL CHECK OPTION;
CREATE OR REPLACE VIEW bean_specs AS
    SELECT revision,title,acceptor,digest,approved_by,approved_at,output_path,source_path,operation,goal,suite_digest
    FROM bean_task_specs WHERE knowledge_digest='' WITH LOCAL CHECK OPTION;
CREATE TABLE bean_reviews (
    run_id bigint NOT NULL REFERENCES bean_runs(id),
    attempt_id text NOT NULL,
    candidate_digest text NOT NULL,
    reviewer text NOT NULL CHECK (reviewer='owner'),
    verdict text NOT NULL CHECK (verdict IN ('approved','changes_requested')),
    reason text NOT NULL CHECK (octet_length(reason) BETWEEN 1 AND 2000),
    evidence text NOT NULL CHECK (octet_length(evidence) BETWEEN 1 AND 2000),
    PRIMARY KEY (run_id,attempt_id,candidate_digest)
);

-- The original Issue is a single row throughout the review cycle. Retired
-- Runs retain their delivery fields as well as the receipt for replay.
CREATE TABLE bean_review_predecessors (
    old_run bigint PRIMARY KEY REFERENCES bean_runs(id), next_run bigint UNIQUE NOT NULL REFERENCES bean_runs(id),
    issue_id bigint NOT NULL REFERENCES bean_issues(id), old_attempt text NOT NULL, old_digest text NOT NULL,
    write_state text NOT NULL, candidate_path text NOT NULL, actual_path text NOT NULL,
    receipt jsonb NOT NULL, CHECK (old_run < next_run)
);
CREATE VIEW bean_delivery_issues AS
    SELECT id,run_id,state,write_state,candidate_path,actual_path,accepted_by,accepted_digest,false AS archived FROM bean_issues
    UNION ALL
    SELECT issue_id,old_run,'changes_requested',write_state,candidate_path,actual_path,NULL::text,NULL::text,true FROM bean_review_predecessors;

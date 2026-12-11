-- Keep manifests invisible to releases that cannot enforce their budget.
ALTER TABLE bean_review_specs RENAME TO bean_context_specs;
ALTER TABLE bean_context_specs ADD COLUMN knowledge_manifest jsonb
    CHECK (knowledge_manifest IS NULL OR
        (operation='repair_month_filter' AND knowledge_digest='' AND jsonb_typeof(knowledge_manifest)='object'));

CREATE VIEW bean_review_specs AS
    SELECT revision,title,acceptor,digest,approved_by,approved_at,output_path,source_path,operation,goal,
        suite_digest,knowledge_digest,knowledge_text,reviewer,follow
    FROM bean_context_specs WHERE knowledge_manifest IS NULL WITH LOCAL CHECK OPTION;
CREATE OR REPLACE VIEW bean_task_specs AS
    SELECT revision,title,acceptor,digest,approved_by,approved_at,output_path,source_path,operation,goal,
        suite_digest,knowledge_digest,knowledge_text
    FROM bean_review_specs WHERE reviewer='' WITH LOCAL CHECK OPTION;

ALTER TABLE bean_runs ADD COLUMN knowledge_bytes_used integer NOT NULL DEFAULT 0
    CHECK (knowledge_bytes_used BETWEEN 0 AND 8192);

-- Keep pinned plans out of older releases that cannot display their scope.
ALTER TABLE bean_specs RENAME TO bean_task_specs;
ALTER TABLE bean_task_specs
    ADD COLUMN knowledge_digest text NOT NULL DEFAULT '',
    ADD COLUMN knowledge_text text NOT NULL DEFAULT '',
    ADD CHECK ((knowledge_digest='' AND knowledge_text='') OR
        (operation='repair_month_filter' AND octet_length(knowledge_text) BETWEEN 1 AND 8192 AND
         knowledge_digest=encode(sha256(convert_to(knowledge_text,'UTF8')),'hex')));
CREATE VIEW bean_specs AS
    SELECT revision,title,acceptor,digest,approved_by,approved_at,output_path,source_path,operation,goal,suite_digest
    FROM bean_task_specs WHERE knowledge_digest='' WITH LOCAL CHECK OPTION;

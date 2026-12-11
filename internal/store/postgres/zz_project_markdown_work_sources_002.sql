ALTER TABLE bean_project_markdown_work_sources RENAME TO bean_project_markdown_sources;
ALTER TABLE bean_project_markdown_sources
    ADD COLUMN source_order integer NOT NULL DEFAULT 1 CHECK (source_order BETWEEN 1 AND 16),
    DROP CONSTRAINT bean_project_markdown_work_sources_pkey,
    ADD PRIMARY KEY (alias, version, source_order),
    ADD UNIQUE (alias, version, note_id);

-- The previous service can still read and publish provenance for a single source.
CREATE VIEW bean_project_markdown_work_sources AS
    SELECT s.alias, s.version, s.note_id, s.note_digest
    FROM bean_project_markdown_sources s
    WHERE s.source_order = 1 AND NOT EXISTS (
        SELECT FROM bean_project_markdown_sources other
        WHERE other.alias = s.alias AND other.version = s.version AND other.source_order > 1
    ) WITH LOCAL CHECK OPTION;

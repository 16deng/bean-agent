CREATE TABLE bean_project_markdown_work_sources (
    alias text COLLATE "C" NOT NULL,
    version integer NOT NULL,
    note_id bigint NOT NULL REFERENCES bean_work_notes(id),
    note_digest text NOT NULL CHECK (note_digest ~ '^[0-9a-f]{64}$'),
    PRIMARY KEY (alias, version),
    FOREIGN KEY (alias, version) REFERENCES bean_project_markdown(alias, version)
);

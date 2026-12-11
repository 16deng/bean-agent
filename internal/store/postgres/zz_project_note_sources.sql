-- Existing inline notes have no project document provenance.
CREATE TABLE bean_plan_note_sources (
    revision integer PRIMARY KEY REFERENCES bean_review_specs(revision),
    alias text COLLATE "C" NOT NULL,
    version integer NOT NULL,
    FOREIGN KEY (alias, version) REFERENCES bean_project_markdown(alias, version)
);

CREATE VIEW bean_plan_note_receipts AS
    SELECT s.revision, jsonb_build_object('alias', m.alias, 'version', m.version, 'sha256', m.digest) AS receipt
    FROM bean_plan_note_sources s JOIN bean_project_markdown m USING (alias, version);

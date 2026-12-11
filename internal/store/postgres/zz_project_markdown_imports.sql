ALTER TABLE bean_thread ADD COLUMN markdown_project_id uuid NOT NULL DEFAULT gen_random_uuid();

CREATE TABLE bean_project_markdown_imports (
    alias text COLLATE "C" NOT NULL,
    version integer NOT NULL,
    origin jsonb NOT NULL CHECK (jsonb_typeof(origin) = 'object'),
    export_digest text COLLATE "C" NOT NULL CHECK (export_digest ~ '^[0-9a-f]{64}$'),
    PRIMARY KEY (alias, version),
    FOREIGN KEY (alias, version) REFERENCES bean_project_markdown(alias, version)
);

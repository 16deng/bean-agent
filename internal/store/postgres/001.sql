CREATE TABLE bean_thread (
    id text PRIMARY KEY CHECK (id = 'ledger'),
    latest integer NOT NULL DEFAULT 0,
    active integer
);
INSERT INTO bean_thread (id) VALUES ('ledger');
CREATE TABLE bean_revisions (
    revision integer PRIMARY KEY CHECK (revision > 0),
    title text NOT NULL,
    acceptor text NOT NULL CHECK (acceptor IN ('main','owner')),
    digest text NOT NULL,
    approved_by text CHECK (approved_by = 'owner'),
    approved_at timestamptz,
    CHECK ((approved_by IS NULL) = (approved_at IS NULL))
);
ALTER TABLE bean_thread ADD FOREIGN KEY (active) REFERENCES bean_revisions(revision);
CREATE TABLE bean_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind text NOT NULL,
    revision integer REFERENCES bean_revisions(revision),
    actor text NOT NULL,
    detail text NOT NULL DEFAULT '',
    recorded_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE bean_runs (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    revision integer NOT NULL REFERENCES bean_revisions(revision)
);

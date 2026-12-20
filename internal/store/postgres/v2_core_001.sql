CREATE TABLE bean_v2_thread (
    id text PRIMARY KEY CHECK (id = 'main'),
    latest integer NOT NULL DEFAULT 0,
    bound_root text
);
INSERT INTO bean_v2_thread(id, latest) VALUES ('main', 0);

CREATE TABLE bean_v2_main_terms (
    epoch integer PRIMARY KEY CHECK (epoch > 0),
    name text NOT NULL,
    token_sha text UNIQUE NOT NULL CHECK (token_sha ~ '^[0-9a-f]{64}$'),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE bean_v2_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind text NOT NULL,
    actor text NOT NULL,
    detail text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

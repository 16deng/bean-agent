-- Credential digests are immutable. Epoch 1 is materialized with the first change.
CREATE TABLE bean_main_terms (
 epoch integer PRIMARY KEY CHECK (epoch > 0),
 name text NOT NULL,
 token_sha text UNIQUE NOT NULL CHECK (token_sha ~ '^[0-9a-f]{64}$')
);

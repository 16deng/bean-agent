-- Already claimed work from older servers can still use its original endpoint.
ALTER TABLE bean_runs ADD COLUMN attempt_id text UNIQUE;

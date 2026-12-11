ALTER TABLE bean_runs DROP CONSTRAINT bean_runs_state_check;
ALTER TABLE bean_runs ADD CHECK (state IN ('queued','preparing','running','needs_check','succeeded'));

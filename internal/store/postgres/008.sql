ALTER TABLE bean_runs DROP CONSTRAINT bean_runs_state_check;
-- Older services only recognize the original states. A legacy worker must
-- never get a write grant or submit bytes for a substitute attempt.
ALTER TABLE bean_runs ADD CHECK (state IN ('queued','preparing','running','needs_check','retry_ready',
    'retry_preparing','retry_running','retry_succeeded','succeeded'));

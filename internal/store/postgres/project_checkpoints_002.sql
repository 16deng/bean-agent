ALTER TABLE bean_approval_checkpoints RENAME TO bean_checkpoints;
ALTER INDEX bean_approval_checkpoints_pending RENAME TO bean_checkpoints_pending;

-- An older writer can continue processing approval checkpoints during an upgrade.
-- Only the new writer sees delivery decisions and their larger snapshots.
CREATE VIEW bean_approval_checkpoints AS
    SELECT c.event_seq,c.content,c.digest,c.state,c.actual_path,c.problem,c.retry_at
    FROM bean_checkpoints c
    WHERE EXISTS (SELECT FROM bean_events e WHERE e.thread_seq=c.event_seq AND e.kind='approved')
    WITH LOCAL CHECK OPTION;

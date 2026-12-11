-- Open applies this migration in one transaction. ALTER TABLE excludes
-- concurrent event writes through backfill, seeding, and trigger installation.
ALTER TABLE bean_events ADD COLUMN thread_seq bigint;
UPDATE bean_events SET thread_seq = id;
ALTER TABLE bean_events
    ALTER COLUMN thread_seq SET NOT NULL,
    ADD CONSTRAINT bean_events_thread_seq_positive CHECK (thread_seq > 0),
    ADD CONSTRAINT bean_events_thread_seq_key UNIQUE (thread_seq);

CREATE TABLE bean_event_clock (
    thread_id text PRIMARY KEY CHECK (thread_id = 'ledger'),
    seq bigint NOT NULL CHECK (seq >= 0)
);
INSERT INTO bean_event_clock (thread_id, seq)
SELECT 'ledger', COALESCE(MAX(thread_seq), 0) FROM bean_events;

CREATE FUNCTION bean_assign_event_cursor() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE bean_event_clock SET seq = seq + 1
    WHERE thread_id = 'ledger'
    RETURNING seq INTO STRICT NEW.thread_seq;
    RETURN NEW;
END;
$$;

CREATE TRIGGER bean_events_assign_cursor
BEFORE INSERT ON bean_events
FOR EACH ROW EXECUTE FUNCTION bean_assign_event_cursor();

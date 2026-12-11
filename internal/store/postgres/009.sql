-- Dispatchers of every supported version lock the discussion before inserting.
-- An older binary sharing this database may not recognize replacement states.
CREATE FUNCTION bean_require_resolved_revision() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM bean_runs WHERE revision = NEW.revision
               AND state IN ('needs_check', 'retry_ready', 'retry_preparing', 'retry_running')) THEN
        RAISE EXCEPTION 'revision has an unresolved execution' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER bean_guard_dispatch BEFORE INSERT ON bean_runs
FOR EACH ROW EXECUTE FUNCTION bean_require_resolved_revision();

CREATE TABLE bean_native_sessions (
    thread_id text NOT NULL REFERENCES bean_thread(id),
    launch_id text COLLATE "C" PRIMARY KEY CHECK (launch_id ~ '^native-[0-9a-f]{64}$'),
    cli text COLLATE "C" NOT NULL CHECK (cli ~ '^[A-Za-z0-9_-]{1,64}$'),
    pid integer NOT NULL CHECK (pid > 0),
    ready_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    exited_at timestamptz,
    exit_code integer CHECK (exit_code BETWEEN 0 AND 255),
    CHECK ((exited_at IS NULL) = (exit_code IS NULL))
);
CREATE INDEX bean_native_sessions_recent ON bean_native_sessions (thread_id, ready_at DESC, launch_id DESC);

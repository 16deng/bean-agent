CREATE TABLE bean_pairing_codes (
    hash text PRIMARY KEY CHECK (hash ~ '^[0-9a-f]{64}$'),
    thread_id text NOT NULL CHECK (thread_id = 'ledger'),
    device text NOT NULL CHECK (device ~ '^[A-Za-z0-9_-]{1,96}$'),
    generation text NOT NULL CHECK (generation ~ '^[0-9a-f]{64}$'),
    UNIQUE (thread_id, generation),
    UNIQUE (thread_id, device, generation),
    expires_at timestamptz NOT NULL,
    redeemed_at timestamptz,
    invalidated_at timestamptz,
    CHECK (redeemed_at IS NULL OR invalidated_at IS NULL)
);

CREATE UNIQUE INDEX bean_pending_device_pairing
    ON bean_pairing_codes (thread_id, device)
    WHERE redeemed_at IS NULL AND invalidated_at IS NULL;

CREATE TABLE bean_devices (
    hash text PRIMARY KEY CHECK (hash ~ '^[0-9a-f]{64}$'),
    thread_id text NOT NULL CHECK (thread_id = 'ledger'),
    device text NOT NULL CHECK (device ~ '^[A-Za-z0-9_-]{1,96}$'),
    paired_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    revoked_at timestamptz,
    generation text NOT NULL,
    UNIQUE (thread_id, device, generation),
    FOREIGN KEY (thread_id, device, generation)
        REFERENCES bean_pairing_codes (thread_id, device, generation)
);

CREATE UNIQUE INDEX bean_active_device
    ON bean_devices (thread_id, device) WHERE revoked_at IS NULL;

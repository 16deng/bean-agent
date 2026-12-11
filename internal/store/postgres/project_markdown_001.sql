CREATE TABLE bean_project_markdown (
    alias text COLLATE "C" NOT NULL CHECK (alias ~ '^[a-z][a-z0-9_-]{0,63}$'),
    version integer NOT NULL CHECK (version > 0),
    digest text COLLATE "C" NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
    content bytea NOT NULL CHECK (octet_length(content) BETWEEN 1 AND 8192),
    author text NOT NULL CHECK (author = 'owner'),
    PRIMARY KEY (alias, version),
    CHECK (digest = encode(sha256(content), 'hex'))
);

-- UTF-8 and Unicode nonblank validation are done without transforming the
-- bytes in Go, both before insert and after scanning a selected version.

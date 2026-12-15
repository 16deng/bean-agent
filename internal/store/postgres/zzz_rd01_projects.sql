CREATE TABLE IF NOT EXISTS bean_projects (
  project_id text PRIMARY KEY CHECK (project_id ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
  name text NOT NULL CHECK (length(btrim(name)) > 0 AND length(name) <= 128),
  git_remote text NOT NULL DEFAULT '' CHECK (length(git_remote) <= 512),
  initial_commit text NOT NULL CHECK (initial_commit ~ '^[0-9a-f]{40,64}$'),
  created_by text NOT NULL CHECK (created_by = 'owner'),
  created_at timestamptz NOT NULL DEFAULT now()
);

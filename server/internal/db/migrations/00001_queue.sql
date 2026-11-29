-- +goose Up
CREATE TABLE download_paths (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name text NOT NULL UNIQUE,
    path text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE downloads (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    ident text NOT NULL,
    source_url text NOT NULL,
    name text NOT NULL,
    size_bytes bigint NOT NULL CHECK (size_bytes >= 0),
    path_id bigint REFERENCES download_paths(id) ON DELETE SET NULL,
    status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','downloading','downloaded','uploading','completed','failed')),
    round integer NOT NULL DEFAULT 1 CHECK (round IN (1,2)),
    attempt integer NOT NULL DEFAULT 0,
    bytes_done bigint NOT NULL DEFAULT 0,
    error text NOT NULL DEFAULT '',
    failed_stage text NOT NULL DEFAULT '' CHECK (failed_stage IN ('','download','upload')),
    staging_file text NOT NULL DEFAULT '',
    dest_path text NOT NULL DEFAULT '',
    queued_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    finished_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX downloads_active_ident ON downloads(ident) WHERE status <> 'completed';
CREATE INDEX downloads_next ON downloads(status, queued_at, id);
CREATE TABLE sessions (
    token_hash text PRIMARY KEY,
    created_at timestamptz NOT NULL DEFAULT now(),
    refreshed_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    remember boolean NOT NULL,
    user_agent text NOT NULL
);
CREATE INDEX sessions_expiry ON sessions(expires_at);

-- +goose Down
DROP TABLE sessions, downloads, download_paths;

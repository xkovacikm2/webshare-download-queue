-- +goose Up
ALTER TABLE downloads ADD COLUMN source_host text NOT NULL DEFAULT 'webshare.cz';
DROP INDEX downloads_active_ident;
CREATE UNIQUE INDEX downloads_active_ident ON downloads(source_host, ident) WHERE status <> 'completed';

-- +goose Down
DROP INDEX downloads_active_ident;
CREATE UNIQUE INDEX downloads_active_ident ON downloads(ident) WHERE status <> 'completed';
ALTER TABLE downloads DROP COLUMN source_host;

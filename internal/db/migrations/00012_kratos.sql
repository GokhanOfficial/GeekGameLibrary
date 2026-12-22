-- Ory Kratos owns credentials and browser sessions (D34). Users are linked to
-- a Kratos identity by kratos_id; every other table keeps pointing at users.id,
-- so linking never touches user data. user_oidc_identities stays as the
-- read-only source for matching accounts from the former OIDC sign-in.

-- +goose Up
ALTER TABLE users ADD COLUMN kratos_id TEXT;                    -- NULL: not linked yet
CREATE UNIQUE INDEX users_kratos_id ON users (kratos_id);
ALTER TABLE users DROP COLUMN password_hash;
ALTER TABLE users DROP COLUMN password_changed_at;
DROP TABLE sessions;
DROP TABLE oidc_flows;

-- +goose Down
CREATE TABLE oidc_flows (
    token_hash BLOB    PRIMARY KEY,
    kind       TEXT    NOT NULL CHECK (kind IN ('auth', 'setup')),
    ciphertext BLOB    NOT NULL,
    expires_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX oidc_flows_expires_at ON oidc_flows (expires_at);
CREATE TABLE sessions (
    id           INTEGER PRIMARY KEY,
    token_hash   BLOB    NOT NULL UNIQUE,
    user_id      INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    user_agent   TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX sessions_user_id ON sessions (user_id);
CREATE INDEX sessions_expires_at ON sessions (expires_at);
ALTER TABLE users ADD COLUMN password_changed_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN password_hash TEXT NOT NULL DEFAULT '';
DROP INDEX users_kratos_id;
ALTER TABLE users DROP COLUMN kratos_id;

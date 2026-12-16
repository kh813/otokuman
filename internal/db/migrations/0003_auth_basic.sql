-- 0003_auth_basic.sql: Built-in HTTP Basic authentication password lock state.

CREATE TABLE IF NOT EXISTS auth_basic_credentials (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    enabled       INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    username      TEXT NOT NULL DEFAULT 'otokuman',
    password_hash TEXT NOT NULL DEFAULT '',
    updated_at    TEXT NOT NULL
);

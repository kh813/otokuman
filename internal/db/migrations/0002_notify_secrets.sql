-- 0002_notify_secrets.sql: Store Web UI-configured Webhook URLs in SQLite DB
-- (environment variables take precedence if set; UI displays masked URLs only).

CREATE TABLE IF NOT EXISTS notify_destination_secrets (
    destination_id TEXT PRIMARY KEY,
    webhook_url    TEXT NOT NULL,
    updated_at     TEXT NOT NULL
);

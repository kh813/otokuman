CREATE TABLE categories (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL UNIQUE,
  sort_order INTEGER NOT NULL DEFAULT 0
);

INSERT INTO categories (name, sort_order) VALUES
  ('外食・飲食', 10),
  ('交通', 20),
  ('買い物・日用品', 30),
  ('レジャー・宿泊', 40),
  ('サービス', 50),
  ('その他', 60);

CREATE TABLE vouchers (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  issuer TEXT NOT NULL,
  title TEXT NOT NULL,
  category_id INTEGER REFERENCES categories(id),
  kind TEXT NOT NULL CHECK (kind IN ('ticket','points','amount')),
  initial_amount INTEGER NOT NULL CHECK (initial_amount >= 0),
  remaining_amount INTEGER NOT NULL CHECK (remaining_amount >= 0),
  unit TEXT NOT NULL DEFAULT '円',
  valid_from TEXT,
  expires_at TEXT,
  code TEXT,
  code_format TEXT,
  conditions TEXT,
  memo TEXT,
  closed_at TEXT,
  close_reason TEXT CHECK (close_reason IN ('manually_used','abandoned') OR close_reason IS NULL),
  deleted_at TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE voucher_images (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  voucher_id INTEGER REFERENCES vouchers(id),
  path TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'front' CHECK (role IN ('front','back','other')),
  sha256 TEXT NOT NULL,
  ocr_json TEXT,
  ocr_model TEXT,
  created_at TEXT NOT NULL
);

CREATE TABLE usage_logs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  voucher_id INTEGER NOT NULL REFERENCES vouchers(id),
  entry_type TEXT NOT NULL CHECK (entry_type IN ('use','cancel','adjust')),
  delta INTEGER NOT NULL,
  cancel_of INTEGER REFERENCES usage_logs(id),
  used_at TEXT NOT NULL,
  note TEXT,
  created_at TEXT NOT NULL,
  CHECK ((entry_type = 'use' AND delta < 0 AND cancel_of IS NULL)
      OR (entry_type = 'cancel' AND delta > 0 AND cancel_of IS NOT NULL)
      OR (entry_type = 'adjust' AND delta <> 0 AND cancel_of IS NULL))
);

CREATE TABLE notification_log (
  voucher_id INTEGER NOT NULL REFERENCES vouchers(id),
  destination_id TEXT NOT NULL,
  days_before INTEGER NOT NULL,
  expires_at TEXT NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('pending','sent','skipped','failed')),
  attempt_count INTEGER NOT NULL DEFAULT 0,
  next_attempt_at TEXT,
  sent_at TEXT,
  last_error TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (voucher_id, destination_id, days_before, expires_at)
);

CREATE INDEX idx_vouchers_expires ON vouchers(expires_at) WHERE deleted_at IS NULL;
CREATE INDEX idx_vouchers_category ON vouchers(category_id);
CREATE INDEX idx_usage_voucher ON usage_logs(voucher_id, used_at);
CREATE INDEX idx_images_voucher ON voucher_images(voucher_id);
CREATE INDEX idx_notification_retry ON notification_log(status, next_attempt_at);
CREATE UNIQUE INDEX idx_usage_cancel_once ON usage_logs(cancel_of) WHERE cancel_of IS NOT NULL;

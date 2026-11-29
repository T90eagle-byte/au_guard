CREATE TABLE approvals (
  id TEXT PRIMARY KEY NOT NULL, actor_id TEXT NOT NULL, confirmer_id TEXT,
  tool_name TEXT NOT NULL, target_id TEXT NOT NULL,
  resolution_code TEXT NOT NULL CHECK(resolution_code IN ('investigated','false_positive','follow_up')),
  args_hash TEXT NOT NULL CHECK(length(args_hash)=64),
  status TEXT NOT NULL CHECK(status IN ('pending','confirmed','consumed','expired','cancelled')),
  created_at TEXT NOT NULL, expires_at TEXT NOT NULL,
  confirmed_at TEXT, consumed_at TEXT, canceled_by TEXT
);
CREATE TABLE idempotency_keys (
  actor_id TEXT NOT NULL, key TEXT NOT NULL, tool_name TEXT NOT NULL,
  args_hash TEXT NOT NULL CHECK(length(args_hash)=64),
  state TEXT NOT NULL CHECK(state='complete'),
  result_json TEXT NOT NULL, created_at TEXT NOT NULL,
  PRIMARY KEY(actor_id,key)
);
CREATE INDEX audit_created_idx ON audit(created_at);
CREATE INDEX approvals_status_expiry_idx ON approvals(status,expires_at);
CREATE TABLE review_actions (
  approval_id TEXT PRIMARY KEY NOT NULL REFERENCES approvals(id),
  event_id TEXT NOT NULL REFERENCES events(id),
  actor_id TEXT NOT NULL,
  resolution_code TEXT NOT NULL CHECK(resolution_code IN ('investigated','false_positive','follow_up')),
  created_at TEXT NOT NULL
);

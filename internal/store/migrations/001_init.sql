CREATE TABLE users (
  id            INTEGER PRIMARY KEY,
  oidc_sub      TEXT NOT NULL UNIQUE,
  name          TEXT NOT NULL,
  created_at    DATETIME NOT NULL,
  last_login_at DATETIME NOT NULL
);

CREATE TABLE sessions (
  token_hash TEXT PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  -- Raw OIDC ID token, sent back as id_token_hint on logout. Empty for
  -- non-OIDC logins (dev server).
  id_token   TEXT NOT NULL DEFAULT '',
  expires_at DATETIME NOT NULL
);
CREATE INDEX sessions_user ON sessions(user_id);

-- Watched issues and PRs. Never deleted: unwatching archives a row.
CREATE TABLE items (
  id             INTEGER PRIMARY KEY,
  node_id        TEXT NOT NULL UNIQUE,
  owner          TEXT NOT NULL,
  repo           TEXT NOT NULL,
  number         INTEGER NOT NULL,
  kind           TEXT NOT NULL CHECK (kind IN ('issue', 'pr')),
  title          TEXT NOT NULL,
  url            TEXT NOT NULL,
  state          TEXT NOT NULL,
  commits        INTEGER, -- PRs only: new commits are detected by the count delta
  last_checked   DATETIME NOT NULL,
  created_at     DATETIME NOT NULL,
  archived_at    DATETIME,
  archive_reason TEXT CHECK (archive_reason IN ('closed', 'merged', 'manual', 'gone')),
  CHECK ((archived_at IS NULL) = (archive_reason IS NULL))
);
CREATE INDEX items_archived_at ON items(archived_at);

-- App settings, editable on the settings page. Always exactly one row.
CREATE TABLE settings (
  id                    INTEGER PRIMARY KEY CHECK (id = 1),
  poll_interval_minutes INTEGER NOT NULL CHECK (poll_interval_minutes >= 1)
);
INSERT INTO settings (id, poll_interval_minutes) VALUES (1, 1);

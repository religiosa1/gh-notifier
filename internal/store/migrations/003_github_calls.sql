-- Recent GitHub API requests, for the polls page.
CREATE TABLE github_calls (
  id             INTEGER PRIMARY KEY AUTOINCREMENT, -- never reused, so the trim below works
  at             DATETIME NOT NULL,
  op             TEXT NOT NULL,                     -- poll or fetch
  items          TEXT NOT NULL,                     -- owner/repo#N, space-separated
  status         INTEGER NOT NULL,                  -- HTTP status; 0 if no response
  duration_ms    INTEGER NOT NULL,
  graphql_errors TEXT NOT NULL DEFAULT '',          -- one per line
  error          TEXT NOT NULL DEFAULT ''
);

-- Only the last 1000 are kept.
CREATE TRIGGER github_calls_trim AFTER INSERT ON github_calls BEGIN
  DELETE FROM github_calls WHERE id <= new.id - 1000;
END;

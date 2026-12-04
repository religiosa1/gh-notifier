# Agent notes

Watches GitHub issues/PRs, pushes updates to Gotify. Single user. Ruling
principle: simplicity, YAGNI. Patterns are shared with the `dictionary`
project (reqlog, OIDC auth, migrator, htmx setup): keep them in sync in
spirit.

## Workflow

- Commit directly on `main`, only when asked.
- Before committing: `make check` (tests and golangci-lint).
- UI changes: check in a browser via `go run ./cmd/devserver`, both desktop
  and ≤720px width.
- Deployment config is env-only (`GHN_*`), read in `internal/config`; update
  README's table and `deploy/env.example` with it. User-tunable settings
  (poll interval) live in the `settings` table and the settings page.

## Behavior

- Nothing is deleted: unwatching archives (`archived_at`, `archive_reason`).
- Auto-archive happens only on an OPEN → CLOSED/MERGED transition seen by a
  poll, so a restored closed item stays watched.
- A failed notification doesn't advance `last_checked`: the update is
  retried, possibly duplicated on notifiers that did succeed.
- Every GitHub GraphQL request is logged and stored in `github_calls` (last
  1000, trimmed by a trigger) via `github.Client.Record`, wired in
  `watcher.New`; shown on `/polls`.
- New notifiers implement `notify.Notifier` and format messages themselves;
  wire them in `config.LoadWatcher`.

## Frontend

- Server always renders full pages; htmx picks parts with `hx-select`.
- Everything must work without JS (progressive enhancement).
- htmx 4 gotchas: inheritance is explicit (`hx-boost:inherited`); 4xx/5xx
  are swapped; 204 is NOT swapped; fetch can't follow redirects to the
  identity provider (login/logout aren't boosted, auth redirects use
  `HX-Redirect`).
- Styling: one hand-written `static/app.css`, no CSS framework. Colours are
  variables; dark mode (`prefers-color-scheme`) only overrides them.
- Icons: `static/icons.svg` sprite, rendered with `{{icon "name"}}`.
- The type filter is a customizable select (`appearance: base-select`) with
  icons; browsers without it (Firefox for now) get a plain select.
- UI language: English.

## Data

- Migrations: append a new numbered file in `internal/store/migrations/`;
  never edit an applied one (`PRAGMA user_version` counts files).
- Timestamps are written in UTC.

## Logging

- Inside request handling, log with `reqlog.From(r.Context())`, not `slog`
  directly: it tags lines with the request ID.

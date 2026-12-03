# gh-notifier

Github watcher and notifier. Because github notifications are [shit](https://github.com/orgs/community/discussions/15747).

If you're a part of an org in github, you'll be drowned in noise. So this is a
small web service: you pick the issues and PRs you care about, it polls them
through the GitHub GraphQL API and pushes updates to
[gotify](https://gotify.net/) (or any other notifier implementing
`notify.Notifier`).

- Notifies on comments, reviews, new commits, force-pushes, close/reopen/merge
  by anyone but you (the token's owner).
- Watch an item by pasting its URL or `owner/repo#123`; the list has a
  fuzzy search over owner, repository and title, and a type filter.
- Nothing is deleted: unwatched items, and items archived automatically when
  they get closed or merged (or disappear from GitHub), move to the archive,
  where they can be restored. A restored closed item stays watched until you
  unwatch it, e.g. to follow comments after a merge.
- The polls page lists the last 1000 GitHub requests (status, latency,
  errors per item); the watched page warns when some of them failed. Each
  request is also logged.
- Single user: one GitHub token, one watch list. Login via OIDC, optionally
  restricted to a group.

Built to stay small: Go stdlib HTTP, SQLite (pure-Go driver), `html/template`
and htmx 4; works without JS. Everything is embedded into a single binary.

## GitHub token

The GraphQL API always needs a token, even for public data. Create a
[fine-grained personal access token](https://github.com/settings/personal-access-tokens/new):

- public repositories only: Repository access "Public repositories", no
  permissions to add (every token can read public repos);
- private repositories: pick their owner as "Resource owner" (one per token:
  you or one org), Repository access "All repositories" or "Only select
  repositories", then add "Issues" and "Pull requests" with Read-only access
  ("Metadata" read-only comes with them).

The token expires, so set a reminder; an expired one shows up as `HTTP 401`
in the logs.

## Running locally

Requires Go 1.27+. No cgo or C toolchain needed.

```sh
GHN_GITHUB_TOKEN=github_pat_... go run ./cmd/devserver
```

Open <http://127.0.0.1:8080> and log in with any name. The dev server polls
GitHub for real; without `GHN_GOTIFY_*` notifications are only logged. Data
goes to `dev.db`. It only listens on loopback: **don't deploy it**, anyone
can log in.

The real server additionally needs an OIDC client: callback URL
`<base URL>/auth/callback`, logout callback URL `<base URL>/`, and
optionally back-channel logout URL `<base URL>/auth/backchannel-logout`
(logging out at the provider then ends all of your app sessions; the provider
must be able to reach it):

```sh
GHN_BASE_URL=http://localhost:8080 GHN_OIDC_ISSUER=https://id.example.com \
GHN_OIDC_CLIENT_ID=... GHN_OIDC_CLIENT_SECRET=... \
GHN_GITHUB_TOKEN=... GHN_GOTIFY_URL=... GHN_GOTIFY_TOKEN=... \
go run .
```

Tests: `make test` (or `make check` for tests and lint); they need no network.

## Configuration

Environment variables:

| Variable                 | Default          | Notes                                            |
| ------------------------ | ---------------- | ------------------------------------------------ |
| `GHN_LISTEN_ADDR`        | `127.0.0.1:8080` |                                                  |
| `GHN_DB_PATH`            | `gh-notifier.db` | created and migrated on startup                  |
| `GHN_BASE_URL`           | required         | public URL; `https://` turns on `Secure` cookies |
| `GHN_OIDC_ISSUER`        | required         | must be reachable at startup                     |
| `GHN_OIDC_CLIENT_ID`     | required         |                                                  |
| `GHN_OIDC_CLIENT_SECRET` | required         |                                                  |
| `GHN_ALLOWED_GROUP`      |                  | only its members may log in; empty: anyone       |
| `GHN_GITHUB_TOKEN`       | required         | see [GitHub token](#github-token)                |
| `GHN_GOTIFY_URL`         |                  | Gotify is on when URL and token are set          |
| `GHN_GOTIFY_TOKEN`       |                  | application token                                |
| `GHN_GOTIFY_PRIORITY`    | `5`              |                                                  |

At least one notifier must be configured.

The settings page holds the poll interval (in minutes, default 1; stored in
the database) and a "Send test notification" button to check the notifiers.

## Deployment

```sh
make build   # CGO_ENABLED=0 go build -buildvcs=true -o gh-notifier .
```

The version is stamped from git (build from a checkout, build the package,
not files); `gh-notifier -version` prints it, the page footer shows it.

Example files in [`deploy/`](deploy):

- `gh-notifier.service`: systemd unit; the database lives in
  `/var/lib/gh-notifier`.
- `env.example`: goes to `/etc/gh-notifier/env`, readable by root only.
- `nginx.conf.example`: TLS reverse proxy. Keep `proxy_set_header Host $host`:
  the CSRF protection relies on it.

## License

gh-notifier is MIT licensed.

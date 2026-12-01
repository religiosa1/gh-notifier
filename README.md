# gh-notifier

Github watcher and notifier. Because github notifications are [shit](https://github.com/orgs/community/discussions/15747).

If you're a part of an org in github, you'll be drowned in noise. So this is a
simple script to poll issues and PRs through a graphql call with API and then
send it to [gotify](https://gotify.net/).

Polls via `gh api graphql`; stdlib-only Python ≥ 3.11.

```sh
gh-notifier watch https://github.com/owner/repo/pull/123   # or owner/repo#123
gh-notifier unwatch owner/repo#123
gh-notifier list
gh-notifier poll      # what the timer runs
gh-notifier test-ping # send a test Gotify notification
```

Notifies on comments, reviews, new commits, force-pushes, close/reopen/merge by
anyone but you. Closed/merged items are unwatched automatically.

Scheduling uses the systemd user timer shipped in `systemd/`, so the steps
below are Linux-only. The script itself runs anywhere `gh` and Python do; see
[macOS](#macos).

## Configuration

`$XDG_CONFIG_HOME/gh-notifier/config.toml` (create a dedicated Gotify app, use its token):

```toml
[gotify]
url = "https://gotify.example.com"
token = "AppToken"
priority = 5   # optional
```

State lives in `$XDG_STATE_HOME/gh-notifier/state.json`.

## Install

```sh
ln -s "$PWD/gh_notifier.py" ~/.local/bin/gh-notifier
cp systemd/gh-notifier.{service,timer} ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now gh-notifier.timer
```

To see logs: `journalctl --user -u gh-notifier`.

### Poll interval

Defaults to 1 minute. Override without touching the repo file:

```sh
systemctl --user edit gh-notifier.timer
```

```ini
[Timer]
OnUnitActiveSec=
OnUnitActiveSec=10min
```

The empty line resets the default; timer triggers are additive otherwise.

### macOS

No systemd; schedule `gh-notifier poll` with either:

- **cron**: `crontab -e`, then
  `* * * * * PATH=/opt/homebrew/bin:/usr/bin:/bin ~/.local/bin/gh-notifier poll`
  (cron's PATH is minimal and must include `gh`).
- **launchd**: a `~/Library/LaunchAgents/*.plist` with `ProgramArguments`
  set to `gh-notifier poll` and `StartInterval` in seconds, loaded via
  `launchctl load`. Same PATH caveat: set it in `EnvironmentVariables`.

XDG vars are usually unset there; paths fall back to `~/.config` and `~/.local/state`.
Better to set it though.

## License

gh-notifier is MIT licensed.

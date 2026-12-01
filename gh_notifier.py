#!/usr/bin/env python3
"""Watch GitHub issues/PRs and push their updates to Gotify."""

import argparse
import json
import os
import re
import subprocess
import sys
import tomllib
import urllib.error
import urllib.request
from datetime import UTC, datetime
from pathlib import Path

APP = "gh-notifier"
BATCH_SIZE = 50
TERMINAL_STATES = {"CLOSED", "MERGED"}


def xdg_dir(var: str, fallback: str) -> Path:
    base = os.environ.get(var)
    # XDG spec: relative paths are invalid and must be ignored
    if not base or not os.path.isabs(base):
        base = Path.home() / fallback
    return Path(base) / APP


CONFIG_PATH = xdg_dir("XDG_CONFIG_HOME", ".config") / "config.toml"
STATE_PATH = xdg_dir("XDG_STATE_HOME", ".local/state") / "state.json"

REF_RE = re.compile(
    r"^(?:https?://github\.com/)?([\w.-]+)/([\w.-]+)(?:#|/(?:issues|pull)/)(\d+)"
)

MARKDOWN_SPECIAL = re.compile(r"([!-/:-@\[-`{-~])")  # all ASCII punctuation

ISSUE_EVENT_TYPES = "ISSUE_COMMENT, CLOSED_EVENT, REOPENED_EVENT"
PR_EVENT_TYPES = (
    ISSUE_EVENT_TYPES
    + ", PULL_REQUEST_REVIEW, MERGED_EVENT, HEAD_REF_FORCE_PUSHED_EVENT"
)
ISSUE_EVENT_FIELDS = """
  __typename
  ... on IssueComment { author { login } body }
  ... on ClosedEvent { actor { login } }
  ... on ReopenedEvent { actor { login } }
"""
PR_EVENT_FIELDS = (
    ISSUE_EVENT_FIELDS
    + """
  ... on PullRequestReview { author { login } state body }
  ... on MergedEvent { actor { login } }
  ... on HeadRefForcePushedEvent { actor { login } }
"""
)
# $SINCE is swapped per alias: every watched item has its own last_checked.
ITEM_SELECTION = f"""
  ... on Issue {{
    __typename id number title url state repository {{ nameWithOwner }}
    timelineItems(since: $SINCE, first: 50, itemTypes: [{ISSUE_EVENT_TYPES}]) {{
      nodes {{ {ISSUE_EVENT_FIELDS} }}
    }}
  }}
  ... on PullRequest {{
    __typename id number title url state repository {{ nameWithOwner }}
    # NOTE: timeline `since` filters commits by committedDate, not push time,
    # so new commits are detected via the totalCount delta instead.
    commits(last: 20) {{
      totalCount
      nodes {{ commit {{ authors(first: 1) {{ nodes {{ user {{ login }} }} }} }} }}
    }}
    timelineItems(since: $SINCE, first: 50, itemTypes: [{PR_EVENT_TYPES}]) {{
      nodes {{ {PR_EVENT_FIELDS} }}
    }}
  }}
"""


class GitHubError(RuntimeError):
    pass


def now_iso() -> str:
    return datetime.now(UTC).strftime("%Y-%m-%dT%H:%M:%SZ")


def parse_ref(ref: str) -> tuple[str, str, int]:
    match = REF_RE.match(ref.strip())
    if not match:
        raise ValueError(
            f"not an issue/PR reference: {ref!r} (use a URL or owner/repo#123)"
        )
    owner, repo, number = match.groups()
    return owner, repo, int(number)


def ref_key(owner: str, repo: str, number: int) -> str:
    return f"{owner}/{repo}#{number}"


def graphql(query: str, variables: dict) -> tuple[dict, list]:
    proc = subprocess.run(
        ["gh", "api", "graphql", "--input", "-"],
        input=json.dumps({"query": query, "variables": variables}),
        capture_output=True,
        check=False,
        text=True,
    )
    # gh exits non-zero on partial errors too, but still prints the response
    try:
        response = json.loads(proc.stdout)
    except json.JSONDecodeError:
        raise GitHubError(
            f"gh api failed: {proc.stderr.strip() or proc.stdout.strip()}"
        )
    data, errors = response.get("data"), response.get("errors", [])
    if data is None:
        raise GitHubError(f"GraphQL error: {errors}")
    return data, errors


def load_state() -> dict:
    try:
        return json.loads(STATE_PATH.read_text())
    except FileNotFoundError:
        return {}


def save_state(state: dict) -> None:
    STATE_PATH.parent.mkdir(parents=True, exist_ok=True)
    tmp = STATE_PATH.with_suffix(".tmp")
    tmp.write_text(json.dumps(state, indent=2))
    os.replace(tmp, STATE_PATH)


def load_config() -> dict:
    try:
        config = tomllib.loads(CONFIG_PATH.read_text())
    except FileNotFoundError:
        raise SystemExit(f"config not found: {CONFIG_PATH}")
    gotify = config.get("gotify", {})
    if not gotify.get("url") or not gotify.get("token"):
        raise SystemExit(f"{CONFIG_PATH}: [gotify] url and token are required")
    return gotify


def push_gotify(gotify: dict, title: str, message: str, url: str | None = None) -> None:
    body = {
        "title": title,
        "message": message,
        "priority": gotify.get("priority", 5),
        "extras": {"client::display": {"contentType": "text/markdown"}},
    }
    if url:
        body["extras"]["client::notification"] = {"click": {"url": url}}
    request = urllib.request.Request(
        gotify["url"].rstrip("/") + "/message",
        data=json.dumps(body).encode(),
        headers={"Content-Type": "application/json", "X-Gotify-Key": gotify["token"]},
    )
    with urllib.request.urlopen(request, timeout=15):
        pass


def login(actor: dict | None) -> str:
    return (actor or {}).get("login") or "ghost"


def excerpt(text: str, limit: int = 140) -> str:
    text = " ".join(text.split())
    return text if len(text) <= limit else text[: limit - 1] + "…"


REVIEW_VERBS = {
    "APPROVED": "approved",
    "CHANGES_REQUESTED": "requested changes",
    "COMMENTED": "reviewed",
    "DISMISSED": "review dismissed",
}


def describe_event(event: dict) -> str | None:
    who = login(event.get("author") or event.get("actor"))
    match event["__typename"]:
        case "IssueComment":
            return f"{who}: {excerpt(event['body'])}"
        case "PullRequestReview":
            verb = REVIEW_VERBS.get(event["state"], event["state"].lower())
            body = excerpt(event["body"]) if event["body"].strip() else ""
            return f"{who} {verb}" + (f": {body}" if body else "")
        case "HeadRefForcePushedEvent":
            return f"force-pushed by {who}"
        case "ClosedEvent":
            return f"closed by {who}"
        case "ReopenedEvent":
            return f"reopened by {who}"
        case "MergedEvent":
            return f"merged by {who}"
    return None


def summarize(node: dict, viewer: str, prev_commits: int | None) -> list[str]:
    """Human-readable lines for activity by others since the last check."""
    events = [
        event
        for event in node["timelineItems"]["nodes"]
        if login(event.get("author") or event.get("actor")) != viewer
    ]
    # A merged PR emits both MergedEvent and ClosedEvent
    if any(event["__typename"] == "MergedEvent" for event in events):
        events = [event for event in events if event["__typename"] != "ClosedEvent"]
    lines = [line for event in events if (line := describe_event(event))]

    commits = node.get("commits")
    if commits and prev_commits is not None:
        new_count = commits["totalCount"] - prev_commits
        new_commits = commits["nodes"][-new_count:] if new_count > 0 else []
        foreign = sum(
            1
            for item in new_commits
            if all(
                (author["user"] or {}).get("login") != viewer
                for author in item["commit"]["authors"]["nodes"]
            )
        )
        if foreign:
            lines.insert(0, f"{foreign} new commit{'s' if foreign > 1 else ''}")
    return lines


def escape_markdown(text: str) -> str:
    # Neutralizes user text: e.g. ![](url) images get fetched on view, leaking IP
    return MARKDOWN_SPECIAL.sub(r"\\\1", text)


def format_notification(key: str, node: dict, lines: list[str]) -> tuple[str, str]:
    kind = "PR" if node["__typename"] == "PullRequest" else "ISSUE"
    link = f"[{escape_markdown(node['title'])}]({node['url']})"
    # Paragraph per line: single newlines collapse in markdown
    message = "\n\n".join([link, *map(escape_markdown, lines)])
    return f"{kind}: {key}", message


def make_entry(node: dict, checked_at: str) -> dict:
    entry = {
        "id": node["id"],
        "kind": "pr" if node["__typename"] == "PullRequest" else "issue",
        "title": node["title"],
        "url": node["url"],
        "last_checked": checked_at,
    }
    if "commits" in node:
        entry["commits"] = node["commits"]["totalCount"]
    return entry


def find_key(state: dict, ref: str) -> str | None:
    wanted = ref_key(*parse_ref(ref)).lower()
    return next((key for key in state if key.lower() == wanted), None)


def cmd_watch(args) -> int:
    owner, repo, number = parse_ref(args.ref)
    query = (
        "query($owner: String!, $repo: String!, $number: Int!, $since: DateTime!) {"
        "  repository(owner: $owner, name: $repo) { issueOrPullRequest(number: $number) {"
        + ITEM_SELECTION.replace("$SINCE", "$since")
        + "} } }"
    )
    checked_at = now_iso()
    data, _ = graphql(
        query, {"owner": owner, "repo": repo, "number": number, "since": checked_at}
    )
    node = (data.get("repository") or {}).get("issueOrPullRequest")
    if not node:
        print(f"not found: {args.ref}", file=sys.stderr)
        return 1
    if node["state"] in TERMINAL_STATES:
        print(f"already {node['state'].lower()}: {node['url']}", file=sys.stderr)
        return 1

    state = load_state()
    key = f"{node['repository']['nameWithOwner']}#{node['number']}"
    if key in state:
        print(f"already watching {key}")
        return 0
    state[key] = make_entry(node, checked_at)
    save_state(state)
    print(f"watching {key}: {node['title']}")
    return 0


def cmd_unwatch(args) -> int:
    state = load_state()
    key = find_key(state, args.ref)
    if key is None:
        print(f"not watched: {args.ref}", file=sys.stderr)
        return 1
    del state[key]
    save_state(state)
    print(f"unwatched {key}")
    return 0


def cmd_list(args) -> int:
    for key, entry in load_state().items():
        checked = datetime.fromisoformat(entry["last_checked"]).astimezone()
        print(
            f"{key:<40} {entry['kind']:<5} {checked:%Y-%m-%d %H:%M}  {entry['title']}"
        )
    return 0


def poll_batch(keys: list[str], state: dict, gotify: dict) -> int:
    """Poll one batch, mutating state. Returns the number of failed pushes."""
    var_defs = ", ".join(f"$id{i}: ID!, $since{i}: DateTime!" for i in range(len(keys)))
    aliases = "\n".join(
        f"n{i}: node(id: $id{i}) {{ {ITEM_SELECTION.replace('$SINCE', f'$since{i}')} }}"
        for i in range(len(keys))
    )
    variables = {}
    for i, key in enumerate(keys):
        variables[f"id{i}"] = state[key]["id"]
        variables[f"since{i}"] = state[key]["last_checked"]

    # Taken before the request: overlap may re-report an event, but never drops one
    checked_at = now_iso()
    data, errors = graphql(
        f"query({var_defs}) {{ viewer {{ login }} {aliases} }}", variables
    )
    viewer = data["viewer"]["login"]
    not_found = {
        e["path"][0] for e in errors if e.get("type") == "NOT_FOUND" and e.get("path")
    }

    failures = 0
    for i, key in enumerate(keys):
        entry, node = state[key], data.get(f"n{i}")
        if node is None:
            if f"n{i}" in not_found:
                print(f"{key}: no longer exists, unwatching", file=sys.stderr)
                del state[key]
            else:
                print(f"{key}: no data this round, will retry", file=sys.stderr)
            continue

        lines = summarize(node, viewer, entry.get("commits"))
        if lines:
            try:
                title, message = format_notification(key, node, lines)
                push_gotify(gotify, title, message, node["url"])
            except (urllib.error.URLError, OSError) as e:
                # last_checked not advanced, so this gets retried next run
                print(f"{key}: gotify push failed: {e}", file=sys.stderr)
                failures += 1
                continue
            print(f"{key}: notified ({len(lines)} updates)")

        if node["state"] in TERMINAL_STATES:
            print(f"{key}: {node['state'].lower()}, unwatching")
            del state[key]
        else:
            state[key] = make_entry(node, checked_at)
    return failures


def cmd_poll(args) -> int:
    gotify = load_config()
    state = load_state()
    keys = list(state)
    failures = 0
    for start in range(0, len(keys), BATCH_SIZE):
        failures += poll_batch(keys[start : start + BATCH_SIZE], state, gotify)
        save_state(state)
    return 1 if failures else 0


def cmd_test_ping(args) -> int:
    gotify = load_config()
    try:
        push_gotify(gotify, f"{APP} test", "Test notification from gh-notifier.")
    except (urllib.error.URLError, OSError) as e:
        print(f"gotify push failed: {e}", file=sys.stderr)
        return 1
    print(f"test notification sent to {gotify['url']}")
    return 0


def main() -> int:
    parser = argparse.ArgumentParser(prog=APP, description=__doc__)
    sub = parser.add_subparsers(required=True)
    for name, func, help_text in [
        ("watch", cmd_watch, "start watching an issue/PR"),
        ("unwatch", cmd_unwatch, "stop watching an issue/PR"),
    ]:
        cmd = sub.add_parser(name, help=help_text)
        cmd.add_argument("ref", help="issue/PR URL or owner/repo#123")
        cmd.set_defaults(func=func)
    sub.add_parser("list", help="list watched items").set_defaults(func=cmd_list)
    sub.add_parser("poll", help="check for updates and notify").set_defaults(
        func=cmd_poll
    )
    sub.add_parser("test-ping", help="send a test Gotify notification").set_defaults(
        func=cmd_test_ping
    )

    args = parser.parse_args()
    try:
        return args.func(args)
    except (ValueError, GitHubError) as e:
        print(f"error: {e}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())

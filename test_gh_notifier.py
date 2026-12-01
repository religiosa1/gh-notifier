"""Self-check: python test_gh_notifier.py"""

from gh_notifier import escape_markdown, format_notification, parse_ref, summarize


def test_parse_ref():
    assert parse_ref("cli/cli#42") == ("cli", "cli", 42)
    assert parse_ref("https://github.com/a-b/c.d/pull/7/files") == ("a-b", "c.d", 7)
    assert parse_ref("https://github.com/o/r/issues/3#issuecomment-1") == ("o", "r", 3)
    try:
        parse_ref("nonsense")
    except ValueError:
        pass
    else:
        raise AssertionError("expected ValueError")


def test_summarize():
    node = {
        "timelineItems": {
            "nodes": [
                {
                    "__typename": "IssueComment",
                    "author": {"login": "me"},
                    "body": "mine",
                },
                {
                    "__typename": "IssueComment",
                    "author": {"login": "alice"},
                    "body": "hi\n there",
                },
                {
                    "__typename": "PullRequestReview",
                    "author": {"login": "bob"},
                    "state": "APPROVED",
                    "body": "",
                },
                {"__typename": "MergedEvent", "actor": {"login": "bob"}},
                {"__typename": "ClosedEvent", "actor": {"login": "bob"}},
            ]
        },
        "commits": {
            "totalCount": 5,
            "nodes": [
                {"commit": {"authors": {"nodes": [{"user": {"login": "x"}}]}}},
                {"commit": {"authors": {"nodes": [{"user": {"login": "me"}}]}}},
                {"commit": {"authors": {"nodes": [{"user": None}]}}},
            ],
        },
    }
    assert summarize(node, "me", prev_commits=3) == [
        "1 new commit",
        "alice: hi there",
        "bob approved",
        "merged by bob",
    ]
    assert summarize(node, "me", prev_commits=5)[0] == "alice: hi there"


if __name__ == "__main__":
    test_parse_ref()
    test_summarize()
    print("ok")


def test_format_notification():
    node = {
        "__typename": "PullRequest",
        "title": "Fix the thing",
        "url": "https://github.com/o/r/pull/1",
    }
    title, message = format_notification("o/r#1", node, ["alice: hi", "merged by bob"])
    assert title == "PR: o/r#1"
    assert message == (
        "[Fix the thing](https://github.com/o/r/pull/1)\n\nalice\\: hi\n\nmerged by bob"
    )
    title, _ = format_notification("o/r#2", {**node, "__typename": "Issue"}, [])
    assert title == "ISSUE: o/r#2"


def test_escape_markdown():
    assert escape_markdown("![x](http://e/a.png) *b* <i>") == (
        r"\!\[x\]\(http\:\/\/e\/a\.png\) \*b\* \<i\>"
    )

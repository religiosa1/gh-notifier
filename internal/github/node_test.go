package github

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestParseRef(t *testing.T) {
	cases := []struct {
		ref    string
		owner  string
		repo   string
		number int
	}{
		{"cli/cli#42", "cli", "cli", 42},
		{"https://github.com/a-b/c.d/pull/7/files", "a-b", "c.d", 7},
		{"https://github.com/o/r/issues/3#issuecomment-1", "o", "r", 3},
	}
	for _, c := range cases {
		owner, repo, number, err := ParseRef(c.ref)
		if err != nil || owner != c.owner || repo != c.repo || number != c.number {
			t.Errorf("ParseRef(%q) = %q, %q, %d, %v", c.ref, owner, repo, number, err)
		}
	}
	if _, _, _, err := ParseRef("nonsense"); err == nil {
		t.Error("ParseRef(nonsense): expected an error")
	}
}

func TestSummarize(t *testing.T) {
	var node Node
	err := json.Unmarshal([]byte(`{
		"__typename": "PullRequest",
		"timelineItems": {"nodes": [
			{"__typename": "IssueComment", "author": {"login": "me"}, "body": "mine"},
			{"__typename": "IssueComment", "author": {"login": "alice"}, "body": "hi\n there"},
			{"__typename": "PullRequestReview", "author": {"login": "bob"}, "state": "APPROVED", "body": ""},
			{"__typename": "MergedEvent", "actor": {"login": "bob"}},
			{"__typename": "ClosedEvent", "actor": {"login": "bob"}}
		]},
		"commits": {"totalCount": 5, "nodes": [
			{"commit": {"authors": {"nodes": [{"user": {"login": "x"}}]}}},
			{"commit": {"authors": {"nodes": [{"user": {"login": "me"}}]}}},
			{"commit": {"authors": {"nodes": [{"user": null}]}}}
		]}
	}`), &node)
	if err != nil {
		t.Fatal(err)
	}
	three, five := 3, 5
	want := []string{"1 new commit", "alice: hi there", "bob approved", "merged by bob"}
	if got := Summarize(&node, "me", &three); !slices.Equal(got, want) {
		t.Errorf("Summarize = %q, want %q", got, want)
	}
	if got := Summarize(&node, "me", &five); got[0] != "alice: hi there" {
		t.Errorf("no new commits: got %q", got)
	}
	if got := Summarize(&node, "me", nil); got[0] != "alice: hi there" {
		t.Errorf("unknown previous count: got %q", got)
	}
}

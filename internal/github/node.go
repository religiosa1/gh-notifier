package github

import (
	"fmt"
	"slices"
	"strings"
)

const (
	issueEventTypes = "ISSUE_COMMENT, CLOSED_EVENT, REOPENED_EVENT"
	prEventTypes    = issueEventTypes + ", PULL_REQUEST_REVIEW, MERGED_EVENT, HEAD_REF_FORCE_PUSHED_EVENT"

	issueEventFields = `
  __typename
  ... on IssueComment { author { login } body }
  ... on ClosedEvent { actor { login } }
  ... on ReopenedEvent { actor { login } }
`
	prEventFields = issueEventFields + `
  ... on PullRequestReview { author { login } state body }
  ... on MergedEvent { actor { login } }
  ... on HeadRefForcePushedEvent { actor { login } }
`
)

// itemSelection is the field selection for an issue or PR. $SINCE is
// replaced per item: every watched item has its own last_checked.
var itemSelection = `
  ... on Issue {
    __typename id number title url state repository { owner { login } name }
    timelineItems(since: $SINCE, first: 50, itemTypes: [` + issueEventTypes + `]) {
      nodes { ` + issueEventFields + ` }
    }
  }
  ... on PullRequest {
    __typename id number title url state repository { owner { login } name }
    # NOTE: timeline since filters commits by committedDate, not push time,
    # so new commits are detected via the totalCount delta instead.
    commits(last: 20) {
      totalCount
      nodes { commit { authors(first: 1) { nodes { user { login } } } } }
    }
    timelineItems(since: $SINCE, first: 50, itemTypes: [` + prEventTypes + `]) {
      nodes { ` + prEventFields + ` }
    }
  }
`

// Node is an issue or a pull request with its recent activity.
type Node struct {
	Typename   string `json:"__typename"`
	ID         string `json:"id"`
	Number     int    `json:"number"`
	Title      string `json:"title"`
	URL        string `json:"url"`
	State      string `json:"state"`
	Repository struct {
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
		Name string `json:"name"`
	} `json:"repository"`
	Commits *struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			Commit struct {
				Authors struct {
					Nodes []commitAuthor `json:"nodes"`
				} `json:"authors"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
	TimelineItems struct {
		Nodes []Event `json:"nodes"`
	} `json:"timelineItems"`
}

type commitAuthor struct {
	User *Actor `json:"user"`
}

type Actor struct {
	Login string `json:"login"`
}

type Event struct {
	Typename string `json:"__typename"`
	Author   *Actor `json:"author"`
	Actor    *Actor `json:"actor"`
	Body     string `json:"body"`
	State    string `json:"state"` // review state
}

func (n *Node) IsPR() bool {
	return n.Typename == "PullRequest"
}

// IsTerminal tells whether the item is closed or merged.
func (n *Node) IsTerminal() bool {
	return IsTerminal(n.State)
}

func IsTerminal(state string) bool {
	return state == "CLOSED" || state == "MERGED"
}

// CommitCount is the PR's total commit count, nil for issues.
func (n *Node) CommitCount() *int {
	if n.Commits == nil {
		return nil
	}
	return &n.Commits.TotalCount
}

func login(actor *Actor) string {
	if actor == nil || actor.Login == "" {
		return "ghost" // GitHub's placeholder for deleted accounts
	}
	return actor.Login
}

func (e Event) who() string {
	if e.Author != nil {
		return login(e.Author)
	}
	return login(e.Actor)
}

var reviewVerbs = map[string]string{
	"APPROVED":          "approved",
	"CHANGES_REQUESTED": "requested changes",
	"COMMENTED":         "reviewed",
	"DISMISSED":         "review dismissed",
}

func excerpt(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit-1]) + "…"
}

func (e Event) describe() string {
	who := e.who()
	switch e.Typename {
	case "IssueComment":
		return who + ": " + excerpt(e.Body, 140)
	case "PullRequestReview":
		verb, ok := reviewVerbs[e.State]
		if !ok {
			verb = strings.ToLower(e.State)
		}
		if strings.TrimSpace(e.Body) == "" {
			return who + " " + verb
		}
		return who + " " + verb + ": " + excerpt(e.Body, 140)
	case "HeadRefForcePushedEvent":
		return "force-pushed by " + who
	case "ClosedEvent":
		return "closed by " + who
	case "ReopenedEvent":
		return "reopened by " + who
	case "MergedEvent":
		return "merged by " + who
	}
	return ""
}

// Summarize returns human-readable lines for activity by others than viewer.
// prevCommits is the PR's commit count at the last check, nil if unknown.
func Summarize(n *Node, viewer string, prevCommits *int) []string {
	var events []Event
	for _, e := range n.TimelineItems.Nodes {
		if e.who() != viewer {
			events = append(events, e)
		}
	}
	// A merged PR emits both MergedEvent and ClosedEvent.
	if slices.ContainsFunc(events, func(e Event) bool { return e.Typename == "MergedEvent" }) {
		events = slices.DeleteFunc(events, func(e Event) bool { return e.Typename == "ClosedEvent" })
	}
	var lines []string
	for _, e := range events {
		if line := e.describe(); line != "" {
			lines = append(lines, line)
		}
	}

	if n.Commits != nil && prevCommits != nil {
		newCount := min(n.Commits.TotalCount-*prevCommits, len(n.Commits.Nodes))
		foreign := 0
		if newCount > 0 {
			for _, c := range n.Commits.Nodes[len(n.Commits.Nodes)-newCount:] {
				byViewer := slices.ContainsFunc(c.Commit.Authors.Nodes, func(a commitAuthor) bool {
					return a.User != nil && a.User.Login == viewer
				})
				if !byViewer {
					foreign++
				}
			}
		}
		if foreign == 1 {
			lines = slices.Insert(lines, 0, "1 new commit")
		} else if foreign > 1 {
			lines = slices.Insert(lines, 0, fmt.Sprintf("%d new commits", foreign))
		}
	}
	return lines
}

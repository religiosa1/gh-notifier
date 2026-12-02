package watcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/religiosa1/gh-notifier/internal/github"
	"github.com/religiosa1/gh-notifier/internal/notify"
	"github.com/religiosa1/gh-notifier/internal/store"
)

type fakeNotifier struct {
	sent []notify.Notification
	err  error
}

func (f *fakeNotifier) Name() string { return "fake" }

func (f *fakeNotifier) Notify(_ context.Context, n notify.Notification) error {
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, n)
	return nil
}

// fakeGitHub answers poll queries with the nodes given by node ID; IDs
// missing from nodes are reported as NOT_FOUND.
func fakeGitHub(t *testing.T, nodes map[string]string) *github.Client {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		data := map[string]any{"viewer": map[string]string{"login": "me"}}
		var errs []map[string]any
		for i := 0; ; i++ {
			id, ok := req.Variables[fmt.Sprintf("id%d", i)].(string)
			if !ok {
				break
			}
			alias := fmt.Sprintf("n%d", i)
			if node, ok := nodes[id]; ok {
				data[alias] = json.RawMessage(node)
			} else {
				data[alias] = nil
				errs = append(errs, map[string]any{"type": "NOT_FOUND", "path": []string{alias}})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "errors": errs})
	}))
	t.Cleanup(server.Close)
	gh := github.New("token")
	gh.Endpoint = server.URL
	return gh
}

func node(id, typename, state string, events ...string) string {
	commits := ""
	if typename == "PullRequest" {
		commits = `"commits": {"totalCount": 1, "nodes": []},`
	}
	return fmt.Sprintf(`{"__typename": %q, "id": %q, "number": 1, "title": "T", "url": "https://github.com/o/r/1",
		"state": %q, "repository": {"owner": {"login": "o"}, "name": "r"}, %s
		"timelineItems": {"nodes": [%s]}}`, typename, id, state, commits, strings.Join(events, ","))
}

func comment(who, body string) string {
	return fmt.Sprintf(`{"__typename": "IssueComment", "author": {"login": %q}, "body": %q}`, who, body)
}

func TestPollAll(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	start := time.Now().Add(-time.Hour)
	add := func(id string, kind store.Kind, state string) store.Item {
		item, err := db.Watch(store.Snapshot{NodeID: id, Owner: "o", Repo: id, Number: 1, Kind: kind, State: state}, start)
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	merged := add("merged", store.KindPR, "OPEN")
	gone := add("gone", store.KindIssue, "OPEN")
	closed := add("closed", store.KindIssue, "CLOSED") // restored after it was closed
	quiet := add("quiet", store.KindIssue, "OPEN")

	gh := fakeGitHub(t, map[string]string{
		"merged": node("merged", "PullRequest", "MERGED",
			comment("alice", "nice"), `{"__typename": "MergedEvent", "actor": {"login": "bob"}}`),
		"closed": node("closed", "Issue", "CLOSED", comment("alice", "still broken")),
		"quiet":  node("quiet", "Issue", "OPEN", comment("me", "my own comment")),
	})

	// A failed delivery keeps last_checked, so the update is retried.
	failing := &fakeNotifier{err: errors.New("down")}
	if err := New(db, gh, notify.Multi{failing}).PollAll(context.Background()); err == nil {
		t.Error("expected the failed delivery to be reported")
	}
	if item, _ := db.GetItem(merged.ID); !item.LastChecked.Equal(merged.LastChecked) || item.ArchivedAt != nil {
		t.Errorf("failed delivery: last checked %v, archived %v", item.LastChecked, item.ArchivedAt)
	}

	notifier := &fakeNotifier{}
	if err := New(db, gh, notify.Multi{notifier}).PollAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(notifier.sent) != 2 {
		t.Fatalf("sent %d notifications, want 2: %+v", len(notifier.sent), notifier.sent)
	}
	if got := notifier.sent[0]; got.Kind != "PR" || !slices.Equal(got.Lines, []string{"alice: nice", "merged by bob"}) {
		t.Errorf("merged PR notification: %+v", got)
	}

	reason := func(id int64) store.ArchiveReason {
		item, err := db.GetItem(id)
		if err != nil {
			t.Fatal(err)
		}
		if item.ArchiveReason == nil {
			return ""
		}
		return *item.ArchiveReason
	}
	for _, c := range []struct {
		item store.Item
		want store.ArchiveReason
	}{
		{merged, store.ReasonMerged},
		{gone, store.ReasonGone},
		{closed, ""}, // already closed: no transition
		{quiet, ""},
	} {
		if got := reason(c.item.ID); got != c.want {
			t.Errorf("%s: archive reason %q, want %q", c.item.NodeID, got, c.want)
		}
	}
	if item, _ := db.GetItem(quiet.ID); !item.LastChecked.After(start) {
		t.Error("last checked not advanced")
	}
}

func TestSleepFollowsIntervalChanges(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.SetPollInterval(5); err != nil {
		t.Fatal(err)
	}
	w := New(db, github.New("token"), nil)
	// With 5m the next poll is minutes away; with 1m it's 50ms away.
	lastPoll := time.Now().Add(-time.Minute + 50*time.Millisecond)

	done := make(chan bool)
	go func() { done <- w.sleep(context.Background(), lastPoll) }()
	select {
	case <-done:
		t.Fatal("woke up before the interval passed")
	case <-time.After(100 * time.Millisecond):
	}
	if err := db.SetPollInterval(1); err != nil {
		t.Fatal(err)
	}
	w.Reschedule()
	select {
	case ok := <-done:
		if !ok {
			t.Error("sleep reported a cancelled context")
		}
	case <-time.After(time.Second):
		t.Fatal("shortened interval not picked up")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if w.sleep(ctx, time.Now()) {
		t.Error("sleep ignored the cancelled context")
	}
}

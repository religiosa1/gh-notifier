package store

import (
	"path/filepath"
	"testing"
	"time"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestWatchKeepsProgress(t *testing.T) {
	db := openTestDB(t)

	hourAgo := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	three := 3
	snap := Snapshot{NodeID: "PR_1", Owner: "o", Repo: "r", Number: 1, Kind: KindPR, State: "OPEN", Commits: &three}
	item, err := db.Watch(snap, hourAgo)
	if err != nil {
		t.Fatal(err)
	}

	// Watching again must not skip the updates since the last check.
	five := 5
	snap.Commits = &five
	again, err := db.Watch(snap, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != item.ID || !again.LastChecked.Equal(hourAgo) || *again.Commits != 3 {
		t.Errorf("re-watch: id %d, last checked %v, commits %d", again.ID, again.LastChecked, *again.Commits)
	}

	// Watching an archived item restores it, from now.
	if err := db.Archive(item.ID, ReasonManual); err != nil {
		t.Fatal(err)
	}
	restored, err := db.Watch(snap, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if restored.ArchivedAt != nil || !restored.LastChecked.After(hourAgo) || *restored.Commits != 5 {
		t.Errorf("restore by watch: archived %v, last checked %v, commits %d",
			restored.ArchivedAt, restored.LastChecked, *restored.Commits)
	}

	if err := db.Archive(item.ID, ReasonMerged); err != nil {
		t.Fatal(err)
	}
	if err := db.Archive(item.ID, ReasonManual); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.GetItem(item.ID); *got.ArchiveReason != ReasonMerged {
		t.Errorf("archiving twice changed the reason to %q", *got.ArchiveReason)
	}
	if err := db.Restore(item.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.GetItem(item.ID); got.ArchivedAt != nil || got.Commits != nil {
		t.Errorf("restore: archived %v, commits %v", got.ArchivedAt, got.Commits)
	}
	if err := db.Archive(42, ReasonManual); err != ErrNotFound {
		t.Errorf("archiving a missing item: %v", err)
	}
}

func TestGitHubCalls(t *testing.T) {
	db := openTestDB(t)
	start := time.Now()
	for i := range 1005 {
		call := GitHubCall{At: start.Add(time.Duration(i) * time.Second), Op: "poll", Items: "o/r#1 o/r#2", Status: 200}
		if i%100 == 0 {
			call.Error = "boom"
		}
		if err := db.AddGitHubCall(call); err != nil {
			t.Fatal(err)
		}
	}
	total, failed, err := db.GitHubCallStats()
	// Calls 0..4 are trimmed, so the failure at 0 is gone: 100, 200 … 1000 remain.
	if err != nil || total != 1000 || failed != 10 {
		t.Errorf("stats: %d total, %d failed, %v", total, failed, err)
	}
	calls, more, err := db.GitHubCalls(1, 20)
	if err != nil || len(calls) != 20 || !more || !calls[0].At.After(calls[1].At) {
		t.Fatalf("first page: %d calls, more %v, %v", len(calls), more, err)
	}
	if calls, more, _ := db.GitHubCalls(50, 20); len(calls) != 20 || more {
		t.Errorf("last page: %d calls, more %v", len(calls), more)
	}
}

package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestWatchKeepsProgress(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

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

package store

import (
	"database/sql"
	"strconv"
	"strings"
	"time"
)

type Kind string

const (
	KindIssue Kind = "issue"
	KindPR    Kind = "pr"
)

type ArchiveReason string

const (
	ReasonClosed ArchiveReason = "closed"
	ReasonMerged ArchiveReason = "merged"
	ReasonManual ArchiveReason = "manual"
	ReasonGone   ArchiveReason = "gone" // deleted on GitHub or no longer accessible
)

type Item struct {
	ID            int64          `db:"id"`
	NodeID        string         `db:"node_id"`
	Owner         string         `db:"owner"`
	Repo          string         `db:"repo"`
	Number        int            `db:"number"`
	Kind          Kind           `db:"kind"`
	Title         string         `db:"title"`
	URL           string         `db:"url"`
	State         string         `db:"state"`
	Commits       *int           `db:"commits"`
	LastChecked   time.Time      `db:"last_checked"`
	CreatedAt     time.Time      `db:"created_at"`
	ArchivedAt    *time.Time     `db:"archived_at"`
	ArchiveReason *ArchiveReason `db:"archive_reason"`
}

// Key is the human-readable reference, e.g. owner/repo#12.
func (i Item) Key() string {
	return i.FullRepo() + "#" + strconv.Itoa(i.Number)
}

func (i Item) FullRepo() string {
	return i.Owner + "/" + i.Repo
}

// Snapshot is the item's state as last seen on GitHub.
type Snapshot struct {
	NodeID  string
	Owner   string
	Repo    string
	Number  int
	Kind    Kind
	Title   string
	URL     string
	State   string
	Commits *int
}

// Watch starts watching an item, or restores it if it's archived. An item
// that's already watched keeps its last_checked, so no updates are skipped.
func (db *DB) Watch(snap Snapshot, checkedAt time.Time) (Item, error) {
	now := time.Now().UTC()
	var item Item
	err := db.Get(&item, `
		INSERT INTO items (node_id, owner, repo, number, kind, title, url, state, commits, last_checked, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (node_id) DO UPDATE SET
			owner = excluded.owner,
			repo = excluded.repo,
			title = excluded.title,
			url = excluded.url,
			state = excluded.state,
			commits = iif(archived_at IS NULL, commits, excluded.commits),
			last_checked = iif(archived_at IS NULL, last_checked, excluded.last_checked),
			archived_at = NULL,
			archive_reason = NULL
		RETURNING *`,
		snap.NodeID, snap.Owner, snap.Repo, snap.Number, snap.Kind, snap.Title, snap.URL,
		snap.State, snap.Commits, checkedAt.UTC(), now,
	)
	return item, err
}

// Filter narrows down item lists; zero values match everything.
type Filter struct {
	Owner    string
	Repo     string // owner/repo
	Kind     Kind
	Archived bool
}

func (db *DB) ListItems(f Filter) ([]Item, error) {
	var where []string
	var args []any
	if f.Archived {
		where = append(where, "archived_at IS NOT NULL")
	} else {
		where = append(where, "archived_at IS NULL")
	}
	if f.Owner != "" {
		where = append(where, "owner = ?")
		args = append(args, f.Owner)
	}
	if f.Repo != "" {
		where = append(where, "owner || '/' || repo = ?")
		args = append(args, f.Repo)
	}
	if f.Kind != "" {
		where = append(where, "kind = ?")
		args = append(args, f.Kind)
	}
	order := "owner, repo, number"
	if f.Archived {
		order = "archived_at DESC"
	}
	items := []Item{}
	err := db.Select(&items,
		"SELECT * FROM items WHERE "+strings.Join(where, " AND ")+" ORDER BY "+order, args...)
	return items, err
}

// Repos returns the distinct owner/repo pairs among watched or archived
// items, for the filter dropdowns.
func (db *DB) Repos(archived bool) ([]string, error) {
	repos := []string{}
	err := db.Select(&repos, `
		SELECT DISTINCT owner || '/' || repo AS full FROM items
		WHERE (archived_at IS NOT NULL) = ? ORDER BY full`, archived)
	return repos, err
}

func (db *DB) GetItem(id int64) (Item, error) {
	var item Item
	err := db.Get(&item, `SELECT * FROM items WHERE id = ?`, id)
	if isNotFoundError(err) {
		return item, ErrNotFound
	}
	return item, err
}

// WatchedItems returns the items to poll.
func (db *DB) WatchedItems() ([]Item, error) {
	var items []Item
	err := db.Select(&items, `SELECT * FROM items WHERE archived_at IS NULL ORDER BY id`)
	return items, err
}

// UpdateChecked stores a polled snapshot. Archived items are left alone: the
// user may have unwatched one while it was being polled.
func (db *DB) UpdateChecked(id int64, snap Snapshot, checkedAt time.Time) error {
	_, err := db.Exec(`
		UPDATE items SET owner = ?, repo = ?, title = ?, url = ?, state = ?, commits = ?, last_checked = ?
		WHERE id = ? AND archived_at IS NULL`,
		snap.Owner, snap.Repo, snap.Title, snap.URL, snap.State, snap.Commits, checkedAt.UTC(), id,
	)
	return err
}

// Archive stops watching an item. Already archived items keep their reason.
func (db *DB) Archive(id int64, reason ArchiveReason) error {
	res, err := db.Exec(`
		UPDATE items SET archived_at = ?, archive_reason = ?
		WHERE id = ? AND archived_at IS NULL`,
		time.Now().UTC(), reason, id,
	)
	if err != nil {
		return err
	}
	return requireRow(db, res, id)
}

// Restore watches an archived item again. Activity from while it was
// archived isn't reported: last_checked starts from now, and the commit count
// is re-read on the next poll.
func (db *DB) Restore(id int64) error {
	res, err := db.Exec(`
		UPDATE items SET archived_at = NULL, archive_reason = NULL, last_checked = ?, commits = NULL
		WHERE id = ? AND archived_at IS NOT NULL`,
		time.Now().UTC(), id,
	)
	if err != nil {
		return err
	}
	return requireRow(db, res, id)
}

// requireRow turns a no-op update into ErrNotFound if the item doesn't exist;
// otherwise it was already in the wanted state, which is fine.
func requireRow(db *DB, res sql.Result, id int64) error {
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	_, err := db.GetItem(id)
	return err
}

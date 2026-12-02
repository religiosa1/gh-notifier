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
	Query    string // fuzzy search over owner, repo and title
	Kind     Kind
	Archived bool
}

func (db *DB) ListItems(f Filter) ([]Item, error) {
	query := "SELECT items.* FROM items"
	var where []string
	var args []any
	order := "items.owner, items.repo, items.number"
	if f.Archived {
		where = append(where, "archived_at IS NOT NULL")
		order = "archived_at DESC"
	} else {
		where = append(where, "archived_at IS NULL")
	}
	if f.Kind != "" {
		where = append(where, "kind = ?")
		args = append(args, f.Kind)
	}
	var orderArgs []any
	if search := strings.Join(strings.Fields(f.Query), " "); search != "" {
		substring := "%" + likeEscaper.Replace(search) + "%"
		const haystack = `(items.owner || '/' || items.repo || ' ' || items.title) LIKE ? ESCAPE '\'`
		if len([]rune(search)) < 3 {
			// Trigram index can't match less than 3 chars.
			where = append(where, haystack)
			args = append(args, substring)
		} else {
			query += " JOIN items_fts ON items_fts.rowid = items.id"
			where = append(where, "items_fts MATCH ?")
			args = append(args, trigramQuery(search))
			// Substring matches first, then fuzzy ones by relevance.
			order = haystack + " DESC, items_fts.rank, " + order
			orderArgs = append(orderArgs, substring)
		}
	}
	items := []Item{}
	err := db.Select(&items,
		query+" WHERE "+strings.Join(where, " AND ")+" ORDER BY "+order, append(args, orderArgs...)...)
	return items, err
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// trigramQuery builds an FTS5 query matching any trigram of the search, so a
// typo only breaks a few trigrams instead of the whole match.
func trigramQuery(search string) string {
	runes := []rune(search)
	seen := map[string]bool{}
	var terms []string
	for i := 0; i+3 <= len(runes); i++ {
		trigram := string(runes[i : i+3])
		if seen[trigram] {
			continue
		}
		seen[trigram] = true
		terms = append(terms, `"`+strings.ReplaceAll(trigram, `"`, `""`)+`"`)
	}
	return strings.Join(terms, " OR ")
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

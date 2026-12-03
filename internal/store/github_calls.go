package store

import (
	"strings"
	"time"
)

// GitHubCall is a logged GitHub API request.
type GitHubCall struct {
	ID            int64     `db:"id"`
	At            time.Time `db:"at"`
	Op            string    `db:"op"`
	Items         string    `db:"items"` // space-separated
	Status        int       `db:"status"`
	DurationMS    int64     `db:"duration_ms"`
	GraphQLErrors string    `db:"graphql_errors"` // one per line
	Error         string    `db:"error"`
}

// Failed tells whether the request failed, wholly or for some items.
func (c GitHubCall) Failed() bool { return c.Error != "" || c.GraphQLErrors != "" }

func (c GitHubCall) ItemList() []string { return strings.Fields(c.Items) }

func (c GitHubCall) GraphQLErrorList() []string {
	if c.GraphQLErrors == "" {
		return nil
	}
	return strings.Split(c.GraphQLErrors, "\n")
}

// AddGitHubCall stores a request; only the last 1000 are kept.
func (db *DB) AddGitHubCall(c GitHubCall) error {
	_, err := db.Exec(`
		INSERT INTO github_calls (at, op, items, status, duration_ms, graphql_errors, error)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		c.At.UTC(), c.Op, c.Items, c.Status, c.DurationMS, c.GraphQLErrors, c.Error)
	return err
}

// GitHubCalls returns a page of requests, newest first, and whether there
// are more pages.
func (db *DB) GitHubCalls(page, pageSize int) ([]GitHubCall, bool, error) {
	calls := []GitHubCall{}
	// One extra row tells whether there's a next page.
	err := db.Select(&calls, `SELECT * FROM github_calls ORDER BY id DESC LIMIT ? OFFSET ?`,
		pageSize+1, (max(page, 1)-1)*pageSize)
	if err != nil {
		return nil, false, err
	}
	more := len(calls) > pageSize
	return calls[:min(len(calls), pageSize)], more, nil
}

// GitHubCallStats counts the stored requests and the failed ones.
func (db *DB) GitHubCallStats() (total, failed int, err error) {
	err = db.QueryRow(`
		SELECT count(*), count(*) FILTER (WHERE error != '' OR graphql_errors != '')
		FROM github_calls`).Scan(&total, &failed)
	return total, failed, err
}

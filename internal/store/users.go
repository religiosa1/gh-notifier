package store

import (
	"time"
)

type User struct {
	ID          int64     `db:"id"`
	OIDCSub     string    `db:"oidc_sub"`
	Name        string    `db:"name"`
	CreatedAt   time.Time `db:"created_at"`
	LastLoginAt time.Time `db:"last_login_at"`
}

// UpsertUser creates or refreshes a user on login; the name always follows
// the latest OIDC claims.
func (db *DB) UpsertUser(sub, name string) (User, error) {
	now := time.Now().UTC()
	var user User
	err := db.Get(&user, `
		INSERT INTO users (oidc_sub, name, created_at, last_login_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (oidc_sub) DO UPDATE SET
			name = excluded.name,
			last_login_at = excluded.last_login_at
		RETURNING *`,
		sub, name, now, now,
	)
	return user, err
}

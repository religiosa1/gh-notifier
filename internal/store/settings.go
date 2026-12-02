package store

import "time"

type Settings struct {
	PollIntervalMinutes int `db:"poll_interval_minutes"`
}

func (s Settings) PollInterval() time.Duration {
	return time.Duration(s.PollIntervalMinutes) * time.Minute
}

func (db *DB) Settings() (Settings, error) {
	var s Settings
	err := db.Get(&s, `SELECT poll_interval_minutes FROM settings WHERE id = 1`)
	return s, err
}

func (db *DB) SetPollInterval(minutes int) error {
	_, err := db.Exec(`UPDATE settings SET poll_interval_minutes = ? WHERE id = 1`, minutes)
	return err
}

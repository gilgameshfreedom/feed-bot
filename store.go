package main

import (
	"database/sql"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS sites (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	url           TEXT NOT NULL UNIQUE,
	kind          TEXT NOT NULL,
	title         TEXT NOT NULL,
	etag          TEXT NOT NULL DEFAULT '',
	last_modified TEXT NOT NULL DEFAULT '',
	failures      INTEGER NOT NULL DEFAULT 0,
	last_error    TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS entries (
	site_id INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
	key     TEXT NOT NULL,
	title   TEXT NOT NULL,
	url     TEXT NOT NULL,
	sent    INTEGER NOT NULL,
	PRIMARY KEY (site_id, key)
);`

type Site struct {
	ID           int64
	URL          string
	Kind         string
	Title        string
	ETag         string
	LastModified string
	Failures     int
	LastError    string
}

type Entry struct {
	Key   string
	Title string
	URL   string
}

type Store struct{ db *sql.DB }

func OpenStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_foreign_keys=on&_busy_timeout=5000&_journal_mode=WAL")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) HasSite(url string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM sites WHERE url = ?`, url).Scan(&n)
	return n > 0, err
}

// AddSite stores a site and marks its current entries as already sent.
func (s *Store) AddSite(res *Result) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	r, err := tx.Exec(`INSERT INTO sites (url, kind, title, etag, last_modified) VALUES (?, ?, ?, ?, ?)`,
		res.URL, res.Kind, res.Title, res.ETag, res.LastModified)
	if err != nil {
		return 0, err
	}
	id, err := r.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, e := range res.Entries {
		if _, err := insertEntry(tx, id, e, true); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

func (s *Store) Sites() ([]Site, error) {
	rows, err := s.db.Query(`SELECT id, url, kind, title, etag, last_modified, failures, last_error FROM sites ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sites []Site
	for rows.Next() {
		var x Site
		if err := rows.Scan(&x.ID, &x.URL, &x.Kind, &x.Title, &x.ETag, &x.LastModified, &x.Failures, &x.LastError); err != nil {
			return nil, err
		}
		sites = append(sites, x)
	}
	return sites, rows.Err()
}

func (s *Store) RemoveSite(id int64) (string, error) {
	var title string
	err := s.db.QueryRow(`DELETE FROM sites WHERE id = ? RETURNING title`, id).Scan(&title)
	return title, err
}

// SaveCheck records a successful check. Entries must be ordered newest first.
// Only the newest `limit` new entries are queued; the number skipped is returned.
func (s *Store) SaveCheck(id int64, res *Result, limit int) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var fresh []Entry
	seen := map[string]bool{}
	for _, e := range res.Entries {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM entries WHERE site_id = ? AND key = ?`, id, e.Key).Scan(&n); err != nil {
			return 0, err
		}
		if n == 0 && !seen[e.Key] {
			seen[e.Key] = true
			fresh = append(fresh, e)
		}
	}
	for i := len(fresh) - 1; i >= 0; i-- {
		if _, err := insertEntry(tx, id, fresh[i], i >= limit); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(`UPDATE sites SET etag = ?, last_modified = ?, failures = 0, last_error = '' WHERE id = ?`,
		res.ETag, res.LastModified, id); err != nil {
		return 0, err
	}
	return max(0, len(fresh)-limit), tx.Commit()
}

func (s *Store) SaveFailure(id int64, msg string) (int, error) {
	var n int
	err := s.db.QueryRow(`UPDATE sites SET failures = failures + 1, last_error = ? WHERE id = ? RETURNING failures`, msg, id).Scan(&n)
	return n, err
}

func (s *Store) Pending(id int64) ([]Entry, error) {
	rows, err := s.db.Query(`SELECT key, title, url FROM entries WHERE site_id = ? AND sent = 0 ORDER BY rowid`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.Key, &e.Title, &e.URL); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

func (s *Store) MarkSent(id int64, key string) error {
	_, err := s.db.Exec(`UPDATE entries SET sent = 1 WHERE site_id = ? AND key = ?`, id, key)
	return err
}

func insertEntry(tx *sql.Tx, id int64, e Entry, sent bool) (sql.Result, error) {
	return tx.Exec(`INSERT OR IGNORE INTO entries (site_id, key, title, url, sent) VALUES (?, ?, ?, ?, ?)`,
		id, e.Key, e.Title, e.URL, sent)
}

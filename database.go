package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

type Destination struct {
	ChatID  string
	TopicID int64
}

type Watch struct {
	Destination Destination `json:"-"`
	Repo        string      `json:"repo"`
	Branch      string      `json:"branch"`
	SHA         string      `json:"sha"`
	ETag        string      `json:"etag,omitempty"`
	Paused      bool        `json:"-"`
	AccessError bool        `json:"access_error,omitempty"`
}

func openDatabase(filename, owner string) (*sql.DB, error) {
	if owner == "" {
		return nil, errors.New("missing Telegram owner")
	}
	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		return nil, err
	}
	// The database names private repositories and chats. SQLite gives its
	// -wal and -shm files the same permissions as the main file.
	f, err := os.OpenFile(filename, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	f.Close()
	db, err := sql.Open("sqlite", filename)
	if err != nil {
		return nil, err
	}
	// A single writer also keeps the connection-specific busy timeout consistent.
	db.SetMaxOpenConns(1)
	if err := initDatabase(db, owner, filepath.Join(filepath.Dir(filename), "cache.json")); err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize database: %w", err)
	}
	return db, nil
}

func initDatabase(db *sql.DB, owner, legacy string) error {
	for _, stmt := range []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL"} {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS installation (
    id INTEGER PRIMARY KEY CHECK(id=1), chat_id TEXT NOT NULL
 )`); err != nil {
		return err
	}
	if err := migrateWatches(tx, owner); err != nil {
		return err
	}
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS menu_settings (
        chat_id TEXT PRIMARY KEY, group_mode INTEGER NOT NULL DEFAULT 0
    )`); err != nil {
		return err
	}
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS repository_tokens (
        repo TEXT PRIMARY KEY, token_name TEXT NOT NULL
    )`); err != nil {
		return err
	}
	var saved string
	err = tx.QueryRow("SELECT chat_id FROM installation WHERE id=1").Scan(&saved)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err = tx.Exec("INSERT INTO installation(id,chat_id) VALUES(1,?)", owner); err != nil {
			return err
		}
		if err := importWatches(tx, legacy, owner); err != nil {
			return err
		}
	case err != nil:
		return err
	case saved != owner:
		return errors.New("database belongs to another Telegram owner, choose a separate DATABASE_PATH")
	}
	return tx.Commit()
}

// A private watch must never start publishing to a newly configured group.
func migrateWatches(tx *sql.Tx, owner string) error {
	var legacy bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('watches') WHERE name='repo')
        AND NOT EXISTS(SELECT 1 FROM pragma_table_info('watches') WHERE name='chat_id')`).Scan(&legacy); err != nil {
		return err
	}
	if legacy {
		if _, err := tx.Exec("ALTER TABLE watches RENAME TO private_watches"); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS watches (
        chat_id TEXT NOT NULL, topic_id INTEGER NOT NULL DEFAULT 0,
        repo TEXT NOT NULL, branch TEXT NOT NULL, sha TEXT NOT NULL, etag TEXT NOT NULL,
        access_error INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(chat_id,topic_id,repo,branch)
    )`); err != nil {
		return err
	}
	if legacy {
		if _, err := tx.Exec(`INSERT INTO watches(chat_id,topic_id,repo,branch,sha,etag,access_error)
            SELECT ?,0,repo,branch,sha,etag,access_error FROM private_watches`, owner); err != nil {
			return err
		}
		if _, err := tx.Exec("DROP TABLE private_watches"); err != nil {
			return err
		}
	}
	var hasPause bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('watches') WHERE name='paused')").Scan(&hasPause); err != nil {
		return err
	}
	if !hasPause {
		_, err := tx.Exec("ALTER TABLE watches ADD COLUMN paused INTEGER NOT NULL DEFAULT 0")
		return err
	}
	return nil
}

func importWatches(tx *sql.Tx, filename, owner string) error {
	data, err := os.ReadFile(filename)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var legacy struct {
		ChatId  string  `json:"chat_id"`
		Watches []Watch `json:"watches"`
	}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return fmt.Errorf("invalid cache.json: %w", err)
	}
	if legacy.ChatId != owner {
		return errors.New("cache.json belongs to another Telegram owner")
	}
	for _, w := range legacy.Watches {
		if !w.valid() {
			return errors.New("invalid watch in cache.json")
		}
		if _, err := tx.Exec(insertWatch, owner, 0, w.Repo, w.Branch, w.SHA, w.ETag, w.AccessError); err != nil {
			return err
		}
	}
	return nil
}

const insertWatch = `INSERT INTO watches(chat_id,topic_id,repo,branch,sha,etag,access_error) VALUES(?,?,?,?,?,?,?)`

func (w Watch) valid() bool {
	return validRepo(w.Repo) && validBranch(w.Branch) && shaPattern.MatchString(w.SHA)
}

func (b *Bot) watches(dest *Destination) ([]Watch, error) {
	query := "SELECT chat_id,topic_id,repo,branch,sha,etag,access_error,paused FROM watches"
	var args []any
	if dest != nil {
		query += " WHERE chat_id=? AND topic_id=?"
		args = []any{dest.ChatID, dest.TopicID}
	}
	rows, err := b.db.Query(query+" ORDER BY repo,branch,chat_id,topic_id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var watches []Watch
	for rows.Next() {
		var w Watch
		if err := rows.Scan(&w.Destination.ChatID, &w.Destination.TopicID, &w.Repo, &w.Branch, &w.SHA, &w.ETag, &w.AccessError, &w.Paused); err != nil {
			return nil, err
		}
		if !w.valid() {
			return nil, errors.New("invalid watch in database")
		}
		watches = append(watches, w)
	}
	return watches, rows.Err()
}

func (b *Bot) groupMenu(chat string) (bool, error) {
	var enabled bool
	err := b.db.QueryRow("SELECT EXISTS(SELECT 1 FROM menu_settings WHERE chat_id=? AND group_mode=1)", chat).Scan(&enabled)
	return enabled, err
}

func (b *Bot) removeWatch(w Watch) (bool, error) {
	result, err := b.db.Exec("DELETE FROM watches WHERE chat_id=? AND topic_id=? AND repo=? AND branch=?", w.Destination.ChatID, w.Destination.TopicID, w.Repo, w.Branch)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

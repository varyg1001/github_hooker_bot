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

type Watch struct {
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	SHA         string `json:"sha"`
	ETag        string `json:"etag,omitempty"`
	AccessError bool   `json:"access_error,omitempty"`
}

func openDatabase(filename, owner string) (*sql.DB, error) {
	if owner == "" {
		return nil, errors.New("missing Telegram owner")
	}
	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		return nil, err
	}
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
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS watches (
    repo TEXT NOT NULL, branch TEXT NOT NULL, sha TEXT NOT NULL, etag TEXT NOT NULL,
    access_error INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(repo,branch)
 )`); err != nil {
		return err
	}
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS github_login (
        id INTEGER PRIMARY KEY CHECK(id=1), session TEXT NOT NULL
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
		if _, err := tx.Exec(insertWatch, w.Repo, w.Branch, w.SHA, w.ETag, w.AccessError); err != nil {
			return err
		}
	}
	return nil
}

const insertWatch = `INSERT INTO watches(repo,branch,sha,etag,access_error) VALUES(?,?,?,?,?)`

func (w Watch) valid() bool {
	return validRepo(w.Repo) && validBranch(w.Branch) && shaPattern.MatchString(w.SHA)
}

func (b *Bot) watches() ([]Watch, error) {
	rows, err := b.db.Query("SELECT repo,branch,sha,etag,access_error FROM watches ORDER BY repo,branch")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var watches []Watch
	for rows.Next() {
		var w Watch
		if err := rows.Scan(&w.Repo, &w.Branch, &w.SHA, &w.ETag, &w.AccessError); err != nil {
			return nil, err
		}
		if !w.valid() {
			return nil, errors.New("invalid watch in database")
		}
		watches = append(watches, w)
	}
	return watches, rows.Err()
}

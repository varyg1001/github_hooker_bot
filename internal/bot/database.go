package bot

import (
	"database/sql"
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
	Destination Destination
	Repo        string
	Branch      string
	SHA         string
	ETag        string
	Paused      bool
	AccessError bool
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
	// Tighten permissions on pre-existing database files as well.
	if err := os.Chmod(filename, 0600); err != nil {
		return nil, err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Chmod(filename+suffix, 0600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", filename)
	if err != nil {
		return nil, err
	}
	// A single writer also keeps the connection-specific busy timeout consistent.
	db.SetMaxOpenConns(1)
	if err := initDatabase(db, owner); err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize database: %w", err)
	}
	return db, nil
}

func initDatabase(db *sql.DB, owner string) error {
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
	if err != nil {
		return false, err
	}
	if n > 0 {
		if _, err := b.db.Exec("DELETE FROM repository_tokens WHERE repo=? AND NOT EXISTS(SELECT 1 FROM watches WHERE repo=?)", w.Repo, w.Repo); err != nil {
			return true, err
		}
	}
	return n > 0, nil
}

func (b *Bot) migrateChat(oldChat, newChat string) error {
	if !validID(oldChat, false) || !validID(newChat, false) || oldChat == newChat {
		return errors.New("invalid chat migration")
	}
	tx, err := b.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, stmt := range []string{
		"UPDATE OR IGNORE watches SET chat_id=? WHERE chat_id=?",
		"UPDATE OR IGNORE menu_settings SET chat_id=? WHERE chat_id=?",
	} {
		if _, err := tx.Exec(stmt, newChat, oldChat); err != nil {
			return err
		}
	}
	for _, stmt := range []string{
		"DELETE FROM watches WHERE chat_id=?",
		"DELETE FROM menu_settings WHERE chat_id=?",
	} {
		if _, err := tx.Exec(stmt, oldChat); err != nil {
			return err
		}
	}
	return tx.Commit()
}

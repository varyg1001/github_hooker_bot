package store

import (
	"database/sql"
	"errors"

	"github.com/varyg1001/github_hooker_bot/internal/telegram"
)

// GroupMenu reports whether chat shows menus to all its members.
func (s *Store) GroupMenu(chat string) (bool, error) {
	var enabled bool
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM menu_settings WHERE chat_id=? AND group_mode=1)", chat).Scan(&enabled)
	return enabled, err
}

func (s *Store) SetGroupMenu(chat string, enabled bool) error {
	_, err := s.db.Exec("INSERT OR REPLACE INTO menu_settings(chat_id,group_mode) VALUES(?,?)", chat, enabled)
	return err
}

// SavedToken returns the token variable name that last worked for repo, or "".
func (s *Store) SavedToken(repo string) (string, error) {
	var name string
	err := s.db.QueryRow("SELECT token_name FROM repository_tokens WHERE repo=?", repo).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name, err
}

func (s *Store) SaveToken(repo, name string) error {
	_, err := s.db.Exec("INSERT OR REPLACE INTO repository_tokens(repo,token_name) VALUES(?,?)", repo, name)
	return err
}

// MigrateChat moves watches and menu settings to the supergroup that replaced
// a group. Subscriptions that already exist in the new chat win.
func (s *Store) MigrateChat(oldChat, newChat string) error {
	if !telegram.ValidID(oldChat, false) || !telegram.ValidID(newChat, false) || oldChat == newChat {
		return errors.New("invalid chat migration")
	}
	tx, err := s.db.Begin()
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

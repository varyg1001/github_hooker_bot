package store

import (
	"database/sql"
	"errors"

	"github.com/varyg1001/github_hooker_bot/internal/github"
	"github.com/varyg1001/github_hooker_bot/internal/telegram"
)

// Watch is one subscription of a destination to a repository branch. An
// empty Branch follows the repository's default branch.
type Watch struct {
	Destination telegram.Destination
	Repo        string
	Branch      string
	SHA         string // last delivered commit
	ETag        string
	Paused      bool
	AccessError bool // the owner was already warned
}

func (w Watch) valid() bool {
	return github.ValidRepo(w.Repo) && github.ValidBranch(w.Branch) && github.ValidSHA(w.SHA)
}

const watchKey = "chat_id=? AND topic_id=? AND repo=? AND branch=?"

func keyArgs(w Watch) []any {
	return []any{w.Destination.ChatID, w.Destination.TopicID, w.Repo, w.Branch}
}

// Watches lists the subscriptions of dest, or of every destination when dest is nil.
func (s *Store) Watches(dest *telegram.Destination) ([]Watch, error) {
	query := "SELECT chat_id,topic_id,repo,branch,sha,etag,access_error,paused FROM watches"
	var args []any
	if dest != nil {
		query += " WHERE chat_id=? AND topic_id=?"
		args = []any{dest.ChatID, dest.TopicID}
	}
	rows, err := s.db.Query(query+" ORDER BY repo,branch,chat_id,topic_id", args...)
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

func (s *Store) HasWatch(w Watch) (bool, error) {
	var exists bool
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM watches WHERE "+watchKey+")", keyArgs(w)...).Scan(&exists)
	return exists, err
}

// AddWatch saves w unless its destination already watches that branch.
func (s *Store) AddWatch(w Watch) (bool, error) {
	if !w.valid() {
		return false, errors.New("invalid watch")
	}
	return changed(s.db.Exec(`INSERT INTO watches(chat_id,topic_id,repo,branch,sha,etag,access_error,paused)
        VALUES(?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`,
		w.Destination.ChatID, w.Destination.TopicID, w.Repo, w.Branch, w.SHA, w.ETag, w.AccessError, w.Paused))
}

// SaveState stores the delivery state of an existing watch.
func (s *Store) SaveState(w Watch) error {
	_, err := s.db.Exec("UPDATE watches SET sha=?,etag=?,access_error=?,paused=? WHERE "+watchKey,
		append([]any{w.SHA, w.ETag, w.AccessError, w.Paused}, keyArgs(w)...)...)
	return err
}

// Pause stops polling w. It reports false if w was not an active watch.
func (s *Store) Pause(w Watch) (bool, error) {
	return changed(s.db.Exec("UPDATE watches SET paused=1 WHERE "+watchKey+" AND paused=0", keyArgs(w)...))
}

// Resume restarts a paused watch from commit sha.
func (s *Store) Resume(w Watch, sha, etag string) (bool, error) {
	return changed(s.db.Exec("UPDATE watches SET paused=0,sha=?,etag=?,access_error=0 WHERE "+watchKey+" AND paused=1",
		append([]any{sha, etag}, keyArgs(w)...)...))
}

// ChangeBranch moves w to branch, starting from commit sha. It reports false
// if w is gone or the destination already watches branch.
func (s *Store) ChangeBranch(w Watch, branch, sha, etag string) (bool, error) {
	return changed(s.db.Exec("UPDATE OR IGNORE watches SET branch=?,sha=?,etag=?,access_error=0 WHERE "+watchKey,
		append([]any{branch, sha, etag}, keyArgs(w)...)...))
}

// RemoveWatch deletes w and forgets the repository's token once nothing watches it.
func (s *Store) RemoveWatch(w Watch) (bool, error) {
	removed, err := changed(s.db.Exec("DELETE FROM watches WHERE "+watchKey, keyArgs(w)...))
	if err != nil || !removed {
		return removed, err
	}
	_, err = s.db.Exec("DELETE FROM repository_tokens WHERE repo=? AND NOT EXISTS(SELECT 1 FROM watches WHERE repo=?)", w.Repo, w.Repo)
	return true, err
}

func changed(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

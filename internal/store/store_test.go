package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/varyg1001/github_hooker_bot/internal/telegram"
)

var sha = strings.Repeat("a", 40)

func checkErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path, "42")
	checkErr(t, err)
	t.Cleanup(func() { s.Close() })
	return s
}

func TestPermissionsAndOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "existing.db")
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		checkErr(t, os.WriteFile(p, nil, 0644))
		checkErr(t, os.Chmod(p, 0644))
	}
	s := open(t, path)
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		checkErr(t, err)
		if info.Mode().Perm() != 0600 {
			t.Fatalf("%s has mode %o, want 0600", p, info.Mode().Perm())
		}
	}
	checkErr(t, s.Close())
	if other, err := Open(path, "55"); err == nil {
		other.Close()
		t.Fatal("allowed another owner to use existing database")
	}
}

func TestTokenCleanup(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "state.db"))
	w1 := Watch{Destination: telegram.Destination{ChatID: "42"}, Repo: "org/repo", Branch: "main", SHA: sha}
	w2 := Watch{Destination: telegram.Destination{ChatID: "-100"}, Repo: "org/repo", Branch: "main", SHA: sha}
	for _, w := range []Watch{w1, w2} {
		added, err := s.AddWatch(w)
		checkErr(t, err)
		if !added {
			t.Fatal("watch not added")
		}
	}
	if added, err := s.AddWatch(w1); err != nil || added {
		t.Fatal("duplicate watch added")
	}
	checkErr(t, s.SaveToken("org/repo", "GITHUB_TOKEN_1"))

	removed, err := s.RemoveWatch(w1)
	checkErr(t, err)
	if name, _ := s.SavedToken("org/repo"); !removed || name != "GITHUB_TOKEN_1" {
		t.Fatal("token preference removed while another watch still exists")
	}
	removed, err = s.RemoveWatch(w2)
	checkErr(t, err)
	if name, _ := s.SavedToken("org/repo"); !removed || name != "" {
		t.Fatal("orphaned token preference was not deleted")
	}
	if removed, err := s.RemoveWatch(w2); err != nil || removed {
		t.Fatal("removed a missing watch")
	}
}

func TestPauseResumeAndChangeBranch(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "state.db"))
	dest := telegram.Destination{ChatID: "-100", TopicID: 3}
	w := Watch{Destination: dest, Repo: "org/repo", Branch: "main", SHA: sha, AccessError: true}
	_, err := s.AddWatch(w)
	checkErr(t, err)
	_, err = s.AddWatch(Watch{Destination: dest, Repo: "org/repo", Branch: "dev", SHA: sha})
	checkErr(t, err)

	if ok, err := s.Pause(w); err != nil || !ok {
		t.Fatal("pause failed")
	}
	if ok, _ := s.Pause(w); ok {
		t.Fatal("paused twice")
	}
	next := strings.Repeat("b", 40)
	if ok, err := s.Resume(w, next, "tag"); err != nil || !ok {
		t.Fatal("resume failed")
	}
	if ok, _ := s.ChangeBranch(w, "dev", next, ""); ok {
		t.Fatal("moved onto a branch that is already watched")
	}
	if ok, err := s.ChangeBranch(w, "release", next, ""); err != nil || !ok {
		t.Fatal("branch change failed")
	}
	watches, err := s.Watches(&dest)
	checkErr(t, err)
	if len(watches) != 2 || watches[1].Branch != "release" || watches[1].SHA != next || watches[1].Paused || watches[1].AccessError {
		t.Fatal(watches)
	}
}

func TestPrivateDatabaseUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	checkErr(t, err)
	_, err = db.Exec(`CREATE TABLE installation(id INTEGER PRIMARY KEY,chat_id TEXT);
 INSERT INTO installation VALUES(1,'42');
 CREATE TABLE watches(repo TEXT,branch TEXT,sha TEXT,etag TEXT,access_error INTEGER,PRIMARY KEY(repo,branch));`)
	checkErr(t, err)
	_, err = db.Exec("INSERT INTO watches VALUES('private/repo','main',?,'tag',1)", sha)
	checkErr(t, err)
	checkErr(t, db.Close())
	watches, err := open(t, path).Watches(nil)
	checkErr(t, err)
	if len(watches) != 1 || watches[0].Destination != (telegram.Destination{ChatID: "42"}) || watches[0].ETag != "tag" || !watches[0].AccessError {
		t.Fatal("old private watch changed")
	}
}

func TestUpgradeExistingGroups(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	checkErr(t, err)
	_, err = db.Exec(`CREATE TABLE installation(id INTEGER PRIMARY KEY,chat_id TEXT);
 INSERT INTO installation VALUES(1,'42');
 CREATE TABLE watches(chat_id TEXT, topic_id INTEGER, repo TEXT,branch TEXT,sha TEXT,etag TEXT,access_error INTEGER,PRIMARY KEY(chat_id,topic_id,repo,branch));`)
	checkErr(t, err)
	_, err = db.Exec("INSERT INTO watches VALUES('-901',17,'a/test','',?,'tag',0)", sha)
	checkErr(t, err)
	checkErr(t, db.Close())
	s := open(t, path)
	watches, err := s.Watches(nil)
	checkErr(t, err)
	group, err := s.GroupMenu("-901")
	checkErr(t, err)
	if group || len(watches) != 1 || watches[0].Destination != (telegram.Destination{ChatID: "-901", TopicID: 17}) || watches[0].Paused || watches[0].ETag != "tag" {
		t.Fatal(watches)
	}
}

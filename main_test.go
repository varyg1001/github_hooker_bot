package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func testBot(t *testing.T, github func(*http.Request) *http.Response, telegram func(url.Values) int) *Bot {
	t.Helper()
	if telegram == nil {
		return testBotAnyChat(t, github, nil)
	}
	return testBotAnyChat(t, github, func(v url.Values) int {
		if v.Get("chat_id") != "42" {
			t.Fatal("wrong recipient")
		}
		return telegram(v)
	})
}

func testBotAnyChat(t *testing.T, github func(*http.Request) *http.Response, telegram func(url.Values) int) *Bot {
	t.Helper()
	client := &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Host {
		case "api.github.com":
			if github == nil || req.Method != "GET" {
				t.Fatalf("unexpected GitHub request %s", req.URL)
			}
			return github(req), nil
		case "api.telegram.org":
			if telegram == nil || req.URL.Path != "/bot123:fake/sendMessage" || req.Header.Get("Authorization") != "" {
				t.Fatal("unexpected Telegram request")
			}
			if err := req.ParseForm(); err != nil {
				t.Fatal(err)
			}
			status := telegram(req.PostForm)
			if status == 200 {
				return response(status, `{"ok":true,"result":{}}`), nil
			}
			return response(status, `{"ok":false,"parameters":{"retry_after":30}}`), nil
		}
		t.Fatal("unexpected host")
		return nil, nil
	})}
	filename := filepath.Join(t.TempDir(), "state.db")
	db, err := openDatabase(filename, "42")
	checkErr(t, err)
	b := &Bot{config: MainConfig{DatabasePath: filename, BotToken: "123:fake", OwnerID: "42", GithubTokens: map[string]string{"GITHUB_TOKEN_PRIVATE": "keyA", "GITHUB_TOKEN_OTHER": "keyB"}},
		db: db, client: client, username: "mybot", githubRetry: map[string]time.Time{}}
	t.Cleanup(func() { b.db.Close() })
	return b
}

func getWatches(t *testing.T, b *Bot) []Watch {
	t.Helper()
	watches, err := b.watches(nil)
	checkErr(t, err)
	return watches
}

func command(text string) Message {
	msg := Message{Text: text}
	msg.From.ID = 42
	msg.Chat.ID = 42
	msg.Chat.Type = "private"
	return msg
}

func checkErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func item(char string) string {
	return fmt.Sprintf(`{"sha":"%s","commit":{"message":"Fix <parser> & tests\nMore","author":{"name":"A & B"}}}`, strings.Repeat(char, 40))
}

func TestOwnerOnly(t *testing.T) {
	b := testBot(t, nil, nil)
	msg := command("/watch private/repo")
	msg.Chat.Type = "supergroup"
	checkErr(t, b.handle(msg))
	msg.Chat.Type = "private"
	msg.From.ID = 123
	checkErr(t, b.handle(msg))
	msg.Chat.ID = 123
	checkErr(t, b.handle(msg))
	msg = command("/watch@anotherbot private/repo")
	checkErr(t, b.handle(msg))
	msg = command("/watch private/repo")
	msg.Forward = []byte("{}")
	checkErr(t, b.handle(msg))
	if db, err := openDatabase(b.config.DatabasePath, "55"); err == nil {
		db.Close()
		t.Fatal("allowed another owner to use existing database")
	}
}

func TestSetup(t *testing.T) {
	count := 0
	b := testBot(t, nil, func(v url.Values) int {
		count++
		if !strings.Contains(v.Get("text"), "42") {
			t.Fatal("missing user ID")
		}
		return 200
	})
	b.config.OwnerID = ""
	checkErr(t, b.handle(command("/watch private/repo")))
	checkErr(t, b.handle(command("/start")))
	if count != 1 || b.config.OwnerID != "" {
		t.Fatal("unsafe setup")
	}
}

func TestWatchDeliveryAndRestart(t *testing.T) {
	sha := strings.Repeat("a", 40)
	next := strings.Repeat("c", 40)
	changed := false
	fail := true
	var messages []string
	b := testBot(t, func(r *http.Request) *http.Response {
		if r.Header.Get("Authorization") != "Bearer keyA" {
			t.Fatal("wrong token")
		}
		if r.URL.Path == "/repos/private/test/compare/"+sha+"..."+next {
			return response(200, `{"status":"ahead","total_commits":2,"commits":[`+item("b")+","+item("c")+"]}")
		}
		if r.URL.Path != "/repos/private/test/commits" || r.URL.Query().Get("sha") != "Fix/Case" {
			t.Fatal(r.URL)
		}
		if !changed {
			resp := response(200, "["+item("a")+"]")
			resp.Header.Set("ETag", "v1")
			return resp
		}
		switch r.Header.Get("If-None-Match") {
		case "v1":
			resp := response(200, "["+item("c")+"]")
			resp.Header.Set("ETag", "v2")
			return resp
		case "v2":
			return response(304, "")
		default:
			t.Fatal("missing etag")
		}
		return nil
	}, func(v url.Values) int {
		text := v.Get("text")
		if changed {
			if fail {
				return 502
			}
			if !strings.Contains(v.Get("reply_markup"), "compare/") || v.Get("parse_mode") != "HTML" {
				t.Fatal("missing buttons or HTML")
			}
		}
		messages = append(messages, text)
		return 200
	})
	checkErr(t, b.handle(command("/newintegration@MyBot https://github.com/Private/Test Fix/Case")))
	if len(getWatches(t, b)) != 1 || getWatches(t, b)[0].SHA != sha {
		t.Fatal(getWatches(t, b))
	}
	changed = true
	checkErr(t, b.poll())
	checkErr(t, b.db.Close())
	db, err := openDatabase(b.config.DatabasePath, "42")
	checkErr(t, err)
	b.db = db
	if w := getWatches(t, b)[0]; w.SHA != sha || w.ETag != "v1" {
		t.Fatal("cursor advanced on send failure")
	}

	fail = false
	checkErr(t, b.poll())
	checkErr(t, b.poll())
	if len(messages) != 2 || getWatches(t, b)[0].SHA != next {
		t.Fatal(messages)
	}
	text := messages[1]
	for _, want := range []string{"2 new commits", "Fix &lt;parser&gt; &amp; tests", "A &amp; B", "bbbbbbb", "ccccccc"} {
		if !strings.Contains(text, want) {
			t.Fatal(text)
		}
	}
	if strings.Contains(text, "More") || strings.Index(text, "bbbbbbb") > strings.Index(text, "ccccccc") {
		t.Fatal(text)
	}
	raw, err := os.ReadFile(b.config.DatabasePath)
	checkErr(t, err)
	if strings.Contains(string(raw), "keyA") || strings.Contains(string(raw), "fake") {
		t.Fatal("credentials in database")
	}
}

func TestAccessFailureIsolation(t *testing.T) {
	messages := 0
	calls := 0
	b := testBot(t, func(r *http.Request) *http.Response {
		calls++
		switch r.URL.Path {
		case "/repos/private/a/commits":
			if r.Header.Get("Authorization") != "Bearer keyA" {
				t.Fatal("wrong token")
			}
			return response(404, "")
		case "/repos/other/b/commits":
			if r.Header.Get("Authorization") != "Bearer keyB" {
				t.Fatal("wrong token")
			}
			resp := response(403, "")
			resp.Header.Set("Retry-After", "60")
			return resp
		case "/repos/public/c/commits":
			if r.Header.Get("Authorization") != "" {
				t.Fatal("private token on public request")
			}
			return response(200, "["+item("a")+"]")
		default:
			t.Fatal(r.URL)
		}
		return nil
	}, func(v url.Values) int { messages++; return 200 })
	for _, repo := range []string{"private/a", "other/b", "public/c"} {
		_, err := b.db.Exec(insertWatch, "42", 0, repo, "", strings.Repeat("a", 40), "", false)
		checkErr(t, err)
	}
	checkErr(t, b.poll())
	checkErr(t, b.poll())
	for _, w := range getWatches(t, b) {
		if w.AccessError != (w.Repo == "private/a") {
			t.Fatalf("incorrect access status for %s", w.Repo)
		}
	}
	if calls != 5 || messages != 1 {
		t.Fatalf("calls=%d warnings=%d", calls, messages)
	}
}

func TestCommands(t *testing.T) {
	calls := 0
	var answer, markup string
	b := testBot(t, func(r *http.Request) *http.Response {
		if r.URL.Path == "/repos/x/y" {
			return response(200, `{"default_branch":"trunk"}`)
		}
		calls++
		return response(200, "["+item("a")+"]")
	}, func(v url.Values) int { answer = v.Get("text"); markup = v.Get("reply_markup"); return 200 })
	for _, cmd := range []string{"/watch x/..", "/watch invalid", "/watch x/y/a", "/latest x/y?param", "/watch a/b c d"} {
		checkErr(t, b.handle(command(cmd)))
		if !strings.Contains(answer, "Usage") {
			t.Fatal(answer)
		}
	}
	checkErr(t, b.handle(command("/latest x/y")))
	if !strings.Contains(answer, "trunk") {
		t.Fatal("missing default branch")
	}
	if len(getWatches(t, b)) != 0 {
		t.Fatal("preview added subscription")
	}
	checkErr(t, b.handle(command("/watch x/y")))
	checkErr(t, b.handle(command("/watch X/Y")))
	checkErr(t, b.handle(command("/listintegrations")))
	if !strings.Contains(markup, "x/y") || !strings.Contains(answer, "1 watching") || calls != 2 || len(getWatches(t, b)) != 1 {
		t.Fatal(answer)
	}
	checkErr(t, b.handle(command("/unwatch x/y")))
	if len(getWatches(t, b)) != 0 {
		t.Fatal(getWatches(t, b))
	}
}

func TestTelegramFailure(t *testing.T) {
	b := testBot(t, nil, func(url.Values) int { return 429 })
	if b.post(Destination{ChatID: "42"}, "hello", nil) == nil || time.Until(b.telegramRetry) < 29*time.Second {
		t.Fatal("ignored retry_after")
	}
	b.telegramRetry = time.Time{}
	b.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) { return nil, errors.New(r.URL.String()) })
	if err := b.post(Destination{ChatID: "42"}, "hello", nil); err == nil || strings.Contains(err.Error(), "fake") {
		t.Fatal("token exposed or missing error")
	}
}

func TestConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	checkErr(t, os.WriteFile(path, []byte(`# config
TELEGRAM_BOT_TOKEN="123:dummy"
TELEGRAM_CHAT_ID=42
GITHUB_POLL_INTERVAL=60
GITHUB_TOKEN_TEST_ORG=example
DATABASE_PATH=data/state.db
`), 0600))
	t.Setenv("TELEGRAM_BOT_TOKEN", "123:override")
	t.Setenv("TELEGRAM_CHAT_ID", "42")
	t.Setenv("TELEGRAM_OWNER_ID", "")
	t.Setenv("TELEGRAM_TOPIC_ID", "")
	t.Setenv("GITHUB_POLL_INTERVAL", "30")
	t.Setenv("DATABASE_PATH", "data/state.db")
	cfg, err := getMainConfig(path)
	checkErr(t, err)
	if cfg.Sleep != 30 || cfg.BotToken != "123:override" || cfg.GithubTokens["GITHUB_TOKEN_TEST_ORG"] != "example" || cfg.DatabasePath != "data/state.db" {
		t.Fatal("unexpected configuration")
	}
	for _, entry := range []string{"TELEGRAM_CHAT_ID=-42", "GITHUB_POLL_INTERVAL=1", "GITHUB_POLL_INTERVAL=abc"} {
		if _, err := parseConfig(map[string]string{"TELEGRAM_BOT_TOKEN": "123:dummy"}, []string{entry}); err == nil {
			t.Fatal("accepted invalid configuration")
		}
	}
}

func TestImport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	legacy := filepath.Join(dir, "cache.json")
	sha := strings.Repeat("e", 40)
	data := fmt.Sprintf(`{"chat_id":"42","watches":[{"repo":"test/repo","branch":"develop","sha":"%s","etag":"v1"}]}`, sha)
	checkErr(t, os.WriteFile(legacy, []byte(data), 0600))
	if db, err := openDatabase(path, "51"); err == nil {
		db.Close()
		t.Fatal("foreign cache accepted")
	}
	db, err := openDatabase(path, "42")
	checkErr(t, err)
	b := &Bot{db: db}
	if watches := getWatches(t, b); len(watches) != 1 || watches[0].SHA != sha || watches[0].ETag != "v1" {
		t.Fatal("incorrect import")
	}
	_, err = db.Exec("DELETE FROM watches")
	checkErr(t, err)
	checkErr(t, db.Close())
	db, err = openDatabase(path, "42")
	checkErr(t, err)
	defer db.Close()
	b.db = db
	if len(getWatches(t, b)) != 0 {
		t.Fatal("reimported deleted subscriptions")
	}
}

func TestTokenSelection(t *testing.T) {
	b := testBot(t, func(req *http.Request) *http.Response {
		expected := "Bearer fallback"
		if req.URL.Path == "/repos/private/test/commits" {
			expected = "Bearer keyA"
		}
		if req.Header.Get("Authorization") != expected {
			t.Fatal("token selection incorrect")
		}
		return response(200, "["+item("a")+"]")
	}, nil)
	b.config.GithubTokens["GITHUB_TOKEN"] = "fallback"
	for _, repo := range []string{"third/test", "private/test"} {
		_, _, err := b.latest(Watch{Repo: repo})
		checkErr(t, err)
	}
}

func TestHistoryChanges(t *testing.T) {
	for _, tc := range []struct {
		name     string
		code     int
		body     string
		expected string
		links    int
	}{
		{"unavailable", 404, "", "History unavailable", 1},
		{"rollback", 200, `{"status":"behind","total_commits":0,"commits":[]}`, "moved back", 1},
		{"rewrite", 200, `{"status":"diverged","total_commits":1,"commits":[` + item("b") + "]}", "history changed", 1},
		{"large batch", 200, `{"status":"ahead","total_commits":400,"commits":[` + strings.Repeat(item("b")+",", 249) + item("c") + "]}", "395 earlier", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var text string
			b := testBot(t, func(r *http.Request) *http.Response { return response(tc.code, tc.body) }, func(v url.Values) int { text = v.Get("text"); return 200 })
			checkErr(t, b.notify(Watch{Destination: Destination{ChatID: "42"}, Repo: "test/repo", Branch: "<branch>", SHA: strings.Repeat("a", 40)}, Commit{SHA: strings.Repeat("c", 40)}))
			if !strings.Contains(text, tc.expected) || strings.Count(text, "/commit/") != tc.links || !strings.Contains(text, "&lt;branch&gt;") {
				t.Fatal(text)
			}
		})
	}
}

func TestUpdates(t *testing.T) {
	b := testBot(t, nil, nil)
	b.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/bot123:fake/getUpdates" || req.FormValue("offset") != "25" || req.FormValue("timeout") != "20" {
			t.Fatal("invalid polling request")
		}
		return response(200, `{"ok":true,"result":[{"update_id":26,"message":{"chat":{"type":"private","id":42},"from":{"id":42},"text":"/list"}}]}`), nil
	})
	updates, err := b.getUpdates(25, 20)
	checkErr(t, err)
	if len(updates) != 1 || updates[0].ID != 26 || updates[0].Message.From.ID != 42 || updates[0].Message.Text != "/list" {
		t.Fatal(updates)
	}
}

func TestSharedBranchAndDefaultCache(t *testing.T) {
	commits, metadata := 0, 0
	b := testBotAnyChat(t, func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case "/repos/x/y/commits":
			commits++
			return response(200, "["+item("c")+"]")
		case "/repos/x/y/compare/" + strings.Repeat("a", 40) + "..." + strings.Repeat("c", 40):
			return response(200, `{"status":"ahead","total_commits":1,"commits":[`+item("c")+"]}")
		case "/repos/x/y":
			metadata++
			return response(200, `{"default_branch":"trunk"}`)
		}
		t.Fatal(r.URL)
		return nil
	}, func(url.Values) int { return 200 })
	for _, chat := range []string{"42", "-100", "-200"} {
		_, err := b.db.Exec(insertWatch, chat, 0, "x/y", "", strings.Repeat("a", 40), "", false)
		checkErr(t, err)
	}
	checkErr(t, b.poll())
	if commits != 1 || metadata != 1 || b.heads != nil {
		t.Fatalf("commits=%d metadata=%d", commits, metadata)
	}
	checkErr(t, b.poll())
	if commits != 2 {
		t.Fatal("poll reused a previous result")
	}
	info, err := os.Stat(b.config.DatabasePath)
	checkErr(t, err)
	if info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
}

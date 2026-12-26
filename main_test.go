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
			if req.PostForm.Get("chat_id") != "42" {
				t.Fatal("wrong recipient")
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
	return &Bot{config: MainConfig{BotToken: "123:fake", ChatId: "42", GithubTokens: map[string]string{"private": "keyA", "other": "keyB"}},
		cache: Cache{ChatId: "42"}, client: client, filename: filepath.Join(t.TempDir(), "cache.json"), username: "mybot", githubRetry: map[string]time.Time{}}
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
	b.cache.ChatId = "55"
	if b.poll() == nil {
		t.Fatal("foreign cache accepted")
	}
	checkErr(t, writeCache(b.filename, b.cache))
	if _, err := loadCache(b.filename, "42"); err == nil {
		t.Fatal("loaded someone else's watches")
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
	b.config.ChatId = ""
	checkErr(t, b.handle(command("/watch private/repo")))
	checkErr(t, b.handle(command("/start")))
	if count != 1 || b.config.ChatId != "" {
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
	if len(b.cache.Watches) != 1 || b.cache.Watches[0].SHA != sha {
		t.Fatal(b.cache)
	}
	changed = true
	checkErr(t, b.poll())
	cache, err := loadCache(b.filename, "42")
	checkErr(t, err)
	if cache.Watches[0].SHA != sha || cache.Watches[0].ETag != "v1" {
		t.Fatal("cursor advanced on send failure")
	}
	b.cache = cache
	fail = false
	checkErr(t, b.poll())
	checkErr(t, b.poll())
	if len(messages) != 2 || b.cache.Watches[0].SHA != next {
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
	raw, err := os.ReadFile(b.filename)
	checkErr(t, err)
	if strings.Contains(string(raw), "keyA") || strings.Contains(string(raw), "fake") {
		t.Fatal("credentials in cache")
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
		b.cache.Watches = append(b.cache.Watches, Watch{Repo: repo, SHA: strings.Repeat("a", 40)})
	}
	checkErr(t, b.poll())
	checkErr(t, b.poll())
	if calls != 5 || messages != 1 || !b.cache.Watches[0].AccessError {
		t.Fatalf("calls=%d warnings=%d", calls, messages)
	}
}

func TestCommands(t *testing.T) {
	calls := 0
	var answer string
	b := testBot(t, func(r *http.Request) *http.Response { calls++; return response(200, "["+item("a")+"]") }, func(v url.Values) int { answer = v.Get("text"); return 200 })
	for _, cmd := range []string{"/watch x/..", "/watch invalid", "/watch x/y/a", "/latest x/y?param", "/watch a/b c d"} {
		checkErr(t, b.handle(command(cmd)))
		if !strings.Contains(answer, "Usage") {
			t.Fatal(answer)
		}
	}
	checkErr(t, b.handle(command("/latest x/y")))
	if len(b.cache.Watches) != 0 {
		t.Fatal("preview added subscription")
	}
	checkErr(t, b.handle(command("/watch x/y")))
	checkErr(t, b.handle(command("/watch X/Y")))
	checkErr(t, b.handle(command("/listintegrations")))
	if !strings.Contains(answer, "x/y") || calls != 2 || len(b.cache.Watches) != 1 {
		t.Fatal(answer)
	}
	checkErr(t, b.handle(command("/unwatch x/y")))
	if len(b.cache.Watches) != 0 {
		t.Fatal(b.cache)
	}
}

func TestTelegramFailure(t *testing.T) {
	b := testBot(t, nil, func(url.Values) int { return 429 })
	if b.post("hello", nil) == nil || time.Until(b.telegramRetry) < 29*time.Second {
		t.Fatal("ignored retry_after")
	}
	b.telegramRetry = time.Time{}
	b.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) { return nil, errors.New(r.URL.String()) })
	if err := b.post("hello", nil); err == nil || strings.Contains(err.Error(), "fake") {
		t.Fatal("token exposed or missing error")
	}
}

func TestConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	checkErr(t, os.WriteFile(path, []byte(`{"chat_id":"42","bot_token":"123:dummy","github_tokens":{"Test":"token"}}`), 0600))
	cfg, err := getMainConfig(path)
	checkErr(t, err)
	if cfg.Sleep != 300 || cfg.GithubTokens["test"] != "token" {
		t.Fatal("unexpected config")
	}
	checkErr(t, os.WriteFile(path, []byte(`{"chat_id":"-42","bot_token":"123:dummy"}`), 0600))
	if _, err := getMainConfig(path); err == nil {
		t.Fatal("allowed negative group ID")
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
			checkErr(t, b.notify(Watch{Repo: "test/repo", Branch: "<branch>", SHA: strings.Repeat("a", 40)}, Commit{SHA: strings.Repeat("c", 40)}))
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

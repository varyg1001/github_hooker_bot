package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/varyg1001/github_hooker_bot/internal/config"
	"github.com/varyg1001/github_hooker_bot/internal/github"
	"github.com/varyg1001/github_hooker_bot/internal/store"
	"github.com/varyg1001/github_hooker_bot/internal/telegram"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func testBot(t *testing.T, ghHandler func(*http.Request) *http.Response, tgHandler func(url.Values) int) *Bot {
	t.Helper()
	if tgHandler == nil {
		return testBotAnyChat(t, ghHandler, nil)
	}
	return testBotAnyChat(t, ghHandler, func(v url.Values) int {
		if v.Get("chat_id") != "42" {
			t.Fatal("wrong recipient")
		}
		return tgHandler(v)
	})
}

func testBotAnyChat(t *testing.T, ghHandler func(*http.Request) *http.Response, tgHandler func(url.Values) int) *Bot {
	t.Helper()
	client := &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Host {
		case "api.github.com":
			if ghHandler == nil || req.Method != "GET" {
				t.Fatalf("unexpected GitHub request %s", req.URL)
			}
			return ghHandler(req), nil
		case "api.telegram.org":
			if tgHandler == nil || req.URL.Path != "/bot123:fake/sendMessage" || req.Header.Get("Authorization") != "" {
				t.Fatal("unexpected Telegram request")
			}
			if err := req.ParseForm(); err != nil {
				t.Fatal(err)
			}
			status := tgHandler(req.PostForm)
			if status == 200 {
				return response(status, `{"ok":true,"result":{}}`), nil
			}
			return response(status, `{"ok":false,"parameters":{"retry_after":30}}`), nil
		}
		t.Fatal("unexpected host")
		return nil, nil
	})}
	filename := filepath.Join(t.TempDir(), "state.db")
	cfg := config.Config{DatabasePath: filename, BotToken: "123:fake", OwnerID: "42", PollInterval: 300,
		GitHubTokens: map[string]string{"GITHUB_TOKEN_PRIVATE": "keyA", "GITHUB_TOKEN_OTHER": "keyB"}}
	b := newBot(context.Background(), cfg, client)
	b.username = "mybot"
	s, err := store.Open(filename, "42")
	checkErr(t, err)
	b.useStore(s)
	t.Cleanup(func() { b.Close() })
	return b
}

// restart simulates a process restart: the database is reopened and
// in-memory GitHub state such as discovered tokens is lost.
func restart(t *testing.T, b *Bot) {
	t.Helper()
	checkErr(t, b.Close())
	tokens := b.gh.Tokens
	*b.gh = github.Client{HTTP: b.client, Ctx: b.ctx, Tokens: tokens, RetryAt: make(map[string]time.Time)}
	s, err := store.Open(b.config.DatabasePath, b.config.OwnerID)
	checkErr(t, err)
	b.useStore(s)
}

func addWatch(b *Bot, chat string, topic int64, repo, branch, sha, etag string, accessError bool) (bool, error) {
	return b.store.AddWatch(store.Watch{Destination: telegram.Destination{ChatID: chat, TopicID: topic}, Repo: repo, Branch: branch, SHA: sha, ETag: etag, AccessError: accessError})
}

func withContext(b *Bot, ctx context.Context) {
	b.ctx, b.gh.Ctx, b.tg.Ctx = ctx, ctx, ctx
}

func getWatches(t *testing.T, b *Bot) []store.Watch {
	t.Helper()
	watches, err := b.store.Watches(nil)
	checkErr(t, err)
	return watches
}

func command(text string) telegram.Message {
	msg := telegram.Message{Text: text}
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
	if other, err := store.Open(b.config.DatabasePath, "55"); err == nil {
		other.Close()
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
		if r.Header.Get("Authorization") != "Bearer keyA" || r.Header.Get("X-GitHub-Api-Version") != "2026-03-10" {
			t.Fatal("wrong token or GitHub API version")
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
	restart(t, b)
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
		_, err := addWatch(b, "42", 0, repo, "", strings.Repeat("a", 40), "", false)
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
	if b.post(telegram.Destination{ChatID: "42"}, "hello", nil) == nil || time.Until(b.tg.RetryAt) < 29*time.Second {
		t.Fatal("ignored retry_after")
	}
	b.tg.RetryAt = time.Time{}
	b.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) { return nil, errors.New(r.URL.String()) })
	if err := b.post(telegram.Destination{ChatID: "42"}, "hello", nil); err == nil || strings.Contains(err.Error(), "fake") {
		t.Fatal("token exposed or missing error")
	}
}

func TestHistoryChanges(t *testing.T) {
	for _, tc := range []struct {
		name     string
		code     int
		body     string
		expected string
		links    int
		markup   string
	}{
		{"unavailable", 404, "", "History unavailable", 1, ""},
		{"uncomparable 422", 422, "", "History unavailable", 1, ""},
		{"unexpected status", 200, `{"status":"identical","total_commits":0,"commits":[]}`, "History unavailable", 1, ""},
		{"rollback", 200, `{"status":"behind","total_commits":0,"commits":[]}`, "moved back", 1, "/commit/" + strings.Repeat("c", 40)},
		{"rewrite", 200, `{"status":"diverged","total_commits":1,"commits":[` + item("b") + "]}", "history changed", 1, "/commit/" + strings.Repeat("c", 40)},
		{"large batch", 200, `{"status":"ahead","total_commits":400,"commits":[` + strings.Repeat(item("b")+",", 249) + item("c") + "]}", "395 earlier", 5, "compare/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var text, markup string
			b := testBot(t, func(r *http.Request) *http.Response { return response(tc.code, tc.body) }, func(v url.Values) int {
				text = v.Get("text")
				markup = v.Get("reply_markup")
				return 200
			})
			checkErr(t, b.notify(store.Watch{Destination: telegram.Destination{ChatID: "42"}, Repo: "test/repo", Branch: "<branch>", SHA: strings.Repeat("a", 40)}, github.Commit{SHA: strings.Repeat("c", 40)}))
			if !strings.Contains(text, tc.expected) || strings.Count(text, "/commit/") != tc.links || !strings.Contains(text, "&lt;branch&gt;") {
				t.Fatal(text)
			}
			if tc.markup != "" && !strings.Contains(markup, tc.markup) {
				t.Fatalf("expected %q in %s", tc.markup, markup)
			}
		})
	}
}

func TestCompareLargeBatchFetchesLatest(t *testing.T) {
	headSHA := strings.Repeat("f", 40)
	head := github.Commit{SHA: headSHA}
	head.Commit.Message = "Latest head commit"
	head.Commit.Author.Name = "Alice"

	t.Run("fetches latest 5", func(t *testing.T) {
		var text string
		fetchedLatest := false
		b := testBot(t, func(r *http.Request) *http.Response {
			if strings.Contains(r.URL.Path, "/compare/") {
				return response(200, `{"status":"ahead","total_commits":300,"commits":[`+strings.Repeat(item("1")+",", 249)+item("2")+"]}")
			}
			if r.URL.Path == "/repos/test/repo/commits" && r.URL.Query().Get("sha") == headSHA && r.URL.Query().Get("per_page") == "5" {
				fetchedLatest = true
				return response(200, "["+item("f")+","+item("e")+","+item("d")+","+item("c")+","+item("b")+"]")
			}
			t.Fatalf("unexpected request %s", r.URL)
			return nil
		}, func(v url.Values) int { text = v.Get("text"); return 200 })
		checkErr(t, b.notify(store.Watch{Destination: telegram.Destination{ChatID: "42"}, Repo: "test/repo", Branch: "main", SHA: strings.Repeat("a", 40)}, head))
		if !fetchedLatest || !strings.Contains(text, "295 earlier") || strings.Index(text, "bbbbbbb") > strings.Index(text, "fffffff") {
			t.Fatal(text)
		}
	})

	t.Run("falls back to head on error", func(t *testing.T) {
		var text string
		b := testBot(t, func(r *http.Request) *http.Response {
			if strings.Contains(r.URL.Path, "/compare/") {
				return response(200, `{"status":"ahead","total_commits":300,"commits":[`+strings.Repeat(item("1")+",", 249)+item("2")+"]}")
			}
			return response(500, "")
		}, func(v url.Values) int { text = v.Get("text"); return 200 })
		checkErr(t, b.notify(store.Watch{Destination: telegram.Destination{ChatID: "42"}, Repo: "test/repo", Branch: "main", SHA: strings.Repeat("a", 40)}, head))
		if !strings.Contains(text, "299 earlier") || !strings.Contains(text, "fffffff") || !strings.Contains(text, "Latest head commit") {
			t.Fatal(text)
		}
	})
}

func TestMovedRepository(t *testing.T) {
	calls := 0
	var warnings []string
	b := testBot(t, func(r *http.Request) *http.Response {
		calls++
		return response(301, "")
	}, func(v url.Values) int {
		warnings = append(warnings, v.Get("text"))
		return 200
	})
	_, err := addWatch(b, "42", 0, "old/repo", "main", strings.Repeat("a", 40), "", false)
	checkErr(t, err)
	checkErr(t, b.poll())
	if calls != 1 || len(warnings) != 1 || !strings.Contains(warnings[0], "moved or was renamed") {
		t.Fatalf("calls=%d warnings=%v", calls, warnings)
	}
	if !getWatches(t, b)[0].AccessError {
		t.Fatal("expected AccessError to be recorded")
	}
}

func TestGracefulShutdownAndTelegramRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := testBot(t, func(r *http.Request) *http.Response {
		return response(200, "["+item("b")+"]")
	}, nil)
	withContext(b, ctx)
	b.config.PollInterval = 300
	var polls atomic.Int32
	b.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/bot123:fake/getMe":
			return response(200, `{"ok":true,"result":{"username":"mybot"}}`), nil
		case "/bot123:fake/setMyCommands":
			return response(200, `{"ok":true,"result":true}`), nil
		case "/repos/test/repo/commits":
			n := polls.Add(1)
			if n == 2 {
				cancel()
			}
			return response(200, "["+item("b")+"]"), nil
		case "/repos/test/repo/compare/" + strings.Repeat("a", 40) + "..." + strings.Repeat("b", 40):
			return response(200, `{"status":"ahead","total_commits":1,"commits":[`+item("b")+"]}"), nil
		case "/bot123:fake/sendMessage":
			return response(429, `{"ok":false,"parameters":{"retry_after":1}}`), nil
		case "/bot123:fake/getUpdates":
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		t.Fatalf("unexpected request %s", req.URL)
		return nil, nil
	})
	_, err := addWatch(b, "42", 0, "test/repo", "main", strings.Repeat("a", 40), "", false)
	checkErr(t, err)

	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- b.Run() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		cancel()
		t.Fatal("run did not reschedule after Telegram 429 or exit on cancel")
	}
	if polls.Load() < 2 || time.Since(start) > 4*time.Second {
		t.Fatalf("polls=%d elapsed=%v", polls.Load(), time.Since(start))
	}
}

func TestStartProfileAndRegisterCommands(t *testing.T) {
	prev := startupBackoff
	startupBackoff = time.Millisecond
	t.Cleanup(func() { startupBackoff = prev })

	attempts := 0
	var commandsPayload string
	b := testBot(t, nil, nil)
	b.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/bot123:fake/getMe":
			attempts++
			if attempts < 3 {
				return response(502, `{"ok":false,"description":"Bad Gateway"}`), nil
			}
			return response(200, `{"ok":true,"result":{"username":"MyBot"}}`), nil
		case "/bot123:fake/setMyCommands":
			checkErr(t, req.ParseForm())
			commandsPayload = req.PostForm.Get("commands")
			return response(200, `{"ok":true,"result":true}`), nil
		}
		t.Fatalf("unexpected request %s", req.URL)
		return nil, nil
	})
	username, err := b.startProfile()
	checkErr(t, err)
	if username != "MyBot" || attempts != 3 {
		t.Fatalf("username=%q attempts=%d", username, attempts)
	}
	checkErr(t, b.registerCommands())
	for _, cmd := range []string{`"list"`, `"watch"`, `"latest"`, `"unwatch"`, `"status"`, `"settings"`, `"id"`, `"help"`} {
		if !strings.Contains(commandsPayload, cmd) {
			t.Fatalf("missing %s in %s", cmd, commandsPayload)
		}
	}

	attempts = 0
	b.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		attempts++
		return response(401, `{"ok":false,"description":"Unauthorized"}`), nil
	})
	if _, err := b.startProfile(); err == nil || attempts != 1 {
		t.Fatalf("expected fast fail on 401, attempts=%d err=%v", attempts, err)
	}
}

func TestStatusCommand(t *testing.T) {
	replies := make(map[string]string)
	b := testBotAnyChat(t, nil, func(v url.Values) int {
		replies[v.Get("chat_id")] = v.Get("text")
		return 200
	})
	b.lastPoll = time.Now().Add(-15 * time.Second)
	b.gh.RetryAt["keyA"] = time.Now().Add(45 * time.Second)
	b.gh.RetryAt[""] = time.Now().Add(30 * time.Second)
	b.tg.RetryAt = time.Now().Add(10 * time.Second)
	sha := strings.Repeat("a", 40)
	_, err := addWatch(b, "42", 0, "private/one", "main", sha, "", true)
	checkErr(t, err)
	_, err = addWatch(b, "42", 0, "private/two", "main", sha, "", false)
	checkErr(t, err)
	_, err = b.store.Pause(store.Watch{Destination: telegram.Destination{ChatID: "42"}, Repo: "private/two", Branch: "main"})
	checkErr(t, err)
	_, err = addWatch(b, "-100", 0, "group/one", "main", sha, "", false)
	checkErr(t, err)

	// Reset telegramRetry just to allow the reply sendMessage in the mock.
	b.tg.RetryAt = time.Time{}
	checkErr(t, b.handle(command("/status")))
	dm := replies["42"]
	for _, want := range []string{"2 active, 1 paused, 1 access errors", "Destinations · 2", "GitHub tokens · 2 configured (1 cooling down)", "GitHub anonymous · cooling down", "Last poll ·"} {
		if !strings.Contains(dm, want) {
			t.Fatalf("missing %q in DM status:\n%s", want, dm)
		}
	}
	for _, secret := range []string{"keyA", "keyB", "GITHUB_TOKEN_"} {
		if strings.Contains(dm, secret) {
			t.Fatalf("status leaked %q", secret)
		}
	}

	checkErr(t, b.handle(groupCommand("/status", -100, 0)))
	grp := replies["-100"]
	if !strings.Contains(grp, "1 active, 0 paused, 0 access errors") {
		t.Fatalf("unexpected group status:\n%s", grp)
	}
	for _, leak := range []string{"Destinations", "GitHub tokens", "GitHub anonymous", "private/"} {
		if strings.Contains(grp, leak) {
			t.Fatalf("group status leaked %q:\n%s", leak, grp)
		}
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
		_, err := addWatch(b, chat, 0, "x/y", "", strings.Repeat("a", 40), "", false)
		checkErr(t, err)
	}
	checkErr(t, b.poll())
	if commits != 1 || metadata != 1 {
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

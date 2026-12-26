package bot

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/varyg1001/github_hooker_bot/internal/store"
	"github.com/varyg1001/github_hooker_bot/internal/telegram"
)

type menuTest struct {
	t         *testing.T
	b         *Bot
	screen    url.Values
	messageID int64
	posts     []url.Values
	calls     int
	ack       string
}

func newMenuTest(t *testing.T) *menuTest {
	env := &menuTest{t: t, b: testBotAnyChat(t, nil, nil)}
	env.b.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "api.github.com" {
			env.calls++
			switch req.URL.Path {
			case "/user/repos":
				switch req.Header.Get("Authorization") {
				case "Bearer keyA":
					return response(200, `[{"full_name":"Private/Test","default_branch":"main"}]`), nil
				case "Bearer keyB":
					return response(200, `[{"full_name":"private/test","default_branch":"main"},{"full_name":"other/hidden"}]`), nil
				}
			case "/repos/private/test/branches":
				return response(200, `[{"name":"main"},{"name":"dev/next"}]`), nil
			case "/repos/private/test/commits":
				return response(200, "["+item("a")+"]"), nil
			case "/repos/private/test":
				return response(200, `{"default_branch":"main"}`), nil
			}
			t.Fatal(req.URL.Path)
		}
		checkErr(t, req.ParseForm())
		v := req.PostForm
		switch req.URL.Path {
		case "/bot123:fake/answerCallbackQuery":
			env.ack = v.Get("text")
			return response(200, `{"ok":true,"result":true}`), nil
		case "/bot123:fake/sendMessage":
			env.messageID++
			env.posts = append(env.posts, v)
		case "/bot123:fake/editMessageText":
			if v.Get("message_id") != strconv.FormatInt(env.messageID, 10) && v.Get("message_id") != env.screen.Get("message_id") {
				t.Fatal("wrong message edited")
			}
		default:
			t.Fatal(req.URL.Path)
		}
		id := v.Get("message_id")
		if id == "" {
			id = strconv.FormatInt(env.messageID, 10)
			v.Set("message_id", id)
		}
		if v.Get("reply_markup") != "" {
			env.screen = v
		}
		return response(200, `{"ok":true,"result":{"message_id":`+id+`}}`), nil
	})
	return env
}

func (e *menuTest) key(label string) telegram.Button {
	e.t.Helper()
	var keyboard struct {
		InlineKeyboard [][]telegram.Button `json:"inline_keyboard"`
	}
	checkErr(e.t, json.Unmarshal([]byte(e.screen.Get("reply_markup")), &keyboard))
	for _, row := range keyboard.InlineKeyboard {
		for _, k := range row {
			if k.Text == label {
				return k
			}
		}
	}
	e.t.Fatalf("missing button %q in %v", label, e.screen)
	return telegram.Button{}
}

func (e *menuTest) click(label string) {
	e.t.Helper()
	k := e.key(label)
	if k.URL != "" {
		u, err := url.Parse(k.URL)
		checkErr(e.t, err)
		if u.Host != "t.me" || len(u.Query().Get("start")) > 64 {
			e.t.Fatal("invalid deep link")
		}
		checkErr(e.t, e.b.handle(command("/start "+u.Query().Get("start"))))
		return
	}
	if len(k.CallbackData) > 64 || k.CallbackData == "" {
		e.t.Fatal("invalid callback")
	}
	q := e.callback(k.CallbackData)
	e.ack = "not answered"
	checkErr(e.t, e.b.handleUpdate(telegram.Update{Callback: q}))
	if e.ack != "" {
		e.t.Fatal(e.ack)
	}
}

func (e *menuTest) callback(data string) *telegram.CallbackQuery {
	q := &telegram.CallbackQuery{ID: "test", Data: data}
	q.From.ID = 42
	q.Message.ID, _ = strconv.ParseInt(e.screen.Get("message_id"), 10, 64)
	q.Message.Chat.ID, _ = strconv.ParseInt(e.screen.Get("chat_id"), 10, 64)
	return q
}

func TestPrivateSelectionAndManagement(t *testing.T) {
	e := newMenuTest(t)
	b := e.b
	b.config.DefaultChat = telegram.Destination{ChatID: "-600"}
	msg := groupCommand("/list@mybot", -900, 13)
	msg.Chat.Title = "Example & Co"
	checkErr(t, b.handle(msg))
	if e.calls != 0 || e.key("+ Add repository").URL == "" {
		t.Fatal("private discovery started in group")
	}
	link, _ := url.Parse(e.key("+ Add repository").URL)
	wrong := command("/start " + link.Query().Get("start"))
	wrong.From.ID = 88
	wrong.Chat.ID = 88
	checkErr(t, b.handle(wrong))
	if e.calls != 0 {
		t.Fatal("unauthorized deep link")
	}
	e.click("+ Add repository")
	if e.screen.Get("chat_id") != "42" || !strings.Contains(e.screen.Get("text"), "Example &amp; Co · topic 13") || strings.Count(e.screen.Get("reply_markup"), "private/test") != 1 {
		t.Fatal(e.screen)
	}
	e.click("private/test")
	e.click("Follow default · main")
	watches := getWatches(t, b)
	if len(watches) != 1 || watches[0].Destination != (telegram.Destination{ChatID: "-900", TopicID: 13}) || watches[0].Branch != "" {
		t.Fatal(watches)
	}
	last := e.posts[len(e.posts)-1]
	if last.Get("chat_id") != "-900" || last.Get("message_thread_id") != "13" || !strings.Contains(last.Get("text"), "Watching") {
		t.Fatal("wrong confirmation destination")
	}
	e.click("private/test")
	e.click("Pause notifications")
	before := e.calls
	checkErr(t, b.poll())
	if !getWatches(t, b)[0].Paused || before != e.calls {
		t.Fatal("paused watch still polling")
	}
	e.click("Resume notifications")
	e.click("Change branch")
	e.click("dev/next")
	w := getWatches(t, b)[0]
	if w.Paused || w.Branch != "dev/next" {
		t.Fatal(w)
	}
	e.click("private/test · dev/next")
	e.click("Unwatch")
	e.click("Confirm unwatch")
	if len(getWatches(t, b)) != 0 {
		t.Fatal("watch was not removed")
	}
	for _, p := range e.posts {
		if p.Get("chat_id") != "42" && strings.Contains(p.Encode(), "hidden") {
			t.Fatal("other repo name leaked into group")
		}
	}
}

func TestVisibilityAndOwnerChecks(t *testing.T) {
	e := newMenuTest(t)
	msg := groupCommand("/list", -900, 15)
	checkErr(t, e.b.handle(msg))
	e.click("Settings")
	e.click("Menu visibility · Private")
	if visible, _ := e.b.store.GroupMenu("-900"); visible {
		t.Fatal("no confirmation")
	}
	e.click("Enable group menus")
	restart(t, e.b)
	if visible, _ := e.b.store.GroupMenu("-901"); visible {
		t.Fatal("unrelated group changed")
	}
	checkErr(t, e.b.handle(groupCommand("/list", -900, 25)))
	k := e.key("+ Add repository")
	if k.CallbackData == "" {
		t.Fatal("setting did not persist across topics and restart")
	}
	q := e.callback(k.CallbackData)
	q.From.ID = 99
	checkErr(t, e.b.handleUpdate(telegram.Update{Callback: q}))
	if e.calls != 0 || !strings.Contains(e.ack, "owner") {
		t.Fatal("non-owner could browse")
	}
	q.From.ID = 42
	q.Message.ID++
	checkErr(t, e.b.handleUpdate(telegram.Update{Callback: q}))
	if e.calls != 0 || !strings.Contains(e.ack, "expired") {
		t.Fatal("wrong message accepted")
	}
	e.click("+ Add repository")
	if e.screen.Get("chat_id") != "-900" || !strings.Contains(e.screen.Get("reply_markup"), "hidden") {
		t.Fatal("group selection unavailable")
	}
	e.click("Back")
	e.click("Settings")
	e.click("Menu visibility · Group")
	if group, _ := e.b.store.GroupMenu("-900"); group {
		t.Fatal("could not restore private setting")
	}
	checkErr(t, e.b.handle(msg))
	for _, m := range e.b.menus {
		m.expires = time.Now().Add(-time.Minute)
	}
	e.click("+ Add repository")
	if !strings.Contains(e.posts[len(e.posts)-1].Get("text"), "expired") {
		t.Fatal("expired menu accepted")
	}
}

func TestSearchAndPagination(t *testing.T) {
	e := newMenuTest(t)
	checkErr(t, e.b.handle(command("/list HIDDEN")))
	if strings.Contains(e.screen.Get("reply_markup"), "private/test") {
		t.Fatal("filter ignored")
	}
	e.key("other/hidden")
	for i := range 10 {
		_, err := addWatch(e.b, "42", 0, fmt.Sprintf("a/r%d", i), "", strings.Repeat("a", 40), "", false)
		checkErr(t, err)
	}
	checkErr(t, e.b.handle(command("/list")))
	e.key("1 / 2")
	e.key("a/r7")
	e.click("›")
	e.key("2 / 2")
	e.key("a/r9")
	e.click("‹")
	e.key("a/r0")
}

func TestPickerBackPreservesFilterWithoutRefetch(t *testing.T) {
	e := newMenuTest(t)
	e.b.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "api.github.com" {
			switch req.URL.Path {
			case "/user/repos":
				e.calls++
				return response(200, `[{"full_name":"private/test"},{"full_name":"other/hidden"}]`), nil
			case "/repos/other/hidden/branches":
				return response(200, `[{"name":"main"}]`), nil
			}
			t.Fatal(req.URL.Path)
		}
		checkErr(t, req.ParseForm())
		v := req.PostForm
		switch req.URL.Path {
		case "/bot123:fake/answerCallbackQuery":
			e.ack = v.Get("text")
			return response(200, `{"ok":true,"result":true}`), nil
		case "/bot123:fake/sendMessage":
			e.messageID++
			e.posts = append(e.posts, v)
		case "/bot123:fake/editMessageText":
		default:
			t.Fatal(req.URL.Path)
		}
		id := v.Get("message_id")
		if id == "" {
			id = strconv.FormatInt(e.messageID, 10)
			v.Set("message_id", id)
		}
		if v.Get("reply_markup") != "" {
			e.screen = v
		}
		return response(200, `{"ok":true,"result":{"message_id":`+id+`}}`), nil
	})
	checkErr(t, e.b.handle(command("/list hidden")))
	callsAfterSearch := e.calls
	e.click("other/hidden")
	e.click("Back")
	if e.calls != callsAfterSearch {
		t.Fatalf("Back refetched /user/repos: before=%d after=%d", callsAfterSearch, e.calls)
	}
	if strings.Contains(e.screen.Get("reply_markup"), "private/test") {
		t.Fatal("Back lost active search filter")
	}
	e.key("other/hidden")
}

func TestMenuEdgeCases(t *testing.T) {
	e := newMenuTest(t)
	sha := strings.Repeat("a", 40)
	_, err := addWatch(e.b, "42", 0, "private/test", "main", sha, "", false)
	checkErr(t, err)
	_, err = addWatch(e.b, "42", 0, "private/test", "dev/next", sha, "", false)
	checkErr(t, err)

	m := &menu{bot: e.b, view: telegram.Destination{ChatID: "42"}, dest: telegram.Destination{ChatID: "42"}}
	checkErr(t, m.failure(fmt.Errorf("<boom>")))
	if !strings.Contains(e.screen.Get("text"), "&lt;boom&gt;") {
		t.Fatalf("failure did not escape HTML: %s", e.screen.Get("text"))
	}

	// Duplicate branch conflict on Change branch.
	checkErr(t, m.subscribe(store.Watch{Destination: m.dest, Repo: "private/test", Branch: "dev/next"}, &store.Watch{Destination: m.dest, Repo: "private/test", Branch: "main"}))
	if !strings.Contains(e.screen.Get("text"), "already watched") {
		t.Fatalf("expected conflict failure, got: %s", e.screen.Get("text"))
	}

	// Stale subscription in manage and pause.
	missing := store.Watch{Destination: m.dest, Repo: "private/test", Branch: "gone"}
	checkErr(t, m.manage(missing))
	if !strings.Contains(e.screen.Get("text"), "changed") {
		t.Fatalf("expected stale notice from manage, got: %s", e.screen.Get("text"))
	}
	checkErr(t, m.pause(missing))
	if !strings.Contains(e.screen.Get("text"), "changed") {
		t.Fatalf("expected stale notice from pause, got: %s", e.screen.Get("text"))
	}
}

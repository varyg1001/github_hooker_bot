package bot

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/varyg1001/github_hooker_bot/internal/telegram"
)

func groupCommand(text string, chat, topic int64) telegram.Message {
	m := command(text)
	m.Chat.Type = "supergroup"
	m.Chat.ID = chat
	m.IsTopic = topic > 0
	m.ThreadID = topic
	return m
}

func TestGroupAuthorization(t *testing.T) {
	b := testBot(t, nil, nil)
	m := groupCommand("/watch private/repo", -1001234567890, 34)
	m.From.ID = 202
	checkErr(t, b.handle(m))
	m.From.ID = 42
	m.SenderChat = []byte("{}")
	checkErr(t, b.handle(m))
	m.SenderChat = nil
	m.Forward = []byte("{}")
	checkErr(t, b.handle(m))
	checkErr(t, b.handle(groupCommand("/list@OtherBot", -1001234567890, 34)))
	b.config.OwnerID = ""
	checkErr(t, b.handle(groupCommand("/start", -1001234567890, 34)))
	if len(getWatches(t, b)) != 0 {
		t.Fatal("unauthorized group watch")
	}
}

func TestRoutingAndIsolation(t *testing.T) {
	changed := false
	failTopic := false
	var sent []url.Values
	b := testBotAnyChat(t, func(r *http.Request) *http.Response {
		if r.URL.Path == "/repos/private/repo" {
			return response(200, `{"default_branch":"main"}`)
		}
		if strings.Contains(r.URL.Path, "/compare/") {
			return response(200, `{"status":"ahead","total_commits":1,"commits":[`+item("b")+"]}")
		}
		if changed {
			return response(200, "["+item("b")+"]")
		}
		return response(200, "["+item("a")+"]")
	}, func(v url.Values) int {
		sent = append(sent, v)
		if failTopic && v.Get("message_thread_id") == "18" {
			return 502
		}
		return 200
	})
	b.config.DefaultChat = telegram.Destination{ChatID: "-1001234567890", TopicID: 17}
	const watch = "/watch@MyBot private/repo"
	checkErr(t, b.handle(command(watch)))
	if sent[0].Get("chat_id") != "42" || sent[0].Get("message_thread_id") != "" {
		t.Fatal("DM confirmation exposed")
	}
	checkErr(t, b.handle(groupCommand(watch, -1001234567890, 17)))
	if !strings.Contains(sent[1].Get("text"), "Already watching") {
		t.Fatal("duplicate not detected")
	}
	checkErr(t, b.handle(groupCommand(watch, -1001234567890, 18)))
	if sent[2].Get("chat_id") != "-1001234567890" || sent[2].Get("message_thread_id") != "18" {
		t.Fatal("confirmation in wrong topic")
	}
	ordinary := groupCommand(watch, -555, 0)
	ordinary.Chat.Type = "group"
	ordinary.ThreadID = 1234
	checkErr(t, b.handle(ordinary))
	if sent[3].Get("message_thread_id") != "" {
		t.Fatal("regular reply mistaken for topic")
	}
	checkErr(t, b.handle(command(watch+" --here")))
	if len(getWatches(t, b)) != 4 {
		t.Fatal("expected 4 destinations")
	}
	checkErr(t, b.handle(groupCommand("/list", -1001234567890, 19)))
	if strings.Contains(sent[5].Get("text"), "private/repo") {
		t.Fatal("list leaked to a different topic")
	}
	checkErr(t, b.handle(groupCommand("/unwatch private/repo", -1001234567890, 17)))
	if len(getWatches(t, b)) != 3 {
		t.Fatal("wrong number of watches after removal")
	}
	restart(t, b)
	sent = nil
	changed = true
	failTopic = true
	checkErr(t, b.poll())
	if len(sent) != 3 {
		t.Fatal("expected three deliveries")
	}
	want := map[string]bool{"-1001234567890/18": true, "-555/": true, "42/": true}
	for _, v := range sent {
		key := v.Get("chat_id") + "/" + v.Get("message_thread_id")
		if !want[key] || !strings.Contains(v.Get("text"), "1 new commit") || !strings.Contains(v.Get("text"), "<code>main</code>") || !strings.Contains(v.Get("reply_markup"), "View commit") {
			t.Fatal("unexpected delivery", key)
		}
		delete(want, key)
	}
	failTopic = false
	sent = nil
	checkErr(t, b.poll())
	if len(sent) != 1 || sent[0].Get("message_thread_id") != "18" {
		t.Fatal("failed delivery affected other watches")
	}
}

func TestPermanentDestinationErrorPausesWatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"forbidden", 403, `{"ok":false,"description":"Forbidden: bot was kicked from the supergroup chat"}`},
		{"thread deleted", 400, `{"ok":false,"description":"Bad Request: message thread not found"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ownerNotice string
			githubCalls := 0
			b := testBotAnyChat(t, nil, nil)
			b.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host == "api.github.com" {
					githubCalls++
					if strings.Contains(req.URL.Path, "/compare/") {
						return response(200, `{"status":"ahead","total_commits":1,"commits":[`+item("b")+"]}"), nil
					}
					return response(200, "["+item("b")+"]"), nil
				}
				checkErr(t, req.ParseForm())
				if req.PostForm.Get("chat_id") == "42" {
					ownerNotice = req.PostForm.Get("text")
					return response(200, `{"ok":true,"result":{"message_id":1}}`), nil
				}
				return response(tc.status, tc.body), nil
			})
			_, err := addWatch(b, "-100", 17, "private/repo", "main", strings.Repeat("a", 40), "", false)
			checkErr(t, err)
			checkErr(t, b.poll())
			w := getWatches(t, b)[0]
			if !w.Paused {
				t.Fatal("expected watch to be paused on permanent destination error")
			}
			if !strings.Contains(ownerNotice, "Paused alerts") || !strings.Contains(ownerNotice, "-100") || !strings.Contains(ownerNotice, "17") {
				t.Fatalf("unexpected owner notice: %q", ownerNotice)
			}
			before := githubCalls
			checkErr(t, b.poll())
			if githubCalls != before {
				t.Fatal("paused watch was polled again")
			}
		})
	}
}

func TestSupergroupMigration(t *testing.T) {
	var ownerNotice string
	notices, delivered := 0, 0
	b := testBotAnyChat(t, nil, nil)
	b.config.DefaultChat = telegram.Destination{ChatID: "-555"}
	b.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "api.github.com" {
			if strings.Contains(req.URL.Path, "/compare/") {
				return response(200, `{"status":"ahead","total_commits":1,"commits":[`+item("b")+"]}"), nil
			}
			return response(200, "["+item("b")+"]"), nil
		}
		checkErr(t, req.ParseForm())
		switch req.PostForm.Get("chat_id") {
		case "-555":
			return response(400, `{"ok":false,"description":"Bad Request: group chat was upgraded to a supergroup chat","parameters":{"migrate_to_chat_id":-100999}}`), nil
		case "-100999":
			delivered++
			return response(200, `{"ok":true,"result":{"message_id":2}}`), nil
		case "42":
			notices++
			ownerNotice = req.PostForm.Get("text")
			return response(200, `{"ok":true,"result":{"message_id":1}}`), nil
		}
		t.Fatalf("unexpected chat_id %s", req.PostForm.Get("chat_id"))
		return nil, nil
	})
	_, err := addWatch(b, "-555", 0, "private/repo", "main", strings.Repeat("a", 40), "", false)
	checkErr(t, err)
	_, err = addWatch(b, "-555", 0, "private/dup", "main", strings.Repeat("a", 40), "", false)
	checkErr(t, err)
	_, err = addWatch(b, "-100999", 0, "private/dup", "main", strings.Repeat("a", 40), "", false)
	checkErr(t, err)
	err = b.store.SetGroupMenu("-555", true)
	checkErr(t, err)

	checkErr(t, b.poll())
	// One alert each for private/repo and the new chat's own private/dup.
	if delivered != 2 || notices != 1 {
		t.Fatalf("delivered=%d notices=%d, want 2 alerts and 1 notice", delivered, notices)
	}
	if !strings.Contains(ownerNotice, "-100999") || !strings.Contains(ownerNotice, "TELEGRAM_CHAT_ID") {
		t.Fatalf("unexpected owner notice: %q", ownerNotice)
	}
	oldWatches, err := b.store.Watches(&telegram.Destination{ChatID: "-555"})
	checkErr(t, err)
	if len(oldWatches) != 0 {
		t.Fatalf("old chat still has watches: %v", oldWatches)
	}
	newWatches, err := b.store.Watches(&telegram.Destination{ChatID: "-100999"})
	checkErr(t, err)
	if len(newWatches) != 2 {
		t.Fatalf("unexpected migrated watches: %v", newWatches)
	}
	for _, w := range newWatches {
		if w.Repo == "private/repo" && (w.Paused || w.SHA != strings.Repeat("b", 40)) {
			t.Fatalf("migrated watch not updated: %+v", w)
		}
	}
	group, err := b.store.GroupMenu("-100999")
	checkErr(t, err)
	if !group {
		t.Fatal("menu_settings did not migrate to supergroup")
	}
}

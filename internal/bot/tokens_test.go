package bot

import (
	"net/http"
	"strings"
	"testing"

	"github.com/varyg1001/github_hooker_bot/internal/telegram"
)

func savedTokenName(t *testing.T, b *Bot, repo string) string {
	t.Helper()
	name, err := b.store.SavedToken(repo)
	checkErr(t, err)
	return name
}

func TestPickerRemembersOrganizationToken(t *testing.T) {
	e := newMenuTest(t)
	b := e.b
	b.gh.Tokens = map[string]string{"GITHUB_TOKEN": "personal-value", "GITHUB_TOKEN_MY_ORG": "work-value"}
	tgTransport := b.client.Transport
	changed := false
	comparisons := 0
	b.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "api.github.com" {
			return tgTransport.RoundTrip(req)
		}
		auth := req.Header.Get("Authorization")
		path := req.URL.Path
		if path == "/user/repos" {
			if auth == "Bearer personal-value" {
				return response(200, "[]"), nil
			}
			return response(200, `[{"full_name":"team/project","default_branch":"main"}]`), nil
		}
		if auth != "Bearer work-value" {
			t.Fatalf("wrong credential on %s", path)
		}
		switch path {
		case "/repos/team/project/branches":
			return response(200, `[{"name":"main"}]`), nil
		case "/repos/team/project/commits":
			if changed {
				return response(200, "["+item("b")+"]"), nil
			}
			return response(200, "["+item("a")+"]"), nil
		case "/repos/team/project":
			return response(200, `{"default_branch":"main"}`), nil
		case "/repos/team/project/compare/" + strings.Repeat("a", 40) + "..." + strings.Repeat("b", 40):
			comparisons++
			return response(200, `{"status":"ahead","total_commits":1,"commits":[`+item("b")+"]}"), nil
		}
		t.Fatal(path)
		return nil, nil
	})
	checkErr(t, b.handle(groupCommand("/list", -900, 13)))
	e.click("+ Add repository")
	e.click("team/project")
	e.click("Follow default · main")
	if savedTokenName(t, b, "team/project") != "GITHUB_TOKEN_MY_ORG" {
		t.Fatal("did not save the variable name")
	}
	if watches := getWatches(t, b); len(watches) != 1 || watches[0].Destination != (telegram.Destination{ChatID: "-900", TopicID: 13}) {
		t.Fatal(watches)
	}

	restart(t, b)
	changed = true
	checkErr(t, b.poll())
	if comparisons != 1 || getWatches(t, b)[0].SHA != strings.Repeat("b", 40) {
		t.Fatal("poll skipped after restart")
	}
	for _, p := range e.posts {
		if strings.Contains(p.Encode(), "work-value") || strings.Contains(p.Encode(), "personal-value") {
			t.Fatal("token exposed to Telegram")
		}
	}
}

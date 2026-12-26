package bot

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func savedTokenName(t *testing.T, b *Bot, repo string) string {
	t.Helper()
	var name string
	checkErr(t, b.db.QueryRow("SELECT token_name FROM repository_tokens WHERE repo=?", repo).Scan(&name))
	return name
}

func TestPickerRemembersOrganizationToken(t *testing.T) {
	e := newMenuTest(t)
	b := e.b
	b.config.GithubTokens = map[string]string{"GITHUB_TOKEN": "personal-value", "GITHUB_TOKEN_MY_ORG": "work-value"}
	telegram := b.client.Transport
	changed := false
	comparisons := 0
	b.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "api.github.com" {
			return telegram.RoundTrip(req)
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
	if watches := getWatches(t, b); len(watches) != 1 || watches[0].Destination != (Destination{ChatID: "-900", TopicID: 13}) {
		t.Fatal(watches)
	}

	checkErr(t, b.db.Close())
	db, err := openDatabase(b.config.DatabasePath, b.config.OwnerID)
	checkErr(t, err)
	b.db = db
	b.discovered = nil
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

func TestAutomaticSelectionPerRepository(t *testing.T) {
	var attempts []string
	b := testBot(t, func(r *http.Request) *http.Response {
		auth := r.Header.Get("Authorization")
		attempts = append(attempts, auth)
		if r.URL.Path == "/user/repos" {
			return response(200, `[{"full_name":"org/one"},{"full_name":"org/two"}]`)
		}
		switch r.URL.Path {
		case "/repos/org/one/commits":
			if auth != "Bearer first" {
				return response(404, "")
			}
		case "/repos/org/two/commits":
			if auth != "Bearer second" {
				return response(403, "")
			}
		default:
			t.Fatal(r.URL)
		}
		return response(200, "["+item("a")+"]")
	}, nil)
	cfg, err := parseConfig(map[string]string{"TELEGRAM_BOT_TOKEN": "123:dummy", "GITHUB_TOKEN_1": "first", "GITHUB_TOKEN_2": "second", "GITHUB_TOKEN_BACKUP": "second"}, nil)
	checkErr(t, err)
	b.config.GithubTokens = cfg.GithubTokens
	repos, warning := b.repositories("")
	if len(attempts) != 2 || len(repos) != 2 || warning != "" {
		t.Fatal("discovery did not merge duplicates")
	}
	attempts = nil
	for _, repo := range []string{"org/one", "org/two", "org/two", "org/one"} {
		_, _, err := b.latest(Watch{Repo: repo})
		checkErr(t, err)
	}
	if !slices.Equal(attempts, []string{"Bearer first", "Bearer first", "Bearer second", "Bearer second", "Bearer first"}) {
		t.Fatal("token preferences were not independent")
	}
	if savedTokenName(t, b, "org/one") != "GITHUB_TOKEN_1" || savedTokenName(t, b, "org/two") != "GITHUB_TOKEN_2" {
		t.Fatal("unexpected saved names")
	}
}

func TestManualWatchTokenRecovery(t *testing.T) {
	expected := "Bearer works"
	calls := 0
	b := testBot(t, func(req *http.Request) *http.Response {
		calls++
		if req.Header.Get("Authorization") != expected {
			return response(404, "")
		}
		if req.Header.Get("If-None-Match") != "" {
			t.Fatal("retried with stale validator")
		}
		return response(200, "["+item("a")+"]")
	}, nil)
	b.config.GithubTokens = map[string]string{"GITHUB_TOKEN": "old", "GITHUB_TOKEN_CUSTOM": "works"}
	w := Watch{Repo: "team/project", ETag: "old-validator"}
	_, _, err := b.latest(w)
	checkErr(t, err)
	if calls != 2 || savedTokenName(t, b, w.Repo) != "GITHUB_TOKEN_CUSTOM" {
		t.Fatal("manual fallback failed")
	}
	expected = "Bearer replacement"
	b.config.GithubTokens["GITHUB_TOKEN"] = "replacement"
	_, _, err = b.latest(w)
	checkErr(t, err)
	if calls != 4 || savedTokenName(t, b, w.Repo) != "GITHUB_TOKEN" {
		t.Fatal("revoked credential was not replaced")
	}
	delete(b.config.GithubTokens, "GITHUB_TOKEN")
	b.config.GithubTokens["GITHUB_TOKEN_TEAM"] = "replacement"
	w.ETag = ""
	_, _, err = b.latest(w)
	checkErr(t, err)
	if calls != 5 || savedTokenName(t, b, w.Repo) != "GITHUB_TOKEN_TEAM" {
		t.Fatal("renamed variable not picked up")
	}
}

func TestTokenRetryBoundaries(t *testing.T) {
	for _, status := range []int{401, 403, 404, 409, 422, 429, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			b := testBot(t, func(req *http.Request) *http.Response { calls++; return response(status, "") }, nil)
			b.config.GithubTokens = map[string]string{"GITHUB_TOKEN": "personal", "GITHUB_TOKEN_WORK": "work", "GITHUB_TOKEN_WORK_COPY": "work"}
			_, _, err := b.latest(Watch{Repo: "sample/repo"})
			want := 1
			if status == 401 || status == 403 || status == 404 {
				want = 2
			}
			if err == nil || calls != want {
				t.Fatalf("calls=%d, error=%v", calls, err)
			}
		})
	}
}

func TestAnonymousRateLimitFallback(t *testing.T) {
	var attempts []string
	b := testBot(t, func(r *http.Request) *http.Response {
		auth := r.Header.Get("Authorization")
		attempts = append(attempts, auth)
		if auth == "" {
			resp := response(403, "")
			resp.Header.Set("X-RateLimit-Remaining", "0")
			return resp
		}
		return response(200, "["+item("a")+"]")
	}, nil)
	b.config.GithubTokens = map[string]string{"GITHUB_TOKEN_1": "token1"}

	_, _, err := b.latest(Watch{Repo: "third/repo"})
	checkErr(t, err)
	if !slices.Equal(attempts, []string{"", "Bearer token1"}) {
		t.Fatalf("unexpected attempts: %v", attempts)
	}
	if savedTokenName(t, b, "third/repo") != "GITHUB_TOKEN_1" {
		t.Fatal("did not save fallback token")
	}

	// While anonymous is cached as rate-limited, an unsaved repo should skip it and use the token.
	attempts = nil
	_, _, err = b.latest(Watch{Repo: "fourth/repo"})
	checkErr(t, err)
	if !slices.Equal(attempts, []string{"Bearer token1"}) {
		t.Fatalf("expected anonymous rate limit to be skipped, got %v", attempts)
	}
}

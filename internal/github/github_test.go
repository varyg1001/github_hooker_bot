package github

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func item(char string) string {
	return fmt.Sprintf(`{"sha":"%s","commit":{"message":"Fix","author":{"name":"A"}}}`, strings.Repeat(char, 40))
}

func checkErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// memStore is an in-memory TokenStore.
type memStore map[string]string

func (m memStore) SavedToken(repo string) (string, error) { return m[repo], nil }
func (m memStore) SaveToken(repo, name string) error      { m[repo] = name; return nil }

func savedToken(c *Client, repo string) string { return c.Store.(memStore)[repo] }

func testClient(t *testing.T, handler func(*http.Request) *http.Response) *Client {
	t.Helper()
	return &Client{
		HTTP: &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host != "api.github.com" || req.Method != "GET" {
				t.Fatalf("unexpected request %s %s", req.Method, req.URL)
			}
			return handler(req), nil
		})},
		Tokens:  map[string]string{"GITHUB_TOKEN_PRIVATE": "keyA", "GITHUB_TOKEN_OTHER": "keyB"},
		Store:   memStore{},
		RetryAt: make(map[string]time.Time),
	}
}

func TestSharedLatestWithinPoll(t *testing.T) {
	calls := 0
	c := testClient(t, func(*http.Request) *http.Response { calls++; return response(200, "["+item("a")+"]") })
	done := c.ShareLatest()
	for range 3 {
		_, _, err := c.Latest("x/y", "main", "")
		checkErr(t, err)
	}
	done()
	_, _, err := c.Latest("x/y", "main", "")
	checkErr(t, err)
	if calls != 2 {
		t.Fatalf("calls=%d, want 2", calls)
	}
}

func TestTokenSelection(t *testing.T) {
	c := testClient(t, func(req *http.Request) *http.Response {
		expected := "Bearer fallback"
		if req.URL.Path == "/repos/private/test/commits" {
			expected = "Bearer keyA"
		}
		if req.Header.Get("Authorization") != expected {
			t.Fatal("token selection incorrect")
		}
		return response(200, "["+item("a")+"]")
	})
	c.Tokens["GITHUB_TOKEN"] = "fallback"
	for _, repo := range []string{"third/test", "private/test"} {
		_, _, err := c.Latest(repo, "", "")
		checkErr(t, err)
	}
}

func TestDiscoveryAcrossPages(t *testing.T) {
	calls := 0
	c := testClient(t, func(r *http.Request) *http.Response {
		calls++
		if r.URL.Path != "/user/repos" || r.URL.Query().Get("per_page") != "100" {
			t.Fatal(r.URL)
		}
		if r.Header.Get("Authorization") == "Bearer broken" {
			return response(401, "")
		}
		switch r.URL.Query().Get("page") {
		case "1":
			return response(200, "["+strings.Repeat(`{"full_name":"a/b"},`, 99)+`{"full_name":"other/example"}]`)
		case "2":
			return response(200, `[{"full_name":"A/B"},{"full_name":"z/Last"}]`)
		}
		t.Fatal("unexpected page")
		return nil
	})
	c.Tokens = map[string]string{"GITHUB_TOKEN": "working", "GITHUB_TOKEN_A": "working", "GITHUB_TOKEN_BROKEN": "broken"}
	repos, warning := c.Repositories("")
	if calls != 3 || len(repos) != 3 || repos[2].FullName != "z/last" || warning == "" {
		t.Fatal(calls, repos, warning)
	}
}

func TestDiscoveryPartialFailureAndPageCap(t *testing.T) {
	failA := false
	c := testClient(t, func(r *http.Request) *http.Response {
		switch r.Header.Get("Authorization") {
		case "Bearer keyA":
			if failA {
				return response(401, "")
			}
			return response(200, `[{"full_name":"a/one"}]`)
		case "Bearer keyB":
			if failA {
				return response(200, `[{"full_name":"b/three"}]`)
			}
			return response(200, `[{"full_name":"b/two"}]`)
		}
		t.Fatal(r.URL)
		return nil
	})
	c.Tokens = map[string]string{"GITHUB_TOKEN_A": "keyA", "GITHUB_TOKEN_B": "keyB"}
	_, warning := c.Repositories("")
	if warning != "" {
		t.Fatal(warning)
	}
	failA = true
	_, warning = c.Repositories("")
	if warning == "" {
		t.Fatal("expected warning on partial discovery failure")
	}
	if len(c.discovered["a/one"]) != 1 || c.discovered["a/one"][0] != "GITHUB_TOKEN_A" {
		t.Fatalf("lost prior mapping for failing token: %v", c.discovered)
	}
	if len(c.discovered["b/two"]) != 0 {
		t.Fatalf("stale mapping not cleared for succeeding token: %v", c.discovered)
	}
	if len(c.discovered["b/three"]) != 1 || c.discovered["b/three"][0] != "GITHUB_TOKEN_B" {
		t.Fatalf("missing new mapping: %v", c.discovered)
	}

	pages := 0
	items, truncated, err := collectPages[Repository](func(query string, result any) (string, error) {
		pages++
		slice := result.(*[]Repository)
		for i := range 100 {
			*slice = append(*slice, Repository{FullName: fmt.Sprintf("a/r%d-%d", pages, i)})
		}
		return "", nil
	})
	checkErr(t, err)
	if !truncated || pages != maxDiscoveryPages || len(items) != maxDiscoveryPages*100 {
		t.Fatalf("pages=%d truncated=%v len=%d", pages, truncated, len(items))
	}
}

func TestAutomaticSelectionPerRepository(t *testing.T) {
	var attempts []string
	c := testClient(t, func(r *http.Request) *http.Response {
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
	})
	c.Tokens = map[string]string{"GITHUB_TOKEN_1": "first", "GITHUB_TOKEN_2": "second", "GITHUB_TOKEN_BACKUP": "second"}
	repos, warning := c.Repositories("")
	if len(attempts) != 2 || len(repos) != 2 || warning != "" {
		t.Fatal("discovery did not merge duplicates")
	}
	attempts = nil
	for _, repo := range []string{"org/one", "org/two", "org/two", "org/one"} {
		_, _, err := c.Latest(repo, "", "")
		checkErr(t, err)
	}
	if !slices.Equal(attempts, []string{"Bearer first", "Bearer first", "Bearer second", "Bearer second", "Bearer first"}) {
		t.Fatal("token preferences were not independent")
	}
	if savedToken(c, "org/one") != "GITHUB_TOKEN_1" || savedToken(c, "org/two") != "GITHUB_TOKEN_2" {
		t.Fatal("unexpected saved names")
	}
}

func TestManualTokenRecovery(t *testing.T) {
	expected := "Bearer works"
	calls := 0
	c := testClient(t, func(req *http.Request) *http.Response {
		calls++
		if req.Header.Get("Authorization") != expected {
			return response(404, "")
		}
		if req.Header.Get("If-None-Match") != "" {
			t.Fatal("retried with stale validator")
		}
		return response(200, "["+item("a")+"]")
	})
	c.Tokens = map[string]string{"GITHUB_TOKEN": "old", "GITHUB_TOKEN_CUSTOM": "works"}
	repo, etag := "team/project", "old-validator"
	_, _, err := c.Latest(repo, "", etag)
	checkErr(t, err)
	if calls != 2 || savedToken(c, repo) != "GITHUB_TOKEN_CUSTOM" {
		t.Fatal("manual fallback failed")
	}
	expected = "Bearer replacement"
	c.Tokens["GITHUB_TOKEN"] = "replacement"
	_, _, err = c.Latest(repo, "", etag)
	checkErr(t, err)
	if calls != 4 || savedToken(c, repo) != "GITHUB_TOKEN" {
		t.Fatal("revoked credential was not replaced")
	}
	delete(c.Tokens, "GITHUB_TOKEN")
	c.Tokens["GITHUB_TOKEN_TEAM"] = "replacement"
	etag = ""
	_, _, err = c.Latest(repo, "", etag)
	checkErr(t, err)
	if calls != 5 || savedToken(c, repo) != "GITHUB_TOKEN_TEAM" {
		t.Fatal("renamed variable not picked up")
	}
}

func TestTokenRetryBoundaries(t *testing.T) {
	for _, status := range []int{401, 403, 404, 409, 422, 429, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			c := testClient(t, func(req *http.Request) *http.Response { calls++; return response(status, "") })
			c.Tokens = map[string]string{"GITHUB_TOKEN": "personal", "GITHUB_TOKEN_WORK": "work", "GITHUB_TOKEN_WORK_COPY": "work"}
			_, _, err := c.Latest("sample/repo", "", "")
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
	c := testClient(t, func(r *http.Request) *http.Response {
		auth := r.Header.Get("Authorization")
		attempts = append(attempts, auth)
		if auth == "" {
			resp := response(403, "")
			resp.Header.Set("X-RateLimit-Remaining", "0")
			return resp
		}
		return response(200, "["+item("a")+"]")
	})
	c.Tokens = map[string]string{"GITHUB_TOKEN_1": "token1"}

	_, _, err := c.Latest("third/repo", "", "")
	checkErr(t, err)
	if !slices.Equal(attempts, []string{"", "Bearer token1"}) {
		t.Fatalf("unexpected attempts: %v", attempts)
	}
	if savedToken(c, "third/repo") != "GITHUB_TOKEN_1" {
		t.Fatal("did not save fallback token")
	}

	// While anonymous is cached as rate-limited, an unsaved repo should skip it and use the token.
	attempts = nil
	_, _, err = c.Latest("fourth/repo", "", "")
	checkErr(t, err)
	if !slices.Equal(attempts, []string{"Bearer token1"}) {
		t.Fatalf("expected anonymous rate limit to be skipped, got %v", attempts)
	}
}
func TestValidation(t *testing.T) {
	if !ValidRepo("emu_user/repo.name") {
		t.Fatal("rejected EMU owner with underscore")
	}
	for _, bad := range []string{"main\x00bad", "main\x1fbad", "main\x7fbad", "bad branch"} {
		if ValidBranch(bad) {
			t.Fatalf("accepted invalid branch %q", bad)
		}
	}
	for raw, want := range map[string]string{
		"https://www.github.com/Owner/Repo.git/": "owner/repo",
		"http://github.com/Owner/Repo.git":       "owner/repo",
		"https://github.com/Owner/Repo/":         "owner/repo",
		"Owner/Repo.GIT":                         "owner/repo",
	} {
		if got := NormalizeRepo(raw); got != want {
			t.Fatalf("NormalizeRepo(%q) = %q, want %q", raw, got, want)
		}
	}

}

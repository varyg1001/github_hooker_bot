package main

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestDeviceLogin(t *testing.T) {
	var messages []string
	var calls int
	b := testBot(t, func(r *http.Request) *http.Response {
		expected := "Bearer renewed-token"
		if r.URL.Path == "/repos/private/test/commits" {
			expected = "Bearer keyA"
		}
		if r.Header.Get("Authorization") != expected {
			t.Fatal("wrong account for repository")
		}
		return response(200, "["+item("a")+"]")
	}, func(v url.Values) int {
		messages = append(messages, v.Get("text"))
		if len(messages) == 1 && (!strings.Contains(v.Get("reply_markup"), "https://github.com/login/device") || !strings.Contains(v.Get("text"), "ABCD-EFGH")) {
			t.Fatal("missing verification details")
		}
		if strings.Contains(v.Encode(), "secret") || strings.Contains(v.Encode(), "-token") {
			t.Fatal("credential sent to Telegram")
		}
		return 200
	})
	b.config.GithubClientID = "client"
	b.config.GithubToken = "manual"
	transport := b.client.Transport
	b.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "github.com" {
			return transport.RoundTrip(req)
		}
		calls++
		if req.Method != "POST" || req.URL.RawQuery != "" || req.FormValue("client_id") != "client" || req.Header.Get("Accept") != "application/json" || req.FormValue("client_secret") != "" || req.FormValue("scope") != "" {
			t.Fatal("unexpected auth request")
		}
		if calls == 1 {
			if req.URL.Path != "/login/device/code" {
				t.Fatal(req.URL.Path)
			}
			return response(200, `{"device_code":"secret","user_code":"ABCD-EFGH","expires_in":900,"interval":5}`), nil
		}
		if req.URL.Path != "/login/oauth/access_token" {
			t.Fatal(req.URL.Path)
		}
		if calls == 5 {
			if req.FormValue("grant_type") != "refresh_token" || req.FormValue("refresh_token") != "refresh-secret" {
				t.Fatal("invalid refresh")
			}
			return response(200, `{"access_token":"renewed-token","refresh_token":"renewed-secret","expires_in":28800}`), nil
		}
		if req.FormValue("device_code") != "secret" || req.FormValue("grant_type") != "urn:ietf:params:oauth:grant-type:device_code" {
			t.Fatal("invalid exchange")
		}
		switch calls {
		case 2:
			return response(200, `{"error":"authorization_pending"}`), nil
		case 3:
			return response(200, `{"error":"slow_down"}`), nil
		case 4:
			return response(200, `{"access_token":"access-token","refresh_token":"refresh-secret","expires_in":28800}`), nil
		}
		t.Fatal("too many attempts")
		return nil, nil
	})
	other := command("/connect")
	other.Chat.ID = 8
	other.From.ID = 8
	checkErr(t, b.handle(other))
	if calls != 0 {
		t.Fatal("allowed another user to start login")
	}
	checkErr(t, b.handle(command("/connect")))
	checkErr(t, b.pollLogin())
	if calls != 1 || b.pending == nil {
		t.Fatal("polled before interval")
	}
	for i := 0; i < 3; i++ {
		b.pending.Next = time.Now().Add(-time.Second)
		checkErr(t, b.pollLogin())
		if i == 1 && b.pending.Interval != 10*time.Second {
			t.Fatal("ignored slow_down")
		}
	}
	if b.pending != nil || b.login == nil || b.login.AccessToken != "access-token" || len(messages) != 2 {
		t.Fatal("login failed")
	}
	var sealed string
	checkErr(t, b.db.QueryRow("SELECT session FROM github_login").Scan(&sealed))
	if strings.Contains(sealed, "access-token") || strings.Contains(sealed, "refresh-secret") {
		t.Fatal("stored raw session")
	}
	checkErr(t, b.db.Close())
	var err error
	b.db, err = openDatabase(b.config.DatabasePath, b.config.ChatId)
	checkErr(t, err)
	b.login = nil
	checkErr(t, b.loadSession())
	if b.login == nil || b.login.AccessToken != "access-token" {
		t.Fatal("session did not survive restart")
	}
	b.login.Expires = time.Now()
	_, _, err = b.latest(Watch{Repo: "test/repo"})
	checkErr(t, err)
	_, _, err = b.latest(Watch{Repo: "private/test"})
	checkErr(t, err)
	b.login = nil
	checkErr(t, b.loadSession())
	if b.login == nil || b.login.RefreshToken != "renewed-secret" {
		t.Fatal("replacement session not persisted")
	}
	checkErr(t, b.handle(command("/disconnect")))
	checkErr(t, b.loadSession())
	token, err := b.defaultToken()
	checkErr(t, err)
	if token != "manual" || b.login != nil {
		t.Fatal("did not disconnect")
	}
}

func TestLoginCancellation(t *testing.T) {
	var last string
	b := testBot(t, nil, func(v url.Values) int { last = v.Get("text"); return 200 })
	checkErr(t, b.handle(command("/connect")))
	if !strings.Contains(last, "GITHUB_CLIENT_ID") {
		t.Fatal(last)
	}
	b.config.GithubClientID = "client"
	checkErr(t, b.saveSession(authResponse{AccessToken: "old"}))
	b.pending = &deviceLogin{Code: "secret"}
	checkErr(t, b.handle(command("/cancel")))
	if b.pending != nil {
		t.Fatal("did not cancel")
	}
	b.pending = &deviceLogin{Deadline: time.Now().Add(-time.Second)}
	checkErr(t, b.pollLogin())
	if !strings.Contains(last, "expired") {
		t.Fatal(last)
	}
	transport := b.client.Transport
	b.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "github.com" {
			return response(200, `{"error":"access_denied"}`), nil
		}
		return transport.RoundTrip(req)
	})
	b.pending = &deviceLogin{Deadline: time.Now().Add(time.Minute)}
	checkErr(t, b.pollLogin())
	if b.pending != nil || b.login.AccessToken != "old" || !strings.Contains(last, "declined") {
		t.Fatal("denial changed existing login")
	}
	b.config.GithubClientID = "different-client"
	b.login = nil
	checkErr(t, b.loadSession())
	if b.login != nil || !strings.Contains(last, "/connect") {
		t.Fatal("wrong app loaded session")
	}
}

func TestRevokedLogin(t *testing.T) {
	b := testBot(t, func(*http.Request) *http.Response { return response(401, "") }, func(url.Values) int { return 200 })
	b.config.GithubClientID = "client"
	checkErr(t, b.saveSession(authResponse{AccessToken: "revoked"}))
	_, _, err := b.latest(Watch{Repo: "test/repo"})
	if !errors.Is(err, errReconnect) {
		t.Fatal(err)
	}
	checkErr(t, b.loadSession())
	if b.login != nil {
		t.Fatal("revoked session still active")
	}
}

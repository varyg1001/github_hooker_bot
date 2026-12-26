package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const registrationURL = "https://github.com/settings/apps/new?contents=read&webhook_active=false&public=false"

var errReconnect = errors.New("GitHub sign-in expired, use /connect")

type deviceLogin struct {
	Code           string
	Next, Deadline time.Time
	Interval       time.Duration
}

type githubSession struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	Expires      time.Time `json:"expires"`
}

type authResponse struct {
	DeviceCode   string `json:"device_code"`
	UserCode     string `json:"user_code"`
	ExpiresIn    int    `json:"expires_in"`
	Interval     int    `json:"interval"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	Error        string `json:"error"`
}

// The server already has a high-entropy secret outside SQLite. Rotating it
// requires signing in again. Bind each session to its Telegram owner and app.
func (b *Bot) sessionCipher() (cipher.AEAD, []byte, error) {
	key := sha256.Sum256([]byte("github_hooker_bot/session/v1:" + b.config.BotToken))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	return aead, []byte(b.config.ChatId + ":" + b.config.GithubClientID), err
}

func (b *Bot) saveSession(reply authResponse) error {
	if reply.AccessToken == "" {
		return errors.New("missing GitHub access token")
	}
	session := githubSession{AccessToken: reply.AccessToken, RefreshToken: reply.RefreshToken}
	if reply.ExpiresIn > 0 {
		session.Expires = time.Now().Add(time.Duration(reply.ExpiresIn) * time.Second)
	}
	raw, err := json.Marshal(session)
	if err != nil {
		return err
	}
	aead, aad, err := b.sessionCipher()
	if err != nil {
		return err
	}
	sealed := base64.StdEncoding.EncodeToString(aead.Seal(nil, nil, raw, aad))
	if _, err := b.db.Exec("INSERT OR REPLACE INTO github_login(id,session) VALUES(1,?)", sealed); err != nil {
		return err
	}
	b.login = &session
	return nil
}

func (b *Bot) loadSession() error {
	if b.config.GithubClientID == "" {
		return nil
	}
	var encoded string
	err := b.db.QueryRow("SELECT session FROM github_login WHERE id=1").Scan(&encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	aead, aad, err := b.sessionCipher()
	if err != nil {
		return err
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err == nil {
		data, err = aead.Open(nil, nil, data, aad)
	}
	var saved githubSession
	if err != nil || json.Unmarshal(data, &saved) != nil || saved.AccessToken == "" {
		return b.post("Could not open the saved GitHub session. Use /connect to sign in again.", nil)
	}
	b.login = &saved
	return nil
}

func (b *Bot) forgetSession() error {
	if _, err := b.db.Exec("DELETE FROM github_login WHERE id=1"); err != nil {
		return err
	}
	if b.login != nil {
		delete(b.githubRetry, b.login.AccessToken)
	}
	b.login = nil
	return nil
}

func (b *Bot) expireLogin() error {
	if err := b.forgetSession(); err != nil {
		return err
	}
	return b.post("GitHub sign-in expired or was revoked. Use /connect to restore access.", nil)
}

func (b *Bot) authRequest(path string, params url.Values) (authResponse, error) {
	var result authResponse
	params.Set("client_id", b.config.GithubClientID)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", "https://github.com/login/"+path, strings.NewReader(params.Encode()))
	if err != nil {
		return result, errors.New("invalid GitHub login request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := b.client.Do(req)
	if err != nil {
		return result, errors.New("GitHub login request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 || json.NewDecoder(resp.Body).Decode(&result) != nil || (resp.StatusCode != 200 && result.Error == "") {
		return result, fmt.Errorf("GitHub login unavailable (HTTP %d)", resp.StatusCode)
	}
	return result, nil
}

func (b *Bot) connect() error {
	if b.config.GithubClientID == "" {
		return b.post("Register a GitHub App with Device Flow enabled and read-only Contents access. Install it on the repositories you want to follow. Set GITHUB_CLIENT_ID in .env and restart.", [][]InlineKeyboardButton{{{Text: "Register GitHub App", URL: registrationURL}}})
	}
	reply, err := b.authRequest("device/code", url.Values{})
	if err != nil || reply.DeviceCode == "" || reply.UserCode == "" || reply.ExpiresIn <= 0 {
		return b.post("Could not start sign-in. Check the GitHub App client ID and Enable Device Flow setting, then try /connect again.", nil)
	}
	interval := time.Duration(reply.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	now := time.Now()
	msg := fmt.Sprintf("Open GitHub and enter <code>%s</code> within %d minutes. Only approve the app you configured. Use /cancel to stop.", html.EscapeString(reply.UserCode), (reply.ExpiresIn+59)/60)
	if err := b.post(msg, [][]InlineKeyboardButton{{{Text: "Sign in on GitHub", URL: "https://github.com/login/device"}}}); err != nil {
		return err
	}
	b.pending = &deviceLogin{Code: reply.DeviceCode, Deadline: now.Add(time.Duration(reply.ExpiresIn) * time.Second), Next: now.Add(interval), Interval: interval}
	return nil
}

func (b *Bot) pollLogin() error {
	p := b.pending
	if p == nil || time.Now().Before(p.Next) {
		return nil
	}
	if !time.Now().Before(p.Deadline) {
		b.pending = nil
		return b.post("Sign-in code expired. Use /connect to get another.", nil)
	}
	reply, err := b.authRequest("oauth/access_token", url.Values{
		"device_code": {p.Code}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"},
	})
	if err != nil || reply.Error == "authorization_pending" || reply.Error == "slow_down" {
		if reply.Error == "slow_down" {
			p.Interval += 5 * time.Second
		}
		p.Next = time.Now().Add(p.Interval)
		return err
	}
	b.pending = nil
	switch reply.Error {
	case "access_denied":
		return b.post("GitHub sign-in declined. No changes made.", nil)
	case "expired_token":
		return b.post("Sign-in code expired. Use /connect to get another.", nil)
	case "":
		if reply.AccessToken != "" {
			if err := b.saveSession(reply); err != nil {
				return b.post("Could not save your login. Check database access and retry /connect.", nil)
			}
			return b.post("GitHub connected. Try <code>/latest owner/repo</code> or <code>/watch owner/repo</code>. Private repositories must be included in the app installation.", nil)
		}
	}
	return b.post("GitHub sign-in failed. Try /connect again.", nil)
}

// Per-owner tokens still override a connected GitHub account.
func (b *Bot) defaultToken() (string, error) {
	session := b.login
	if session == nil {
		return b.config.GithubToken, nil
	}
	if session.Expires.IsZero() || time.Now().Add(time.Minute).Before(session.Expires) {
		return session.AccessToken, nil
	}
	if session.RefreshToken != "" {
		reply, err := b.authRequest("oauth/access_token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {session.RefreshToken}})
		if err != nil {
			return "", err
		}
		if reply.Error == "" && reply.AccessToken != "" {
			if err := b.saveSession(reply); err != nil {
				return "", errors.New("could not save renewed login")
			}
			return b.login.AccessToken, nil
		}
		if reply.Error != "bad_refresh_token" && reply.Error != "invalid_grant" && reply.Error != "expired_token" {
			return "", errors.New("GitHub refresh failed, try /connect")
		}
	}
	if err := b.expireLogin(); err != nil {
		return "", err
	}
	return "", errReconnect
}

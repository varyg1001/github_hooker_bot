package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const telegramAPI = "https://api.telegram.org/bot%s/%s"

type InlineKeyboardButton struct {
	Text string `json:"text"`
	URL  string `json:"url"`
}

type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

type Update struct {
	ID      int64   `json:"update_id"`
	Message Message `json:"message"`
}

type Message struct {
	Text string `json:"text"`
	Chat struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
	From struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Forward json.RawMessage `json:"forward_origin"`
}

func (b *Bot) telegram(method string, params url.Values) (json.RawMessage, error) {
	if time.Now().Before(b.telegramRetry) {
		return nil, errors.New("Telegram rate limited")
	}
	resp, err := b.client.PostForm(fmt.Sprintf(telegramAPI, b.config.BotToken, method), params)
	// The URL in an HTTP client error includes the bot token.
	if err != nil {
		return nil, fmt.Errorf("Telegram %s failed, check network", method)
	}
	defer resp.Body.Close()
	var reply struct {
		OK         bool            `json:"ok"`
		Result     json.RawMessage `json:"result"`
		Parameters struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil {
		return nil, fmt.Errorf("invalid Telegram response (HTTP %d)", resp.StatusCode)
	}
	if !reply.OK || resp.StatusCode != 200 {
		if resp.StatusCode == 429 {
			b.telegramRetry = time.Now().Add(time.Duration(max(1, reply.Parameters.RetryAfter)) * time.Second)
		}
		return nil, fmt.Errorf("Telegram %s failed (HTTP %d)", method, resp.StatusCode)
	}
	return reply.Result, nil
}

func (b *Bot) getUpdates(offset int64, timeout int) ([]Update, error) {
	data, err := b.telegram("getUpdates", url.Values{
		"offset": {strconv.FormatInt(offset, 10)}, "timeout": {strconv.Itoa(timeout)}, "allowed_updates": {`["message"]`},
	})
	if err != nil {
		return nil, err
	}
	var updates []Update
	if err := json.Unmarshal(data, &updates); err != nil {
		return nil, errors.New("invalid Telegram updates")
	}
	return updates, nil
}

func (b *Bot) post(message string, buttons [][]InlineKeyboardButton) error {
	if b.config.ChatId == "" {
		return errors.New("owner is not configured")
	}
	params := url.Values{
		"chat_id": {b.config.ChatId}, "text": {message}, "parse_mode": {"HTML"},
		"link_preview_options": {`{"is_disabled":true}`},
	}
	if len(buttons) > 0 {
		markup, err := json.Marshal(InlineKeyboardMarkup{InlineKeyboard: buttons})
		if err != nil {
			return err
		}
		params.Set("reply_markup", string(markup))
	}
	_, err := b.telegram("sendMessage", params)
	return err
}

const helpText = `<b>GitHub commit alerts</b>

/connect — sign in on GitHub
/disconnect — forget GitHub login
/cancel — stop a pending sign-in
/watch owner/repo [branch] — start at the current commit
/latest owner/repo [branch] — preview a commit
/list — list watches
/unwatch owner/repo [branch] — stop alerts
/settings — show polling settings

Omit the branch to follow the default branch.
<code>/watch varyg1001/nyaa-rss-to-tg</code>`

func (b *Bot) handle(msg Message) error {
	if msg.Chat.Type != "private" || msg.From.ID != msg.Chat.ID || msg.From.ID <= 0 || msg.Forward != nil {
		return nil
	}
	args := strings.Fields(msg.Text)
	if len(args) == 0 {
		return nil
	}
	cmd, mention, tagged := strings.Cut(strings.ToLower(args[0]), "@")
	if tagged && mention != b.username {
		return nil
	}
	sender := strconv.FormatInt(msg.From.ID, 10)
	if b.config.ChatId == "" {
		if cmd == "/start" || cmd == "/id" {
			_, err := b.telegram("sendMessage", url.Values{"chat_id": {sender}, "text": {"Your Telegram user ID is " + sender + ". Setup is pending."}})
			return err
		}
		return nil
	}
	if sender != b.config.ChatId {
		return nil
	}
	switch cmd {
	case "/connect":
		return b.connect()
	case "/cancel":
		b.pending = nil
		return b.post("Stopped waiting for GitHub sign-in.", nil)
	case "/disconnect":
		b.pending = nil
		if err := b.forgetSession(); err != nil {
			return err
		}
		return b.post("Forgot the GitHub login on this server. Watches and any tokens in .env are unchanged. To revoke access, open GitHub settings.", [][]InlineKeyboardButton{{{Text: "GitHub settings", URL: "https://github.com/settings/apps/authorizations"}}})
	case "/start", "/help":
		return b.post(helpText, nil)
	case "/settings":
		watches, err := b.watches()
		if err != nil {
			return err
		}
		return b.post(fmt.Sprintf("Checking %d watches every %d seconds. Edit .env and restart to change the interval.", len(watches), b.config.Sleep), nil)
	case "/list", "/listintegrations":
		watches, err := b.watches()
		if err != nil {
			return err
		}
		if len(watches) == 0 {
			return b.post("No watches. Try <code>/watch owner/repo</code>.", nil)
		}
		text := ""
		for _, w := range watches {
			if len(text) > 2400 {
				if err := b.post(text, nil); err != nil {
					return err
				}
				text = ""
			}
			text += w.label()
			if w.AccessError {
				text += " ⚠️ Check access"
			}
			text += "\n"
		}
		return b.post(text, nil)
	case "/newintegration":
		cmd = "/watch"
	case "/delintegration":
		cmd = "/unwatch"
	case "/watch", "/latest", "/unwatch":
	default:
		return nil
	}
	usage := "Usage: <code>" + cmd + " owner/repo [branch]</code>"
	if len(args) < 2 || len(args) > 3 {
		return b.post(usage, nil)
	}
	w := Watch{Repo: strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(args[1]), "https://github.com/"), "/")}
	if len(args) == 3 {
		w.Branch = args[2]
	}
	if !validRepo(w.Repo) || !validBranch(w.Branch) {
		return b.post(usage, nil)
	}

	if cmd == "/unwatch" {
		result, err := b.db.Exec("DELETE FROM watches WHERE repo=? AND branch=?", w.Repo, w.Branch)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return b.post("No watch for "+w.label(), nil)
		}
		return b.post("Stopped watching "+w.label(), nil)
	}
	if cmd == "/watch" {
		var exists bool
		if err := b.db.QueryRow("SELECT EXISTS(SELECT 1 FROM watches WHERE repo=? AND branch=?)", w.Repo, w.Branch).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return b.post("Already watching "+w.label(), nil)
		}
	}
	head, etag, err := b.latest(w)
	if err != nil {
		return b.post("Could not read "+w.label()+" ("+err.Error()+").", nil)
	}
	if cmd == "/latest" {
		return b.post(w.label()+"\n"+head.line(w.Repo), nil)
	}
	w.SHA, w.ETag = head.SHA, etag
	if _, err := b.db.Exec(insertWatch, w.Repo, w.Branch, w.SHA, w.ETag, false); err != nil {
		return err
	}
	return b.post("Watching "+w.label()+" from\n"+head.line(w.Repo), nil)
}

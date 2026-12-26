package bot

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	telegramAPI              = "https://api.telegram.org/bot%s/%s"
	maxTelegramResponseBytes = 2 << 20
)

type telegramError struct {
	method    string
	status    int
	desc      string
	migrateTo int64
}

func (e *telegramError) Error() string {
	if e.desc == "" {
		return fmt.Sprintf("Telegram %s failed (HTTP %d)", e.method, e.status)
	}
	return fmt.Sprintf("Telegram %s failed (HTTP %d: %s)", e.method, e.status, e.desc)
}

func isPermanentDestinationError(err error) bool {
	var te *telegramError
	if !errors.As(err, &te) {
		return false
	}
	if te.migrateTo < 0 {
		return false
	}
	if te.status == http.StatusForbidden {
		return true
	}
	if te.status != http.StatusBadRequest {
		return false
	}
	desc := strings.ToLower(te.desc)
	for _, needle := range []string{
		"chat not found",
		"message thread not found",
		"group chat was upgraded",
		"bot is not a member",
		"not enough rights",
		"have no rights",
	} {
		if strings.Contains(desc, needle) {
			return true
		}
	}
	return false
}

type InlineKeyboardButton struct {
	Text         string `json:"text"`
	URL          string `json:"url,omitempty"`
	CallbackData string `json:"callback_data,omitempty"`
}

type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

type Update struct {
	ID       int64          `json:"update_id"`
	Callback *CallbackQuery `json:"callback_query"`
	Message  Message        `json:"message"`
}

type Message struct {
	ID         int64           `json:"message_id"`
	Text       string          `json:"text"`
	ThreadID   int64           `json:"message_thread_id"`
	IsTopic    bool            `json:"is_topic_message"`
	SenderChat json.RawMessage `json:"sender_chat"`
	Chat       struct {
		ID    int64  `json:"id"`
		Type  string `json:"type"`
		Title string `json:"title"`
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
	req, err := http.NewRequestWithContext(b.baseContext(), "POST", fmt.Sprintf(telegramAPI, b.config.BotToken, method), strings.NewReader(params.Encode()))
	if err != nil {
		return nil, fmt.Errorf("invalid Telegram %s request", method)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := b.client.Do(req)
	// The URL in an HTTP client error includes the bot token.
	if err != nil {
		return nil, fmt.Errorf("Telegram %s failed, check network", method)
	}
	defer resp.Body.Close()
	var reply struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Description string          `json:"description"`
		Parameters  struct {
			RetryAfter      int   `json:"retry_after"`
			MigrateToChatID int64 `json:"migrate_to_chat_id"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxTelegramResponseBytes)).Decode(&reply); err != nil {
		return nil, fmt.Errorf("invalid Telegram response (HTTP %d)", resp.StatusCode)
	}
	if !reply.OK || resp.StatusCode != 200 {
		if resp.StatusCode == 429 {
			b.telegramRetry = time.Now().Add(time.Duration(max(1, reply.Parameters.RetryAfter)) * time.Second)
		}
		desc := strings.Join(strings.Fields(reply.Description), " ")
		if b.config.BotToken != "" {
			desc = strings.ReplaceAll(desc, b.config.BotToken, "[redacted]")
		}
		if r := []rune(desc); len(r) > 160 {
			desc = string(r[:159]) + "…"
		}
		return nil, &telegramError{
			method:    method,
			status:    resp.StatusCode,
			desc:      desc,
			migrateTo: reply.Parameters.MigrateToChatID,
		}
	}
	return reply.Result, nil
}

func (b *Bot) getUpdates(offset int64, timeout int) ([]Update, error) {
	data, err := b.telegram("getUpdates", url.Values{
		"offset": {strconv.FormatInt(offset, 10)}, "timeout": {strconv.Itoa(timeout)}, "allowed_updates": {`["message","callback_query"]`},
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

func (b *Bot) post(dest Destination, message string, buttons [][]InlineKeyboardButton) error {
	_, err := b.sendOrEdit(dest, 0, message, buttons)
	return err
}

func (b *Bot) sendOrEdit(dest Destination, id int64, message string, buttons [][]InlineKeyboardButton) (int64, error) {
	if b.config.OwnerID == "" || (dest.ChatID != b.config.OwnerID && !validID(dest.ChatID, false)) || dest.TopicID < 0 {
		return 0, errors.New("invalid Telegram destination")
	}
	params := url.Values{
		"chat_id": {dest.ChatID}, "text": {message}, "parse_mode": {"HTML"},
		"link_preview_options": {`{"is_disabled":true}`},
	}
	method := "sendMessage"
	if id > 0 {
		method = "editMessageText"
		params.Set("message_id", strconv.FormatInt(id, 10))
	} else if dest.TopicID > 0 {
		params.Set("message_thread_id", strconv.FormatInt(dest.TopicID, 10))
	}
	if len(buttons) > 0 {
		markup, err := json.Marshal(InlineKeyboardMarkup{InlineKeyboard: buttons})
		if err != nil {
			return 0, err
		}
		params.Set("reply_markup", string(markup))
	}
	data, err := b.telegram(method, params)
	if err != nil {
		return 0, err
	}
	if id == 0 && len(buttons) > 0 {
		var result struct {
			ID int64 `json:"message_id"`
		}
		if err := json.Unmarshal(data, &result); err != nil {
			return 0, err
		}
		id = result.ID
	}
	return id, nil
}

func (b *Bot) registerCommands() error {
	commands, err := json.Marshal([]struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}{
		{"list", "Manage repository watches"},
		{"watch", "Watch a repository branch"},
		{"latest", "Preview the latest commit"},
		{"unwatch", "Stop watching a repository branch"},
		{"status", "Show watch and polling status"},
		{"settings", "Show polling and menu settings"},
		{"id", "Show chat and topic IDs"},
		{"help", "Show usage help"},
	})
	if err != nil {
		return err
	}
	_, err = b.telegram("setMyCommands", url.Values{"commands": {string(commands)}})
	return err
}

func (b *Bot) statusText(origin Destination, private bool) (string, error) {
	var scope *Destination
	if !private {
		scope = &origin
	}
	watches, err := b.watches(scope)
	if err != nil {
		return "", err
	}
	var active, paused, errored int
	destinations := make(map[Destination]bool)
	for _, w := range watches {
		destinations[w.Destination] = true
		if w.Paused {
			paused++
		} else {
			active++
			if w.AccessError {
				errored++
			}
		}
	}
	lastPoll := "never"
	if !b.lastPoll.IsZero() {
		age := max(time.Duration(0), time.Since(b.lastPoll).Truncate(time.Second))
		lastPoll = b.lastPoll.UTC().Format("2006-01-02 15:04:05 UTC") + " (" + age.String() + " ago)"
	}
	lines := []string{
		"<b>Status</b>",
		"",
		fmt.Sprintf("Watches · %d active, %d paused, %d access errors", active, paused, errored),
	}
	if private {
		lines = append(lines, fmt.Sprintf("Destinations · %d", len(destinations)))
	}
	lines = append(lines,
		fmt.Sprintf("Poll interval · %d seconds", b.config.Sleep),
		"Last poll · "+lastPoll,
	)
	if private {
		now := time.Now()
		seenTokens := make(map[string]bool)
		limitedTokens := 0
		for _, token := range b.config.GithubTokens {
			if token == "" || seenTokens[token] {
				continue
			}
			seenTokens[token] = true
			if now.Before(b.githubRetry[token]) {
				limitedTokens++
			}
		}
		tokenLine := fmt.Sprintf("GitHub tokens · %d configured", len(seenTokens))
		if limitedTokens > 0 {
			tokenLine += fmt.Sprintf(" (%d cooling down)", limitedTokens)
		}
		lines = append(lines, tokenLine)
		if rem := time.Until(b.githubRetry[""]).Truncate(time.Second); rem > 0 {
			lines = append(lines, "GitHub anonymous · cooling down "+rem.String())
		}
		if rem := time.Until(b.telegramRetry).Truncate(time.Second); rem > 0 {
			lines = append(lines, "Telegram API · cooling down "+rem.String())
		}
	}
	return strings.Join(lines, "\n"), nil
}

const helpText = `<b>GitHub commit alerts</b>

/watch owner/repo [branch] — start at the current commit
/latest owner/repo [branch] — preview a commit
/list — manage repositories and settings
/list keyword — find a repository
/unwatch owner/repo [branch] — stop alerts
/status — show watch and polling status
/settings — show polling settings

In groups, watches belong to the current chat or topic.
In a DM, /watch, /list and /unwatch use the configured destination. Append --here for private alerts.
Omit the branch to follow the default branch.
<code>/watch varyg1001/nyaa-rss-to-tg</code>`

func normalizeRepo(raw string) string {
	repo := strings.ToLower(strings.TrimSpace(raw))
	for _, prefix := range []string{"https://github.com/", "http://github.com/", "https://www.github.com/", "http://www.github.com/"} {
		if trimmed, ok := strings.CutPrefix(repo, prefix); ok {
			repo = trimmed
			break
		}
	}
	repo = strings.TrimSuffix(repo, "/")
	repo = strings.TrimSuffix(repo, ".git")
	return repo
}

func (b *Bot) handle(msg Message) error {
	if msg.From.ID <= 0 || msg.Forward != nil || msg.SenderChat != nil {
		return nil
	}
	sender := strconv.FormatInt(msg.From.ID, 10)
	private := msg.Chat.Type == "private"
	switch msg.Chat.Type {
	case "private":
		if msg.Chat.ID != msg.From.ID {
			return nil
		}
	case "group", "supergroup":
		if msg.Chat.ID >= 0 {
			return nil
		}
	default:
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
	if b.config.OwnerID == "" {
		if private && (cmd == "/start" || cmd == "/id") {
			_, err := b.telegram("sendMessage", url.Values{"chat_id": {sender}, "text": {"Your Telegram user ID is " + sender + ". Set TELEGRAM_OWNER_ID and restart."}})
			return err
		}
		return nil
	}
	if sender != b.config.OwnerID {
		return nil
	}
	origin := Destination{ChatID: strconv.FormatInt(msg.Chat.ID, 10)}
	// Ordinary replies can also carry a thread ID. Only forum topics need it.
	if msg.IsTopic {
		if msg.ThreadID <= 0 {
			return nil
		}
		origin.TopicID = msg.ThreadID
	}
	dest := origin
	if private {
		if args[len(args)-1] == "--here" {
			args = args[:len(args)-1]
		} else if b.config.DefaultChat.ChatID != "" {
			dest = b.config.DefaultChat
		}
	}
	reply := func(text string) error { return b.post(origin, text, nil) }
	switch cmd {
	case "/start", "/help":
		if cmd == "/start" && private && len(args) == 2 && strings.HasPrefix(args[1], "m-") {
			return b.openPrivate(args[1])
		}
		return reply(helpText)
	case "/id":
		return reply(fmt.Sprintf("Chat <code>%s</code> · topic <code>%d</code>", origin.ChatID, origin.TopicID))
	case "/status":
		text, err := b.statusText(origin, private)
		if err != nil {
			return err
		}
		return reply(text)
	case "/list", "/listintegrations", "/settings":
		m := &menu{bot: b, view: origin, dest: dest, title: msg.Chat.Title}
		if cmd == "/settings" {
			return m.settings()
		}
		return m.home(0, strings.Join(args[1:], " "), "")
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
		return reply(usage)
	}
	w := Watch{Destination: dest, Repo: normalizeRepo(args[1])}
	if len(args) == 3 {
		w.Branch = args[2]
	}
	if !validRepo(w.Repo) || !validBranch(w.Branch) {
		return reply(usage)
	}

	if cmd == "/unwatch" {
		removed, err := b.removeWatch(w)
		if err != nil {
			return err
		}
		if !removed {
			return reply("No watch for " + w.label())
		}
		return reply("Stopped watching " + b.displayWatch(w).label())
	}
	if cmd == "/watch" {
		var exists bool
		if err := b.db.QueryRow("SELECT EXISTS(SELECT 1 FROM watches WHERE chat_id=? AND topic_id=? AND repo=? AND branch=?)", dest.ChatID, dest.TopicID, w.Repo, w.Branch).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return reply("Already watching " + b.displayWatch(w).label())
		}
	}
	head, etag, err := b.latest(w)
	if err != nil {
		return reply("Could not read " + w.label() + " (" + html.EscapeString(err.Error()) + ").")
	}
	if cmd == "/latest" {
		return reply(b.displayWatch(w).label() + "\n\n" + head.line(w.Repo))
	}
	w.SHA, w.ETag = head.SHA, etag
	if _, err := b.db.Exec(insertWatch, dest.ChatID, dest.TopicID, w.Repo, w.Branch, w.SHA, w.ETag, false); err != nil {
		return err
	}
	return reply("Watching " + b.displayWatch(w).label() + "\n\n" + head.line(w.Repo))
}

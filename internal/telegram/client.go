package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	apiURL           = "https://api.telegram.org/bot%s/%s"
	maxResponseBytes = 2 << 20
)

var ErrRateLimited = errors.New("Telegram rate limited")

// Client calls the Bot API. It is not safe for concurrent use.
type Client struct {
	Token string
	HTTP  *http.Client
	Ctx   context.Context
	// RetryAt is when Telegram allows requests again after a 429 reply.
	RetryAt time.Time
}

// Error is a request that Telegram answered with ok=false.
type Error struct {
	Method      string
	Status      int
	Description string
	// MigrateTo is the new supergroup ID when a group was upgraded.
	MigrateTo int64
}

func (e *Error) Error() string {
	if e.Description == "" {
		return fmt.Sprintf("Telegram %s failed (HTTP %d)", e.Method, e.Status)
	}
	return fmt.Sprintf("Telegram %s failed (HTTP %d: %s)", e.Method, e.Status, e.Description)
}

// IsPermanent reports whether err means the chat or topic will keep
// rejecting messages, for example because the bot was removed.
func IsPermanent(err error) bool {
	var te *Error
	if !errors.As(err, &te) || te.MigrateTo < 0 {
		return false
	}
	if te.Status == http.StatusForbidden {
		return true
	}
	if te.Status != http.StatusBadRequest {
		return false
	}
	desc := strings.ToLower(te.Description)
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

func (c *Client) context() context.Context {
	if c.Ctx != nil {
		return c.Ctx
	}
	return context.Background()
}

// Call sends one Bot API request and returns its result.
func (c *Client) Call(method string, params url.Values) (json.RawMessage, error) {
	if time.Now().Before(c.RetryAt) {
		return nil, ErrRateLimited
	}
	req, err := http.NewRequestWithContext(c.context(), "POST", fmt.Sprintf(apiURL, c.Token, method), strings.NewReader(params.Encode()))
	if err != nil {
		return nil, fmt.Errorf("invalid Telegram %s request", method)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.HTTP.Do(req)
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
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&reply); err != nil {
		return nil, fmt.Errorf("invalid Telegram response (HTTP %d)", resp.StatusCode)
	}
	if !reply.OK || resp.StatusCode != 200 {
		if resp.StatusCode == 429 {
			c.RetryAt = time.Now().Add(time.Duration(max(1, reply.Parameters.RetryAfter)) * time.Second)
		}
		desc := strings.Join(strings.Fields(reply.Description), " ")
		if c.Token != "" {
			desc = strings.ReplaceAll(desc, c.Token, "[redacted]")
		}
		if r := []rune(desc); len(r) > 160 {
			desc = string(r[:159]) + "…"
		}
		return nil, &Error{Method: method, Status: resp.StatusCode, Description: desc, MigrateTo: reply.Parameters.MigrateToChatID}
	}
	return reply.Result, nil
}

// Username returns the bot's own username from getMe.
func (c *Client) Username() (string, error) {
	data, err := c.Call("getMe", nil)
	if err != nil {
		return "", err
	}
	var user struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(data, &user); err != nil || user.Username == "" {
		return "", errors.New("invalid Telegram bot profile")
	}
	return user.Username, nil
}

func (c *Client) GetUpdates(offset int64, timeout int) ([]Update, error) {
	data, err := c.Call("getUpdates", url.Values{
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

// Send posts an HTML message, or replaces the text of message id when it is
// positive. It returns the message ID when the message carries buttons.
func (c *Client) Send(dest Destination, id int64, text string, buttons [][]Button) (int64, error) {
	params := url.Values{
		"chat_id": {dest.ChatID}, "text": {text}, "parse_mode": {"HTML"},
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
		markup, err := json.Marshal(struct {
			InlineKeyboard [][]Button `json:"inline_keyboard"`
		}{buttons})
		if err != nil {
			return 0, err
		}
		params.Set("reply_markup", string(markup))
	}
	data, err := c.Call(method, params)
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

// SendPlain posts unformatted text, for replies before the owner is known.
func (c *Client) SendPlain(chatID, text string) error {
	_, err := c.Call("sendMessage", url.Values{"chat_id": {chatID}, "text": {text}})
	return err
}

func (c *Client) AnswerCallback(id, text string) error {
	_, err := c.Call("answerCallbackQuery", url.Values{"callback_query_id": {id}, "text": {text}})
	return err
}

// Command is one entry of the bot's slash command menu.
type Command struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

func (c *Client) SetCommands(commands []Command) error {
	data, err := json.Marshal(commands)
	if err != nil {
		return err
	}
	_, err = c.Call("setMyCommands", url.Values{"commands": {string(data)}})
	return err
}

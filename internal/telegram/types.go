// Package telegram is a small client for the parts of the Telegram Bot API
// that the bot uses.
package telegram

import (
	"encoding/json"
	"strconv"
)

// Destination is a chat, or a forum topic inside a chat when TopicID is set.
type Destination struct {
	ChatID  string
	TopicID int64
}

// ValidID reports whether value is a canonical, non-zero Telegram ID with the
// given sign. Users are positive and groups are negative.
func ValidID(value string, positive bool) bool {
	id, err := strconv.ParseInt(value, 10, 64)
	return err == nil && id != 0 && (id > 0) == positive && strconv.FormatInt(id, 10) == value
}

type Button struct {
	Text         string `json:"text"`
	URL          string `json:"url,omitempty"`
	CallbackData string `json:"callback_data,omitempty"`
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

type CallbackQuery struct {
	ID   string `json:"id"`
	Data string `json:"data"`
	From struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Message Message `json:"message"`
}

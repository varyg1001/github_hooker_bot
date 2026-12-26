// Package config reads the bot's settings from .env and the environment.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/varyg1001/github_hooker_bot/internal/telegram"
)

type Config struct {
	BotToken string
	// OwnerID is the only Telegram user allowed to manage watches. Empty
	// means setup mode, where the bot only tells users their ID.
	OwnerID string
	// DefaultChat receives watches created from the owner's private chat.
	DefaultChat  telegram.Destination
	PollInterval int // seconds
	// GitHubTokens maps variable names such as GITHUB_TOKEN_1 to tokens.
	GitHubTokens map[string]string
	DatabasePath string
}

var tokenPattern = regexp.MustCompile(`^[0-9]+:[a-zA-Z0-9_-]+$`)

var githubTokenName = regexp.MustCompile(`^GITHUB_TOKEN(_[A-Za-z0-9_-]+)?$`)

// Load reads KEY=value lines from filename, if it exists. Process environment
// variables take precedence.
func Load(filename string) (Config, error) {
	// Keep the process environment authoritative, including explicitly empty values.
	values := make(map[string]string)
	file, err := os.Open(filename)
	if err == nil {
		defer file.Close()
		scanner := bufio.NewScanner(file)
		for line := 1; scanner.Scan(); line++ {
			text := strings.TrimSpace(scanner.Text())
			if text == "" || strings.HasPrefix(text, "#") {
				continue
			}
			key, value, ok := strings.Cut(text, "=")
			key = strings.TrimSpace(key)
			if !ok || key == "" {
				return Config{}, fmt.Errorf("invalid .env assignment on line %d", line)
			}
			value = strings.TrimSpace(value)
			if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[0] == value[len(value)-1] {
				value = value[1 : len(value)-1]
			}
			values[key] = value
		}
		if err := scanner.Err(); err != nil {
			return Config{}, err
		}
	} else if !os.IsNotExist(err) {
		return Config{}, err
	}
	return parse(values, os.Environ())
}

func parse(values map[string]string, environ []string) (Config, error) {
	for _, entry := range environ {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	config := Config{
		BotToken:     values["TELEGRAM_BOT_TOKEN"],
		OwnerID:      values["TELEGRAM_OWNER_ID"],
		PollInterval: 300,
		GitHubTokens: make(map[string]string),
		DatabasePath: values["DATABASE_PATH"],
	}
	if !tokenPattern.MatchString(config.BotToken) {
		return config, errors.New("set TELEGRAM_BOT_TOKEN in .env to the token from BotFather")
	}
	chat := values["TELEGRAM_CHAT_ID"]
	// The original private-only configuration used the owner ID as chat ID.
	if config.OwnerID == "" && telegram.ValidID(chat, true) {
		config.OwnerID = chat
	}
	if config.OwnerID != "" && !telegram.ValidID(config.OwnerID, true) {
		return config, errors.New("TELEGRAM_OWNER_ID must be a positive Telegram user ID")
	}
	if chat != "" && chat != config.OwnerID && !telegram.ValidID(chat, false) {
		return config, errors.New("TELEGRAM_CHAT_ID must be a negative group ID or your own Telegram user ID")
	}
	if chat != "" && config.OwnerID == "" {
		return config, errors.New("set TELEGRAM_OWNER_ID to your positive user ID when configuring a group")
	}
	config.DefaultChat.ChatID = chat
	if topic := values["TELEGRAM_TOPIC_ID"]; topic != "" {
		if !telegram.ValidID(chat, false) || !telegram.ValidID(topic, true) {
			return config, errors.New("TELEGRAM_TOPIC_ID requires a positive topic ID and a negative TELEGRAM_CHAT_ID")
		}
		config.DefaultChat.TopicID, _ = strconv.ParseInt(topic, 10, 64)
	}
	if seconds := values["GITHUB_POLL_INTERVAL"]; seconds != "" {
		n, err := strconv.Atoi(seconds)
		if err != nil || n < 15 || n > 86400 {
			return config, errors.New("GITHUB_POLL_INTERVAL must be between 15 and 86400 seconds")
		}
		config.PollInterval = n
	}
	if config.DatabasePath == "" {
		config.DatabasePath = "data/github_hooker_bot.db"
	}
	for key, token := range values {
		if token == "" || (key != "GITHUB_TOKEN" && !strings.HasPrefix(key, "GITHUB_TOKEN_")) {
			continue
		}
		if !githubTokenName.MatchString(key) {
			return config, errors.New("invalid GITHUB_TOKEN_ variable name")
		}
		config.GitHubTokens[key] = token
	}
	return config, nil
}

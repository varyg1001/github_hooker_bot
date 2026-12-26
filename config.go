package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

type MainConfig struct {
	BotToken     string
	OwnerID      string
	DefaultChat  Destination
	Sleep        int
	GithubToken  string
	GithubTokens map[string]string
	DatabasePath string
}

var tokenPattern = regexp.MustCompile(`^[0-9]+:[a-zA-Z0-9_-]+$`)

func getMainConfig(filename string) (MainConfig, error) {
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
				return MainConfig{}, fmt.Errorf("invalid .env assignment on line %d", line)
			}
			value = strings.TrimSpace(value)
			if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[0] == value[len(value)-1] {
				value = value[1 : len(value)-1]
			}
			values[key] = value
		}
		if err := scanner.Err(); err != nil {
			return MainConfig{}, err
		}
	} else if !os.IsNotExist(err) {
		return MainConfig{}, err
	}
	return parseConfig(values, os.Environ())
}

func parseConfig(values map[string]string, environ []string) (MainConfig, error) {
	for _, entry := range environ {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	config := MainConfig{
		BotToken:     values["TELEGRAM_BOT_TOKEN"],
		OwnerID:      values["TELEGRAM_OWNER_ID"],
		Sleep:        300,
		GithubToken:  values["GITHUB_TOKEN"],
		GithubTokens: make(map[string]string),
		DatabasePath: values["DATABASE_PATH"],
	}
	if !tokenPattern.MatchString(config.BotToken) {
		return config, errors.New("set TELEGRAM_BOT_TOKEN in .env to the token from BotFather")
	}
	chat := values["TELEGRAM_CHAT_ID"]
	// The original private-only configuration used the owner ID as chat ID.
	if config.OwnerID == "" && validID(chat, true) {
		config.OwnerID = chat
	}
	if config.OwnerID != "" && !validID(config.OwnerID, true) {
		return config, errors.New("TELEGRAM_OWNER_ID must be a positive Telegram user ID")
	}
	if chat != "" && chat != config.OwnerID && !validID(chat, false) {
		return config, errors.New("TELEGRAM_CHAT_ID must be a negative group ID or your own Telegram user ID")
	}
	if chat != "" && config.OwnerID == "" {
		return config, errors.New("set TELEGRAM_OWNER_ID to your positive user ID when configuring a group")
	}
	config.DefaultChat.ChatID = chat
	if topic := values["TELEGRAM_TOPIC_ID"]; topic != "" {
		if !validID(chat, false) || !validID(topic, true) {
			return config, errors.New("TELEGRAM_TOPIC_ID requires a positive topic ID and a negative TELEGRAM_CHAT_ID")
		}
		config.DefaultChat.TopicID, _ = strconv.ParseInt(topic, 10, 64)
	}
	if seconds := values["GITHUB_POLL_INTERVAL"]; seconds != "" {
		n, err := strconv.Atoi(seconds)
		if err != nil || n < 15 || n > 86400 {
			return config, errors.New("GITHUB_POLL_INTERVAL must be between 15 and 86400 seconds")
		}
		config.Sleep = n
	}
	if config.DatabasePath == "" {
		config.DatabasePath = "data/github_hooker_bot.db"
	}
	for key, token := range values {
		if !strings.HasPrefix(key, "GITHUB_TOKEN_") || token == "" {
			continue
		}
		owner := strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(key, "GITHUB_TOKEN_"), "_", "-"))
		if !ownerPattern.MatchString(owner) || config.GithubTokens[owner] != "" {
			return config, errors.New("invalid or duplicate GITHUB_TOKEN_ owner")
		}
		config.GithubTokens[owner] = token
	}
	return config, nil
}

func validID(value string, positive bool) bool {
	id, err := strconv.ParseInt(value, 10, 64)
	return err == nil && id != 0 && (id > 0) == positive && strconv.FormatInt(id, 10) == value
}

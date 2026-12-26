package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type MainConfig struct {
	BotToken     string            `json:"bot_token"`
	ChatId       string            `json:"chat_id"`
	Sleep        int               `json:"sleep"`
	GithubTokens map[string]string `json:"github_tokens"`
}

type Watch struct {
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	SHA         string `json:"sha"`
	ETag        string `json:"etag,omitempty"`
	AccessError bool   `json:"access_error,omitempty"`
}

type Cache struct {
	ChatId  string  `json:"chat_id"`
	Watches []Watch `json:"watches"`
}

type Bot struct {
	config        MainConfig
	cache         Cache
	filename      string
	client        *http.Client
	username      string
	githubRetry   map[string]time.Time
	telegramRetry time.Time
}

var tokenPattern = regexp.MustCompile(`^[0-9]+:[a-zA-Z0-9_-]+$`)

func getMainConfig(filename string) (MainConfig, error) {
	config := MainConfig{Sleep: 300}
	data, err := os.ReadFile(filename)
	if err != nil {
		return config, fmt.Errorf("failed to load config: %w", err)
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return config, fmt.Errorf("error parsing config: %w", err)
	}
	if !tokenPattern.MatchString(config.BotToken) {
		return config, errors.New("set bot_token in config.json to the token from BotFather")
	}
	if config.ChatId != "" {
		id, err := strconv.ParseInt(config.ChatId, 10, 64)
		if err != nil || id < 1 || strconv.FormatInt(id, 10) != config.ChatId {
			return config, errors.New("chat_id must be your positive Telegram user ID or empty for setup")
		}
	}
	if config.Sleep < 15 || config.Sleep > 86400 {
		return config, errors.New("sleep must be between 15 and 86400 seconds")
	}
	tokens := make(map[string]string)
	for owner, token := range config.GithubTokens {
		key := strings.ToLower(owner)
		if !ownerPattern.MatchString(key) || token == "" || tokens[key] != "" {
			return config, errors.New("github_tokens needs unique GitHub owner names and non-empty tokens")
		}
		tokens[key] = token
	}
	config.GithubTokens = tokens
	return config, nil
}

func loadCache(filename, chatID string) (Cache, error) {
	cache := Cache{ChatId: chatID}
	data, err := os.ReadFile(filename)
	if errors.Is(err, os.ErrNotExist) {
		return cache, nil
	}
	if err != nil {
		return cache, err
	}
	var saved Cache
	if err := json.Unmarshal(data, &saved); err != nil {
		return cache, fmt.Errorf("error parsing cache: %w", err)
	}
	if saved.ChatId != chatID {
		return cache, errors.New("cache belongs to a different Telegram owner, use a separate data directory")
	}
	for _, watch := range saved.Watches {
		if !validRepo(watch.Repo) || !shaPattern.MatchString(watch.SHA) || !validBranch(watch.Branch) {
			return cache, errors.New("invalid watch in cache")
		}
	}
	return saved, nil
}

// Write alongside the cache so a restart never sees a partial JSON file.
func writeCache(filename string, cache Cache) error {
	data, err := json.MarshalIndent(cache, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(filename), ".cache-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), filename)
}

func (b *Bot) save(cache Cache) error {
	if err := writeCache(b.filename, cache); err != nil {
		return fmt.Errorf("failed to write cache: %w", err)
	}
	b.cache = cache
	return nil
}

func (b *Bot) run() error {
	me, err := b.telegram("getMe", nil)
	if err != nil {
		return err
	}
	var user struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(me, &user); err != nil || user.Username == "" {
		return errors.New("invalid Telegram bot profile")
	}
	b.username = strings.ToLower(user.Username)
	log.Printf("Started @%s", user.Username)
	if b.config.ChatId == "" {
		log.Print("Setup only. Send /start privately, set chat_id and restart.")
	}

	var offset int64
	var nextCheck time.Time
	for {
		if delay := time.Until(b.telegramRetry); delay > 0 {
			time.Sleep(delay)
		}
		if time.Now().After(nextCheck) {
			if b.config.ChatId != "" {
				if err := b.poll(); err != nil {
					return err
				}
			}
			nextCheck = time.Now().Add(time.Duration(b.config.Sleep) * time.Second)
			if time.Now().Before(b.telegramRetry) {
				continue
			}
		}
		timeout := max(1, min(25, int(time.Until(nextCheck).Seconds())))
		updates, err := b.getUpdates(offset, timeout)
		if err != nil {
			log.Printf("[ERROR] %v", err)
			time.Sleep(5 * time.Second)
			continue
		}
		for _, update := range updates {
			if err := b.handle(update.Message); err != nil {
				log.Printf("[ERROR] %v", err)
			}
			offset = update.ID + 1
			if time.Now().Before(b.telegramRetry) {
				break
			}
		}
	}
}

func main() {
	log.SetPrefix("github_hooker_bot: ")
	config, err := getMainConfig("config.json")
	if err != nil {
		log.Fatal(err)
	}
	bot := Bot{
		config: config, filename: "data/cache.json",
		githubRetry: make(map[string]time.Time),
		client:      &http.Client{Timeout: 40 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	if config.ChatId != "" {
		if err := os.MkdirAll("data", 0700); err != nil {
			log.Fatal(err)
		}
		bot.cache, err = loadCache(bot.filename, config.ChatId)
		if err != nil {
			log.Fatal(err)
		}
		if err := bot.save(bot.cache); err != nil {
			log.Fatal(err)
		}
	}
	if err := bot.run(); err != nil {
		log.Fatal(err)
	}
}

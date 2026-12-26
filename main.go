package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
)

type Bot struct {
	config        MainConfig
	db            *sql.DB
	client        *http.Client
	username      string
	githubRetry   map[string]time.Time
	telegramRetry time.Time
	pending       *deviceLogin
	login         *githubSession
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
		log.Print("Setup only. Send /start privately, set TELEGRAM_CHAT_ID and restart.")
	}

	var offset int64
	var nextCheck time.Time
	for {
		if delay := time.Until(b.telegramRetry); delay > 0 {
			time.Sleep(delay)
		}
		if b.pending != nil && !time.Now().Before(b.pending.Next) {
			if err := b.pollLogin(); err != nil {
				log.Printf("[ERROR] %v", err)
			}
			continue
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
		wake := nextCheck
		if b.pending != nil && b.pending.Next.Before(wake) {
			wake = b.pending.Next
		}
		timeout := max(1, min(25, int(time.Until(wake).Seconds())))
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
	config, err := getMainConfig(".env")
	if err != nil {
		log.Fatal(err)
	}
	bot := Bot{
		config:      config,
		githubRetry: make(map[string]time.Time),
		client:      &http.Client{Timeout: 40 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	if config.ChatId != "" {
		bot.db, err = openDatabase(config.DatabasePath, config.ChatId)
		if err != nil {
			log.Fatal(err)
		}
		defer bot.db.Close()
		if err := bot.loadSession(); err != nil {
			log.Fatal(err)
		}
	}
	if err := bot.run(); err != nil {
		log.Fatal(err)
	}
}

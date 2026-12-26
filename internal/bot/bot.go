package bot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
)

type Bot struct {
	ctx           context.Context
	menus         map[string]*menu
	config        MainConfig
	db            *sql.DB
	client        *http.Client
	username      string
	discovered    map[string][]string
	githubRetry   map[string]time.Time
	heads         map[string]head
	defaults      map[string]defaultBranch
	telegramRetry time.Time
	lastPoll      time.Time
}

var startupBackoff = 2 * time.Second

func (b *Bot) startProfile() (string, error) {
	delay := startupBackoff
	for attempt := range 5 {
		me, err := b.telegram("getMe", nil)
		if err == nil {
			var user struct {
				Username string `json:"username"`
			}
			if err := json.Unmarshal(me, &user); err != nil || user.Username == "" {
				return "", errors.New("invalid Telegram bot profile")
			}
			return user.Username, nil
		}
		var te *telegramError
		if b.baseContext().Err() != nil || (errors.As(err, &te) && (te.status == http.StatusUnauthorized || te.status == http.StatusNotFound)) || attempt == 4 {
			return "", err
		}
		log.Printf("[WARNING] Startup getMe failed (%v); retrying in %s", err, delay)
		if !b.sleep(delay) {
			return "", b.baseContext().Err()
		}
		delay *= 2
	}
	return "", errors.New("failed to reach Telegram")
}

func (b *Bot) baseContext() context.Context {
	if b.ctx != nil {
		return b.ctx
	}
	return context.Background()
}

func (b *Bot) sleep(d time.Duration) bool {
	if d <= 0 {
		return b.baseContext().Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-b.baseContext().Done():
		return false
	case <-timer.C:
		return true
	}
}

func New(ctx context.Context, config MainConfig) (*Bot, error) {
	b := &Bot{
		ctx:         ctx,
		config:      config,
		githubRetry: make(map[string]time.Time),
		client:      &http.Client{Timeout: 40 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	if config.OwnerID != "" {
		db, err := openDatabase(config.DatabasePath, config.OwnerID)
		if err != nil {
			return nil, err
		}
		b.db = db
	}
	return b, nil
}

func (b *Bot) Close() error {
	if b.db == nil {
		return nil
	}
	return b.db.Close()
}

func (b *Bot) Run() error {
	username, err := b.startProfile()
	if err != nil {
		if b.baseContext().Err() != nil {
			log.Print("Shutting down")
			return nil
		}
		return err
	}
	b.username = strings.ToLower(username)
	log.Printf("Started @%s", username)
	if err := b.registerCommands(); err != nil {
		log.Printf("[WARNING] Failed to register Telegram commands: %v", err)
	}
	if b.config.OwnerID == "" {
		log.Print("Setup only. Send /start privately, set TELEGRAM_OWNER_ID and restart.")
	}

	var offset int64
	var nextCheck time.Time
	for {
		if b.baseContext().Err() != nil {
			log.Print("Shutting down")
			return nil
		}
		if delay := time.Until(b.telegramRetry); delay > 0 {
			if !b.sleep(delay) {
				log.Print("Shutting down")
				return nil
			}
		}
		if time.Now().After(nextCheck) {
			if b.config.OwnerID != "" {
				if err := b.poll(); err != nil {
					return err
				}
			}
			if b.baseContext().Err() != nil {
				log.Print("Shutting down")
				return nil
			}
			if time.Now().Before(b.telegramRetry) {
				nextCheck = b.telegramRetry
				continue
			}
			b.lastPoll = time.Now()
			nextCheck = b.lastPoll.Add(time.Duration(b.config.Sleep) * time.Second)
		}
		timeout := max(1, min(25, int(time.Until(nextCheck).Seconds())))
		updates, err := b.getUpdates(offset, timeout)
		if err != nil {
			if b.baseContext().Err() != nil {
				log.Print("Shutting down")
				return nil
			}
			log.Printf("[ERROR] %v", err)
			if !b.sleep(5 * time.Second) {
				log.Print("Shutting down")
				return nil
			}
			continue
		}
		for _, update := range updates {
			if err := b.handleUpdate(update); err != nil {
				log.Printf("[ERROR] %v", err)
			}
			offset = update.ID + 1
			if time.Now().Before(b.telegramRetry) || b.baseContext().Err() != nil {
				break
			}
		}
	}
}

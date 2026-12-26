// Package bot connects GitHub watches to Telegram chats: commands, menus and
// the polling loop that delivers commit alerts.
package bot

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/varyg1001/github_hooker_bot/internal/config"
	"github.com/varyg1001/github_hooker_bot/internal/github"
	"github.com/varyg1001/github_hooker_bot/internal/store"
	"github.com/varyg1001/github_hooker_bot/internal/telegram"
)

type Bot struct {
	ctx      context.Context
	config   config.Config
	client   *http.Client // shared by gh and tg
	gh       *github.Client
	tg       *telegram.Client
	store    *store.Store // nil in setup mode
	username string       // lowercase, for matching /command@username
	menus    map[string]*menu
	lastPoll time.Time
}

// New opens the database unless the bot is in setup mode.
func New(ctx context.Context, cfg config.Config) (*Bot, error) {
	client := &http.Client{Timeout: 40 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	b := newBot(ctx, cfg, client)
	if cfg.OwnerID != "" {
		s, err := store.Open(cfg.DatabasePath, cfg.OwnerID)
		if err != nil {
			return nil, err
		}
		b.useStore(s)
	}
	return b, nil
}

func newBot(ctx context.Context, cfg config.Config, client *http.Client) *Bot {
	if ctx == nil {
		ctx = context.Background()
	}
	return &Bot{
		ctx:    ctx,
		config: cfg,
		client: client,
		gh:     &github.Client{HTTP: client, Ctx: ctx, Tokens: cfg.GitHubTokens, RetryAt: make(map[string]time.Time)},
		tg:     &telegram.Client{Token: cfg.BotToken, HTTP: client, Ctx: ctx},
	}
}

func (b *Bot) useStore(s *store.Store) {
	b.store = s
	b.gh.Store = s
}

func (b *Bot) Close() error {
	if b.store == nil {
		return nil
	}
	return b.store.Close()
}

// Run serves Telegram updates and polls GitHub until the context ends.
func (b *Bot) Run() error {
	username, err := b.startProfile()
	if err == nil {
		b.username = strings.ToLower(username)
		log.Printf("Started @%s", username)
		if err := b.registerCommands(); err != nil {
			log.Printf("[WARNING] Failed to register Telegram commands: %v", err)
		}
		if b.config.OwnerID == "" {
			log.Print("Setup only. Send /start privately, set TELEGRAM_OWNER_ID and restart.")
		}
		err = b.loop()
	}
	if b.ctx.Err() != nil {
		log.Print("Shutting down")
		return nil
	}
	return err
}

var startupBackoff = 2 * time.Second

// startProfile fetches the bot's username, retrying transient failures.
func (b *Bot) startProfile() (string, error) {
	delay := startupBackoff
	for attempt := range 5 {
		username, err := b.tg.Username()
		if err == nil {
			return username, nil
		}
		var te *telegram.Error
		if b.ctx.Err() != nil || (errors.As(err, &te) && (te.Status == http.StatusUnauthorized || te.Status == http.StatusNotFound)) || attempt == 4 {
			return "", err
		}
		log.Printf("[WARNING] Startup getMe failed (%v); retrying in %s", err, delay)
		if !b.sleep(delay) {
			return "", b.ctx.Err()
		}
		delay *= 2
	}
	return "", errors.New("failed to reach Telegram")
}

// loop alternates GitHub polls with Telegram long polling until the context ends.
func (b *Bot) loop() error {
	var offset int64
	var nextCheck time.Time
	for b.sleep(time.Until(b.tg.RetryAt)) {
		if time.Now().After(nextCheck) {
			if b.config.OwnerID != "" {
				if err := b.poll(); err != nil {
					return err
				}
			}
			if time.Now().Before(b.tg.RetryAt) {
				nextCheck = b.tg.RetryAt
				continue
			}
			b.lastPoll = time.Now()
			nextCheck = b.lastPoll.Add(time.Duration(b.config.PollInterval) * time.Second)
		}
		timeout := max(1, min(25, int(time.Until(nextCheck).Seconds())))
		updates, err := b.tg.GetUpdates(offset, timeout)
		if err != nil {
			if b.ctx.Err() == nil {
				log.Printf("[ERROR] %v", err)
				b.sleep(5 * time.Second)
			}
			continue
		}
		for _, update := range updates {
			if err := b.handleUpdate(update); err != nil {
				log.Printf("[ERROR] %v", err)
			}
			offset = update.ID + 1
			if time.Now().Before(b.tg.RetryAt) || b.ctx.Err() != nil {
				break
			}
		}
	}
	return nil
}

// sleep waits for d and reports false if the context ended first.
func (b *Bot) sleep(d time.Duration) bool {
	if d <= 0 {
		return b.ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-b.ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// send posts or edits a message after checking that dest is the owner's
// private chat or a group.
func (b *Bot) send(dest telegram.Destination, id int64, text string, buttons [][]telegram.Button) (int64, error) {
	if b.config.OwnerID == "" || (dest.ChatID != b.config.OwnerID && !telegram.ValidID(dest.ChatID, false)) || dest.TopicID < 0 {
		return 0, errors.New("invalid Telegram destination")
	}
	return b.tg.Send(dest, id, text, buttons)
}

func (b *Bot) post(dest telegram.Destination, text string, buttons [][]telegram.Button) error {
	_, err := b.send(dest, 0, text, buttons)
	return err
}

func (b *Bot) owner() telegram.Destination { return telegram.Destination{ChatID: b.config.OwnerID} }

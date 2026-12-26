package bot

import (
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"github.com/varyg1001/github_hooker_bot/internal/github"
	"github.com/varyg1001/github_hooker_bot/internal/store"
	"github.com/varyg1001/github_hooker_bot/internal/telegram"
)

func (b *Bot) registerCommands() error {
	return b.tg.SetCommands([]telegram.Command{
		{Command: "list", Description: "Manage repository watches"},
		{Command: "watch", Description: "Watch a repository branch"},
		{Command: "latest", Description: "Preview the latest commit"},
		{Command: "unwatch", Description: "Stop watching a repository branch"},
		{Command: "status", Description: "Show watch and polling status"},
		{Command: "settings", Description: "Show polling and menu settings"},
		{Command: "id", Description: "Show chat and topic IDs"},
		{Command: "help", Description: "Show usage help"},
	})
}

func (b *Bot) statusText(origin telegram.Destination, private bool) (string, error) {
	var scope *telegram.Destination
	if !private {
		scope = &origin
	}
	watches, err := b.store.Watches(scope)
	if err != nil {
		return "", err
	}
	var active, paused, errored int
	destinations := make(map[telegram.Destination]bool)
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
		fmt.Sprintf("Poll interval · %d seconds", b.config.PollInterval),
		"Last poll · "+lastPoll,
	)
	if private {
		total, limited := b.gh.TokenCount()
		tokenLine := fmt.Sprintf("GitHub tokens · %d configured", total)
		if limited > 0 {
			tokenLine += fmt.Sprintf(" (%d cooling down)", limited)
		}
		lines = append(lines, tokenLine)
		if rem := time.Until(b.gh.RetryAt[""]).Truncate(time.Second); rem > 0 {
			lines = append(lines, "GitHub anonymous · cooling down "+rem.String())
		}
		if rem := time.Until(b.tg.RetryAt).Truncate(time.Second); rem > 0 {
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

func (b *Bot) handle(msg telegram.Message) error {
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
			return b.tg.SendPlain(sender, "Your Telegram user ID is "+sender+". Set TELEGRAM_OWNER_ID and restart.")
		}
		return nil
	}
	if sender != b.config.OwnerID {
		return nil
	}
	origin := telegram.Destination{ChatID: strconv.FormatInt(msg.Chat.ID, 10)}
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
	w := store.Watch{Destination: dest, Repo: github.NormalizeRepo(args[1])}
	if len(args) == 3 {
		w.Branch = args[2]
	}
	if !github.ValidRepo(w.Repo) || !github.ValidBranch(w.Branch) {
		return reply(usage)
	}

	if cmd == "/unwatch" {
		removed, err := b.store.RemoveWatch(w)
		if err != nil {
			return err
		}
		if !removed {
			return reply("No watch for " + label(w))
		}
		return reply("Stopped watching " + label(b.displayWatch(w)))
	}
	if cmd == "/watch" {
		exists, err := b.store.HasWatch(w)
		if err != nil {
			return err
		}
		if exists {
			return reply("Already watching " + label(b.displayWatch(w)))
		}
	}
	head, etag, err := b.gh.Latest(w.Repo, w.Branch, "")
	if err != nil {
		return reply("Could not read " + label(w) + " (" + html.EscapeString(err.Error()) + ").")
	}
	if cmd == "/latest" {
		return reply(label(b.displayWatch(w)) + "\n\n" + commitLine(head, w.Repo))
	}
	w.SHA, w.ETag = head.SHA, etag
	if _, err := b.store.AddWatch(w); err != nil {
		return err
	}
	return reply("Watching " + label(b.displayWatch(w)) + "\n\n" + commitLine(head, w.Repo))
}

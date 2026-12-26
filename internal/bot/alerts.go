package bot

import (
	"errors"
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/varyg1001/github_hooker_bot/internal/github"
	"github.com/varyg1001/github_hooker_bot/internal/store"
	"github.com/varyg1001/github_hooker_bot/internal/telegram"
)

// poll checks every active watch once and saves what changed.
func (b *Bot) poll() error {
	if b.config.OwnerID == "" || b.store == nil {
		return errors.New("missing Telegram owner")
	}
	watches, err := b.store.Watches(nil)
	if err != nil {
		return err
	}
	defer b.gh.ShareLatest()()
	type key struct {
		dest         telegram.Destination
		repo, branch string
	}
	existing := make(map[key]bool, len(watches))
	for _, w := range watches {
		existing[key{w.Destination, w.Repo, w.Branch}] = true
	}
	// Groups upgraded to supergroups during this poll, old chat → new chat.
	migrated := make(map[string]string)
	for _, w := range watches {
		if b.ctx.Err() != nil {
			break
		}
		if w.Paused {
			continue
		}
		if to, ok := migrated[w.Destination.ChatID]; ok {
			w.Destination.ChatID = to
			if existing[key{w.Destination, w.Repo, w.Branch}] {
				continue // the new chat's own watch survived the migration
			}
		}
		updated, err := b.check(w)
		if to, ok := b.migrate(w, err); ok {
			migrated[w.Destination.ChatID] = to
			w.Destination.ChatID = to
			if existing[key{w.Destination, w.Repo, w.Branch}] {
				continue
			}
			updated, err = b.check(w)
		}
		if err != nil {
			log.Printf("[WARNING] %s: %v", w.Repo, err)
		}
		if updated != w {
			if err := b.store.SaveState(updated); err != nil {
				return err
			}
		}
		if time.Now().Before(b.tg.RetryAt) {
			break
		}
	}
	return nil
}

// check sends an alert if the branch moved and returns the watch's new state.
func (b *Bot) check(w store.Watch) (store.Watch, error) {
	head, etag, err := b.gh.Latest(w.Repo, w.Branch, w.ETag)
	if err != nil {
		if errors.Is(err, github.ErrAccess) && !w.AccessError {
			msg := "Cannot read this branch. Check access and the repository name."
			if errors.Is(err, github.ErrMoved) {
				msg = "This repository moved or was renamed. Remove this watch and add the new name."
			}
			if sendErr := b.post(w.Destination, label(w)+"\n"+msg, nil); sendErr != nil {
				return w, sendErr
			}
			w.AccessError = true
		}
		return w, err
	}
	if head.SHA != "" && head.SHA != w.SHA {
		if err := b.notify(w, head); err != nil {
			if telegram.IsPermanent(err) {
				w.Paused = true
				b.reportPaused(w, err)
			}
			return w, err
		}
		w.SHA = head.SHA
	}
	w.ETag = etag
	w.AccessError = false
	return w, nil
}

// notify summarizes the commits between the watch's last commit and head.
func (b *Bot) notify(w store.Watch, head github.Commit) error {
	diff, err := b.gh.Compare(w.Repo, w.SHA, head.SHA)
	if err != nil && !errors.Is(err, github.ErrNotFound) && !errors.Is(err, github.ErrInvalidRef) {
		return err
	}
	w = b.displayWatch(w)
	usable := diff.Status == "behind" || ((diff.Status == "ahead" || diff.Status == "diverged") && len(diff.Commits) > 0)
	if err != nil || !usable {
		return b.post(w.Destination, label(w)+"\nHistory unavailable. Current commit\n"+commitLine(head, w.Repo), nil)
	}
	base := "https://github.com/" + w.Repo
	action := telegram.Button{Text: "Compare changes", URL: base + "/compare/" + w.SHA + "..." + head.SHA}
	lines := []string{label(w), ""}
	if diff.Status == "behind" {
		action = telegram.Button{Text: "View commit", URL: base + "/commit/" + head.SHA}
		lines = append(lines, "Branch moved back to", commitLine(head, w.Repo))
	} else {
		if diff.Status == "diverged" {
			lines = append(lines, "Branch history changed")
		}
		title := fmt.Sprintf("%d new commits", diff.Total)
		if diff.Total == 1 {
			title = "1 new commit"
			action = telegram.Button{Text: "View commit", URL: base + "/commit/" + head.SHA}
		}
		sameAuthor := diff.Total == len(diff.Commits)
		for _, commit := range diff.Commits[1:] {
			if commit.Commit.Author.Name != diff.Commits[0].Commit.Author.Name {
				sameAuthor = false
				break
			}
		}
		if sameAuthor {
			title = "<b>" + author(diff.Commits[0]) + "</b> · " + title
		}
		lines = append(lines, title, "")
		recent := diff.Commits[max(0, len(diff.Commits)-5):]
		// GitHub's compare endpoint returns the oldest 250 commits for larger batches.
		if diff.Total > len(diff.Commits) && diff.Commits[len(diff.Commits)-1].SHA != head.SHA {
			if latest, err := b.gh.Recent(w.Repo, head.SHA, 5); err == nil && len(latest) > 0 {
				recent = latest
			} else {
				recent = []github.Commit{head}
			}
		}
		if diff.Total > len(recent) {
			lines = append(lines, fmt.Sprintf("… %d earlier", diff.Total-len(recent)))
		}
		for _, commit := range recent {
			if sameAuthor {
				lines = append(lines, commitSubject(commit, w.Repo))
			} else {
				lines = append(lines, commitLine(commit, w.Repo))
			}
		}
	}
	return b.post(w.Destination, strings.Join(lines, "\n"), [][]telegram.Button{{
		action, {Text: "Repository", URL: base},
	}})
}

// migrate moves a group's watches when Telegram reports that it was upgraded
// to a supergroup, and returns the new chat ID.
func (b *Bot) migrate(w store.Watch, err error) (string, bool) {
	var te *telegram.Error
	if !errors.As(err, &te) || te.MigrateTo >= 0 || w.Destination.ChatID == b.config.OwnerID {
		return "", false
	}
	oldChat, newChat := w.Destination.ChatID, strconv.FormatInt(te.MigrateTo, 10)
	if err := b.store.MigrateChat(oldChat, newChat); err != nil {
		log.Printf("[WARNING] %s: failed to migrate chat %s to %s: %v", w.Repo, oldChat, newChat, err)
		return "", false
	}
	if b.config.DefaultChat.ChatID == oldChat {
		notice := fmt.Sprintf("Chat <code>%s</code> upgraded to supergroup <code>%s</code>. Update TELEGRAM_CHAT_ID in .env and restart.", oldChat, newChat)
		if err := b.post(b.owner(), notice, nil); err != nil {
			log.Printf("[WARNING] %s: failed to notify owner about migrated chat: %v", w.Repo, err)
		}
	}
	return newChat, true
}

func (b *Bot) reportPaused(w store.Watch, err error) {
	if w.Destination.ChatID == b.config.OwnerID {
		return
	}
	notice := fmt.Sprintf("Paused alerts for %s in chat <code>%s</code>", label(w), w.Destination.ChatID)
	if w.Destination.TopicID > 0 {
		notice += fmt.Sprintf(" · topic <code>%d</code>", w.Destination.TopicID)
	}
	notice += ": " + html.EscapeString(err.Error())
	if err := b.post(b.owner(), notice, nil); err != nil {
		log.Printf("[WARNING] %s: failed to notify owner about paused watch: %v", w.Repo, err)
	}
}

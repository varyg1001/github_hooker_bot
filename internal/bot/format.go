package bot

import (
	"fmt"
	"html"
	"strings"

	"github.com/varyg1001/github_hooker_bot/internal/github"
	"github.com/varyg1001/github_hooker_bot/internal/store"
)

// Telegram messages use HTML. Repository names and SHAs are validated, so
// only free text such as branch names and commit messages needs escaping.

func label(w store.Watch) string {
	branch := w.Branch
	if branch == "" {
		branch = "default"
	}
	return fmt.Sprintf(`<b><a href="https://github.com/%s">%s</a></b> · <code>%s</code>`, w.Repo, w.Repo, html.EscapeString(branch))
}

// short collapses whitespace, truncates to limit runes and escapes HTML.
func short(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > limit {
		text = string(r[:limit-1]) + "…"
	}
	return html.EscapeString(text)
}

// displayWatch fills in the default branch name for labels.
func (b *Bot) displayWatch(w store.Watch) store.Watch {
	if w.Branch == "" {
		if name, ok := b.gh.DefaultBranch(w.Repo); ok {
			w.Branch = name
		}
	}
	return w
}

func author(c github.Commit) string {
	if c.Commit.Author.Name == "" {
		return "Unknown"
	}
	return short(c.Commit.Author.Name, 42)
}

func commitLine(c github.Commit, repo string) string {
	return commitSubject(c, repo) + " — <i>" + author(c) + "</i>"
}

func commitSubject(c github.Commit, repo string) string {
	if !github.ValidSHA(c.SHA) {
		return "(invalid commit)"
	}
	subject, _, _ := strings.Cut(strings.TrimSpace(c.Commit.Message), "\n")
	if subject == "" {
		subject = "(no subject)"
	}
	return fmt.Sprintf(`<a href="https://github.com/%s/commit/%s">%s</a> %s`, repo, c.SHA, c.SHA[:7], short(subject, 140))
}

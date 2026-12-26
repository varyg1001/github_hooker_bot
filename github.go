package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Commit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Name string `json:"name"`
		} `json:"author"`
	} `json:"commit"`
}

type Comparison struct {
	Status  string   `json:"status"`
	Total   int      `json:"total_commits"`
	Commits []Commit `json:"commits"`
}

var (
	ownerPattern  = regexp.MustCompile(`^[a-z0-9-]{1,39}$`)
	repoPattern   = regexp.MustCompile(`^[a-z0-9_.-]{1,100}$`)
	shaPattern    = regexp.MustCompile(`^[a-f0-9]{40}([a-f0-9]{24})?$`)
	errAccess     = errors.New("check repository, branch and token access")
	errInvalidRef = fmt.Errorf("empty repository or invalid branch: %w", errAccess)
	errRateLimit  = errors.New("GitHub rate limit reached, retrying later")
	errNotFound   = fmt.Errorf("GitHub 404: %w", errAccess)
)

func validRepo(repo string) bool {
	owner, name, _ := strings.Cut(repo, "/")
	return ownerPattern.MatchString(owner) && repoPattern.MatchString(name) && name != "." && name != ".."
}

func validBranch(branch string) bool {
	return len(branch) <= 200 && !strings.ContainsAny(branch, " \r\n\t")
}

func (b *Bot) githubAPI(token, path, etag string, result any) (string, error) {
	if time.Now().Before(b.githubRetry[token]) {
		return "", errRateLimit
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "https://api.github.com/"+path, nil)
	if err != nil {
		return "", errors.New("invalid GitHub request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "github_hooker_bot")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return "", errors.New("GitHub request failed, check network")
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNotModified:
		return etag, nil
	case http.StatusOK:
		if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
			return "", errors.New("invalid GitHub response")
		}
		return resp.Header.Get("ETag"), nil
	case http.StatusNotFound:
		return "", errNotFound
	case http.StatusForbidden, http.StatusTooManyRequests:
		if resp.StatusCode == 403 && resp.Header.Get("X-RateLimit-Remaining") != "0" && resp.Header.Get("Retry-After") == "" {
			return "", errAccess
		}
		seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		if seconds <= 0 {
			seconds = 60
		}
		retry := time.Now().Add(time.Duration(seconds) * time.Second)
		if resp.Header.Get("X-RateLimit-Remaining") == "0" {
			reset, _ := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64)
			if t := time.Unix(reset+1, 0); t.After(retry) {
				retry = t
			}
		}
		b.githubRetry[token] = retry
		return "", errRateLimit
	case http.StatusUnauthorized:
		return "", errAccess
	case http.StatusConflict, http.StatusUnprocessableEntity:
		return "", errInvalidRef
	default:
		return "", fmt.Errorf("GitHub HTTP %d", resp.StatusCode)
	}
}

type head struct {
	commit Commit
	etag   string
	err    error
}

// During a poll, watches of one branch in several chats share a single request.
func (b *Bot) latest(w Watch) (Commit, string, error) {
	key := w.Repo + "\x00" + w.Branch + "\x00" + w.ETag
	if h, ok := b.heads[key]; ok {
		return h.commit, h.etag, h.err
	}
	commit, etag, err := b.fetchLatest(w)
	if b.heads != nil {
		b.heads[key] = head{commit, etag, err}
	}
	return commit, etag, err
}

func (b *Bot) fetchLatest(w Watch) (Commit, string, error) {
	params := url.Values{"per_page": {"1"}}
	if w.Branch != "" {
		params.Set("sha", w.Branch)
	}
	var commits []Commit
	etag, err := b.github(w.Repo, "commits?"+params.Encode(), w.ETag, &commits)
	if err != nil {
		return Commit{}, "", err
	}
	if commits == nil && w.ETag != "" {
		return Commit{}, etag, nil
	}
	if len(commits) == 0 || !shaPattern.MatchString(commits[0].SHA) {
		return Commit{}, "", errors.New("no valid commit on this branch")
	}
	return commits[0], etag, nil
}

func (w Watch) label() string {
	branch := w.Branch
	if branch == "" {
		branch = "default"
	}
	return fmt.Sprintf(`<b><a href="https://github.com/%s">%s</a></b> · <code>%s</code>`, w.Repo, w.Repo, html.EscapeString(branch))
}

func short(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > limit {
		text = string(r[:limit-1]) + "…"
	}
	return html.EscapeString(text)
}

type defaultBranch struct {
	name    string
	expires time.Time
}

// Default branches rarely change, so labels reuse the name for a few minutes.
func (b *Bot) displayWatch(w Watch) Watch {
	if w.Branch != "" {
		return w
	}
	if cached, ok := b.defaults[w.Repo]; ok && time.Now().Before(cached.expires) {
		w.Branch = cached.name
		return w
	}
	var info repository
	if _, err := b.github(w.Repo, "", "", &info); err == nil && info.DefaultBranch != "" && validBranch(info.DefaultBranch) {
		if b.defaults == nil {
			b.defaults = make(map[string]defaultBranch)
		}
		b.defaults[w.Repo] = defaultBranch{info.DefaultBranch, time.Now().Add(10 * time.Minute)}
		w.Branch = info.DefaultBranch
	}
	return w
}

func (c Commit) author() string {
	if c.Commit.Author.Name == "" {
		return "Unknown"
	}
	return short(c.Commit.Author.Name, 42)
}

func (c Commit) line(repo string) string {
	return c.subject(repo) + " — <i>" + c.author() + "</i>"
}

func (c Commit) subject(repo string) string {
	if !shaPattern.MatchString(c.SHA) {
		return "(invalid commit)"
	}
	subject, _, _ := strings.Cut(strings.TrimSpace(c.Commit.Message), "\n")
	if subject == "" {
		subject = "(no subject)"
	}
	return fmt.Sprintf(`<a href="https://github.com/%s/commit/%s">%s</a> %s`, repo, c.SHA, c.SHA[:7], short(subject, 140))
}

func (b *Bot) notify(w Watch, head Commit) error {
	path := "compare/" + w.SHA + "..." + head.SHA
	var diff Comparison
	_, err := b.github(w.Repo, path, "", &diff)
	if errors.Is(err, errNotFound) {
		w = b.displayWatch(w)
		return b.post(w.Destination, w.label()+"\nHistory unavailable. Current commit\n"+head.line(w.Repo), nil)
	}
	if err != nil {
		return err
	}
	w = b.displayWatch(w)
	base := "https://github.com/" + w.Repo
	action := InlineKeyboardButton{Text: "Compare changes", URL: base + "/" + path}
	lines := []string{w.label(), ""}
	if diff.Status == "behind" {
		lines = append(lines, "Branch moved back to", head.line(w.Repo))
	} else {
		if diff.Status != "ahead" && diff.Status != "diverged" || len(diff.Commits) == 0 {
			return errors.New("invalid GitHub comparison")
		}
		if diff.Status == "diverged" {
			lines = append(lines, "Branch history changed")
		}
		title := fmt.Sprintf("%d new commits", diff.Total)
		if diff.Total == 1 {
			title = "1 new commit"
		}
		sameAuthor := diff.Total == len(diff.Commits)
		for _, commit := range diff.Commits[1:] {
			if commit.Commit.Author.Name != diff.Commits[0].Commit.Author.Name {
				sameAuthor = false
				break
			}
		}
		if sameAuthor {
			title = "<b>" + diff.Commits[0].author() + "</b> · " + title
		}
		if diff.Total == 1 {
			action = InlineKeyboardButton{Text: "View commit", URL: base + "/commit/" + head.SHA}
		}
		lines = append(lines, title, "")
		recent := diff.Commits[max(0, len(diff.Commits)-5):]
		if diff.Total > len(recent) {
			lines = append(lines, fmt.Sprintf("… %d earlier", diff.Total-len(recent)))
		}
		for _, commit := range recent {
			if sameAuthor {
				lines = append(lines, commit.subject(w.Repo))
			} else {
				lines = append(lines, commit.line(w.Repo))
			}
		}
	}
	return b.post(w.Destination, strings.Join(lines, "\n"), [][]InlineKeyboardButton{{
		action, {Text: "Repository", URL: base},
	}})
}

func (b *Bot) check(w Watch) (Watch, error) {
	head, etag, err := b.latest(w)
	if err != nil {
		if errors.Is(err, errAccess) && !w.AccessError {
			if sendErr := b.post(w.Destination, w.label()+"\nCannot read this branch. Check access and the repository name.", nil); sendErr != nil {
				return w, sendErr
			}
			w.AccessError = true
		}
		return w, err
	}
	if head.SHA != "" && head.SHA != w.SHA {
		if err := b.notify(w, head); err != nil {
			return w, err
		}
		w.SHA = head.SHA
	}
	w.ETag = etag
	w.AccessError = false
	return w, nil
}

func (b *Bot) poll() error {
	if b.config.OwnerID == "" || b.db == nil {
		return errors.New("missing Telegram owner")
	}
	watches, err := b.watches(nil)
	if err != nil {
		return err
	}
	b.heads = make(map[string]head)
	defer func() { b.heads = nil }()
	for _, w := range watches {
		if w.Paused {
			continue
		}
		updated, err := b.check(w)
		if err != nil {
			log.Printf("[WARNING] %s: %v", w.Repo, err)
		}
		if updated != w {
			_, err := b.db.Exec("UPDATE watches SET sha=?,etag=?,access_error=? WHERE chat_id=? AND topic_id=? AND repo=? AND branch=?", updated.SHA, updated.ETag, updated.AccessError, w.Destination.ChatID, w.Destination.TopicID, w.Repo, w.Branch)
			if err != nil {
				return err
			}
		}
		if time.Now().Before(b.telegramRetry) {
			break
		}
	}
	return nil
}

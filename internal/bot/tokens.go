package bot

import (
	"database/sql"
	"errors"
	"log"
	"slices"
	"strings"
	"time"
)

// Names, not token values, identify credentials across config changes.
func (b *Bot) tokenNames(repo, saved string) []string {
	tokens := b.config.GithubTokens
	keys := make([]string, 0, len(tokens))
	for key := range tokens {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	owner, _, _ := strings.Cut(repo, "/")
	var ordered []string
	seen := make(map[string]bool)
	add := func(key string) {
		if token := tokens[key]; token != "" && !seen[token] {
			ordered = append(ordered, key)
			seen[token] = true
		}
	}
	add(saved)
	// An owner-specific name is a preference, never a requirement.
	var matching []string
	for _, key := range keys {
		label, ok := strings.CutPrefix(key, "GITHUB_TOKEN_")
		if ok && strings.EqualFold(strings.ReplaceAll(label, "_", "-"), owner) {
			matching = append(matching, key)
			if slices.Contains(b.discovered[repo], key) {
				add(key)
			}
		}
	}
	for _, key := range b.discovered[repo] {
		add(key)
	}
	for _, key := range matching {
		add(key)
	}
	add("GITHUB_TOKEN")
	// Preserve anonymous reads for public projects without a known credential.
	if repo != "" && len(ordered) == 0 {
		ordered = append(ordered, "")
	}
	for _, key := range keys {
		add(key)
	}
	return ordered
}

func (b *Bot) github(repo, path, etag string, result any) (string, error) {
	endpoint := "repos/" + repo
	if path != "" {
		endpoint += "/" + path
	}
	var saved string
	err := b.db.QueryRow("SELECT token_name FROM repository_tokens WHERE repo=?", repo).Scan(&saved)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", errors.New("cannot load GitHub token preference")
	}
	var firstErr error
	for _, name := range b.tokenNames(repo, saved) {
		token := b.config.GithubTokens[name]
		if time.Now().Before(b.githubRetry[token]) {
			if name == "" {
				if firstErr == nil {
					firstErr = errRateLimit
				}
				etag = ""
				continue
			}
			if firstErr != nil {
				continue
			}
		}
		next, err := b.githubAPI(token, endpoint, etag, result)
		if err == nil {
			// Metadata alone does not prove that the token can read commits.
			if name != "" && name != saved && (strings.HasPrefix(path, "commits?") || strings.HasPrefix(path, "branches?")) {
				_, saveErr := b.db.Exec("INSERT OR REPLACE INTO repository_tokens(repo,token_name) VALUES(?,?)", repo, name)
				if saveErr != nil {
					log.Printf("[WARNING] %s: failed to save GitHub token preference", repo)
				}
			}
			return next, nil
		}
		if name == "" && errors.Is(err, errRateLimit) {
			if firstErr == nil {
				firstErr = err
			}
			etag = ""
			continue
		}
		if !errors.Is(err, errAccess) || errors.Is(err, errInvalidRef) || errors.Is(err, errMoved) {
			return "", err
		}
		if firstErr == nil || errors.Is(firstErr, errRateLimit) {
			firstErr = err
		}
		// Avoid reusing the failed credential's HTTP validator on a retry.
		etag = ""
	}
	return "", firstErr
}

// Package github reads commits, branches and repository lists from the
// GitHub REST API, choosing a working token for each repository.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const maxResponseBytes = 10 << 20

// TokenStore remembers which token variable last worked for a repository.
// It stores variable names, never token values.
type TokenStore interface {
	SavedToken(repo string) (string, error)
	SaveToken(repo, name string) error
}

// Client is not safe for concurrent use.
type Client struct {
	HTTP *http.Client
	Ctx  context.Context
	// Tokens maps variable names such as GITHUB_TOKEN_1 to token values.
	Tokens map[string]string
	Store  TokenStore
	// RetryAt holds rate limit cooldowns by token value, "" for anonymous.
	RetryAt map[string]time.Time

	discovered map[string][]string // repository → token names that list it
	heads      map[string]head
	defaults   map[string]defaultBranch
}

func (c *Client) context() context.Context {
	if c.Ctx != nil {
		return c.Ctx
	}
	return context.Background()
}

// API sends one GET request with a single token and decodes the JSON reply.
// It returns the response's ETag, or etag itself on 304 Not Modified.
func (c *Client) API(token, path, etag string, result any) (string, error) {
	if time.Now().Before(c.RetryAt[token]) {
		return "", ErrRateLimit
	}
	timeout := 15 * time.Second
	if strings.Contains(path, "/compare/") {
		timeout = 25 * time.Second
	}
	ctx, cancel := context.WithTimeout(c.context(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "https://api.github.com/"+path, nil)
	if err != nil {
		return "", errors.New("invalid GitHub request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	req.Header.Set("User-Agent", "github_hooker_bot")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", errors.New("GitHub request failed, check network")
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNotModified:
		return etag, nil
	case http.StatusOK:
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(result); err != nil {
			return "", errors.New("invalid GitHub response")
		}
		return resp.Header.Get("ETag"), nil
	case http.StatusMovedPermanently, http.StatusPermanentRedirect:
		return "", ErrMoved
	case http.StatusNotFound:
		return "", ErrNotFound
	case http.StatusForbidden, http.StatusTooManyRequests:
		if resp.StatusCode == 403 && resp.Header.Get("X-RateLimit-Remaining") != "0" && resp.Header.Get("Retry-After") == "" {
			return "", ErrAccess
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
		if c.RetryAt == nil {
			c.RetryAt = make(map[string]time.Time)
		}
		c.RetryAt[token] = retry
		return "", ErrRateLimit
	case http.StatusUnauthorized:
		return "", ErrAccess
	case http.StatusConflict, http.StatusUnprocessableEntity:
		return "", ErrInvalidRef
	default:
		return "", fmt.Errorf("GitHub HTTP %d", resp.StatusCode)
	}
}

// Repo requests repos/{repo}/{path}, trying each candidate token in turn on
// access errors, and remembers the token that could read branches or commits.
func (c *Client) Repo(repo, path, etag string, result any) (string, error) {
	endpoint := "repos/" + repo
	if path != "" {
		endpoint += "/" + path
	}
	var saved string
	if c.Store != nil {
		var err error
		if saved, err = c.Store.SavedToken(repo); err != nil {
			return "", errors.New("cannot load GitHub token preference")
		}
	}
	var firstErr error
	for _, name := range c.tokenNames(repo, saved) {
		token := c.Tokens[name]
		if time.Now().Before(c.RetryAt[token]) {
			if name == "" {
				if firstErr == nil {
					firstErr = ErrRateLimit
				}
				etag = ""
				continue
			}
			if firstErr != nil {
				continue
			}
		}
		next, err := c.API(token, endpoint, etag, result)
		if err == nil {
			// Metadata alone does not prove that the token can read commits.
			if c.Store != nil && name != "" && name != saved && (strings.HasPrefix(path, "commits?") || strings.HasPrefix(path, "branches?")) {
				if err := c.Store.SaveToken(repo, name); err != nil {
					log.Printf("[WARNING] %s: failed to save GitHub token preference", repo)
				}
			}
			return next, nil
		}
		if name == "" && errors.Is(err, ErrRateLimit) {
			if firstErr == nil {
				firstErr = err
			}
			etag = ""
			continue
		}
		if !errors.Is(err, ErrAccess) || errors.Is(err, ErrInvalidRef) || errors.Is(err, ErrMoved) {
			return "", err
		}
		if firstErr == nil || errors.Is(firstErr, ErrRateLimit) {
			firstErr = err
		}
		// Avoid reusing the failed credential's HTTP validator on a retry.
		etag = ""
	}
	return "", firstErr
}

// tokenNames orders the token names to try for repo. Names, not values,
// identify credentials across config changes. The empty name means anonymous.
func (c *Client) tokenNames(repo, saved string) []string {
	tokens := c.Tokens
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
			if slices.Contains(c.discovered[repo], key) {
				add(key)
			}
		}
	}
	for _, key := range c.discovered[repo] {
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

// TokenCount returns how many distinct tokens are configured and how many of
// them are waiting out a rate limit.
func (c *Client) TokenCount() (total, limited int) {
	now := time.Now()
	seen := make(map[string]bool)
	for _, token := range c.Tokens {
		if token == "" || seen[token] {
			continue
		}
		seen[token] = true
		if now.Before(c.RetryAt[token]) {
			limited++
		}
	}
	return len(seen), limited
}

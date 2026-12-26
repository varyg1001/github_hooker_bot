package main

import (
	"fmt"
	"slices"
	"strings"
)

type repository struct {
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
}

// Only construct requests to GitHub's API. Never follow pagination URLs with a token.
func collectPages[T any](b *Bot, token, path string) ([]T, error) {
	var all []T
	for page := 1; ; page++ {
		var items []T
		_, err := b.githubAPI(token, fmt.Sprintf("%s?per_page=100&page=%d", path, page), "", &items)
		if err != nil {
			return all, err
		}
		all = append(all, items...)
		if len(items) < 100 {
			return all, nil
		}
	}
}

func (b *Bot) repositories(filter string) ([]repository, string) {
	tokens := map[string]bool{}
	for _, token := range b.config.GithubTokens {
		tokens[token] = true
	}
	if b.config.GithubToken != "" {
		tokens[b.config.GithubToken] = true
	}
	if len(tokens) == 0 {
		return nil, "Set a GitHub token to browse repositories, or use /watch owner/repo."
	}
	repos := map[string]repository{}
	warning := ""
	for token := range tokens {
		items, err := collectPages[repository](b, token, "user/repos")
		if err != nil {
			warning = "Some repositories could not be loaded. Check token access and rate limits."
		}
		for _, r := range items {
			name := strings.ToLower(r.FullName)
			if !validRepo(name) || !strings.Contains(name, strings.ToLower(filter)) {
				continue
			}
			r.FullName = name
			repos[name] = r
		}
	}
	result := make([]repository, 0, len(repos))
	for _, r := range repos {
		result = append(result, r)
	}
	slices.SortFunc(result, func(a, b repository) int { return strings.Compare(a.FullName, b.FullName) })
	return result, warning
}

func (b *Bot) branches(repo string) ([]string, error) {
	type branch struct {
		Name string `json:"name"`
	}
	items, err := collectPages[branch](b, b.repoToken(repo), "repos/"+repo+"/branches")
	if err != nil {
		return nil, err
	}
	names := []string{""} // Keep following GitHub's default even if it is renamed.
	for _, item := range items {
		if item.Name != "" && validBranch(item.Name) {
			names = append(names, item.Name)
		}
	}
	return names, nil
}

package bot

import (
	"fmt"
	"slices"
	"strings"
)

type repository struct {
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
}

const maxDiscoveryPages = 20

// Only construct requests to GitHub's API. Never follow pagination URLs with a token.
func collectPages[T any](get func(query string, result any) (string, error)) ([]T, bool, error) {
	var all []T
	for page := 1; page <= maxDiscoveryPages; page++ {
		var items []T
		_, err := get(fmt.Sprintf("?per_page=100&page=%d", page), &items)
		if err != nil {
			return all, false, err
		}
		all = append(all, items...)
		if len(items) < 100 {
			return all, false, nil
		}
	}
	return all, true, nil
}

func (b *Bot) repositories(filter string) ([]repository, string) {
	tokens := b.tokenNames("", "")
	if len(tokens) == 0 {
		return nil, "Set a GitHub token to browse repositories, or use /watch owner/repo."
	}
	repos := map[string]repository{}
	warning := ""
	truncatedAny := false
	discovered := make(map[string][]string, len(b.discovered))
	for name, keys := range b.discovered {
		discovered[name] = slices.Clone(keys)
	}
	filter = strings.ToLower(filter)
	for _, key := range tokens {
		items, truncated, err := collectPages[repository](func(query string, result any) (string, error) {
			return b.githubAPI(b.config.GithubTokens[key], "user/repos"+query, "", result)
		})
		if err != nil {
			warning = "Some repositories could not be loaded. Check token access and rate limits."
		} else {
			for name, keys := range discovered {
				keys = slices.DeleteFunc(keys, func(k string) bool { return k == key })
				if len(keys) == 0 {
					delete(discovered, name)
				} else {
					discovered[name] = keys
				}
			}
		}
		if truncated {
			truncatedAny = true
		}
		for _, r := range items {
			name := strings.ToLower(r.FullName)
			if !validRepo(name) {
				continue
			}
			if !slices.Contains(discovered[name], key) {
				discovered[name] = append(discovered[name], key)
			}
			if !strings.Contains(name, filter) {
				continue
			}
			r.FullName = name
			repos[name] = r
		}
	}
	if truncatedAny && warning == "" {
		warning = "Showing the first 2,000 repositories per token. Use /list keyword or /watch owner/repo."
	}
	b.discovered = discovered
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
	items, _, err := collectPages[branch](func(query string, result any) (string, error) {
		return b.github(repo, "branches"+query, "", result)
	})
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

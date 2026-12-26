package github

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	ownerPattern = regexp.MustCompile(`^[a-z0-9_-]{1,39}$`)
	repoPattern  = regexp.MustCompile(`^[a-z0-9_.-]{1,100}$`)
	shaPattern   = regexp.MustCompile(`^[a-f0-9]{40}([a-f0-9]{24})?$`)
)

var (
	// ErrAccess wraps every error that another token might not have.
	ErrAccess     = errors.New("check repository, branch and token access")
	ErrInvalidRef = fmt.Errorf("empty repository or invalid branch: %w", ErrAccess)
	ErrMoved      = fmt.Errorf("repository moved or renamed: %w", ErrAccess)
	ErrNotFound   = fmt.Errorf("GitHub 404: %w", ErrAccess)
	ErrRateLimit  = errors.New("GitHub rate limit reached, retrying later")
)

// ValidRepo reports whether repo is a lowercase owner/name pair that is safe
// to put in API paths and HTML.
func ValidRepo(repo string) bool {
	owner, name, _ := strings.Cut(repo, "/")
	return ownerPattern.MatchString(owner) && repoPattern.MatchString(name) && name != "." && name != ".."
}

// ValidBranch rejects overlong names and names with spaces or control characters.
func ValidBranch(branch string) bool {
	if len(branch) > 200 {
		return false
	}
	for i := range len(branch) {
		if branch[i] <= 0x20 || branch[i] == 0x7f {
			return false
		}
	}
	return true
}

func ValidSHA(sha string) bool { return shaPattern.MatchString(sha) }

// NormalizeRepo turns owner/repo or a github.com URL into lowercase owner/repo.
// The result still needs ValidRepo.
func NormalizeRepo(raw string) string {
	repo := strings.ToLower(strings.TrimSpace(raw))
	for _, prefix := range []string{"https://github.com/", "http://github.com/", "https://www.github.com/", "http://www.github.com/"} {
		if trimmed, ok := strings.CutPrefix(repo, prefix); ok {
			repo = trimmed
			break
		}
	}
	repo = strings.TrimSuffix(repo, "/")
	repo = strings.TrimSuffix(repo, ".git")
	return repo
}

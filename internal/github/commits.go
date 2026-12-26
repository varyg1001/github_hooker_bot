package github

import (
	"errors"
	"net/url"
	"slices"
	"strconv"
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

type head struct {
	commit Commit
	etag   string
	err    error
}

// ShareLatest makes Latest reuse results for the same branch and ETag until
// done is called. A poll uses it so that watches of one branch in several
// chats share a single request.
func (c *Client) ShareLatest() (done func()) {
	c.heads = make(map[string]head)
	return func() { c.heads = nil }
}

// Latest returns the newest commit on branch, or GitHub's default branch when
// branch is empty. With a matching etag it returns an empty commit.
func (c *Client) Latest(repo, branch, etag string) (Commit, string, error) {
	key := repo + "\x00" + branch + "\x00" + etag
	if h, ok := c.heads[key]; ok {
		return h.commit, h.etag, h.err
	}
	commit, next, err := c.fetchLatest(repo, branch, etag)
	if c.heads != nil {
		c.heads[key] = head{commit, next, err}
	}
	return commit, next, err
}

func (c *Client) fetchLatest(repo, branch, etag string) (Commit, string, error) {
	params := url.Values{"per_page": {"1"}}
	if branch != "" {
		params.Set("sha", branch)
	}
	var commits []Commit
	next, err := c.Repo(repo, "commits?"+params.Encode(), etag, &commits)
	if err != nil {
		return Commit{}, "", err
	}
	if commits == nil && etag != "" {
		return Commit{}, next, nil
	}
	if len(commits) == 0 || !ValidSHA(commits[0].SHA) {
		return Commit{}, "", errors.New("no valid commit on this branch")
	}
	return commits[0], next, nil
}

func (c *Client) Compare(repo, base, head string) (Comparison, error) {
	var diff Comparison
	_, err := c.Repo(repo, "compare/"+base+"..."+head, "", &diff)
	return diff, err
}

// Recent returns up to n commits ending at sha, oldest first.
func (c *Client) Recent(repo, sha string, n int) ([]Commit, error) {
	params := url.Values{"sha": {sha}, "per_page": {strconv.Itoa(n)}}
	var commits []Commit
	if _, err := c.Repo(repo, "commits?"+params.Encode(), "", &commits); err != nil {
		return nil, err
	}
	slices.Reverse(commits)
	return commits, nil
}

type defaultBranch struct {
	name    string
	expires time.Time
}

// DefaultBranch returns the repository's default branch name. Names rarely
// change, so they are reused for ten minutes.
func (c *Client) DefaultBranch(repo string) (string, bool) {
	if cached, ok := c.defaults[repo]; ok && time.Now().Before(cached.expires) {
		return cached.name, true
	}
	var info Repository
	if _, err := c.Repo(repo, "", "", &info); err != nil || info.DefaultBranch == "" || !ValidBranch(info.DefaultBranch) {
		return "", false
	}
	now := time.Now()
	if c.defaults == nil {
		c.defaults = make(map[string]defaultBranch)
	} else if len(c.defaults) > 64 {
		for name, entry := range c.defaults {
			if !now.Before(entry.expires) {
				delete(c.defaults, name)
			}
		}
	}
	c.defaults[repo] = defaultBranch{info.DefaultBranch, now.Add(10 * time.Minute)}
	return info.DefaultBranch, true
}

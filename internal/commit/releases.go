package commit

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Release is a commit with a version tag.
type Release struct {
	Version     string
	Sha         string
	CommittedAt time.Time
}

// ReleaseSource lists the releases of a repository, newest first.
type ReleaseSource interface {
	Releases(ctx context.Context, repository string) ([]Release, error)
}

const (
	// A new release shows up after this time at the latest.
	releasesFresh = 10 * time.Minute
	// releasesRetry keeps page views from repeating a request that just failed.
	releasesRetry = time.Minute
	// The newest 500 tags.
	maxTagPages = 5
)

// versionTag matches 2.1, v2.1.0, and 2026.12.23, and no candidates such as v2.1.0-rc1.
var versionTag = regexp.MustCompile(`^[vV]?\d+(\.\d+){1,3}$`)

// releaseCache remembers each repository's releases. Its zero value is ready to use.
type releaseCache struct {
	mu    sync.Mutex
	repos map[string]*cachedReleases
}

type cachedReleases struct {
	turn     chan struct{} // has room for the reader that asks GitHub, so that others wait for the answer
	releases []Release
	err      error
	until    time.Time
}

func (c *releaseCache) entry(spec string) *cachedReleases {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.repos == nil {
		c.repos = make(map[string]*cachedReleases)
	}
	if c.repos[spec] == nil {
		c.repos[spec] = &cachedReleases{turn: make(chan struct{}, 1)}
	}
	return c.repos[spec]
}

// Releases implements ReleaseSource with the version tags on GitHub. A
// repository elsewhere, or a private one that the operator did not list, has
// none. When GitHub fails, the last list that it gave stays.
func (p *GitHubProvider) Releases(ctx context.Context, repository string) ([]Release, error) {
	spec, ok := repoSpec(NormalizeRepoURL(repository))
	if !ok {
		return nil, nil
	}
	entry := p.releases.entry(strings.ToLower(spec))
	select {
	case entry.turn <- struct{}{}:
		defer func() { <-entry.turn }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if p.now().Before(entry.until) {
		return entry.releases, entry.err
	}
	budget, cancel := context.WithTimeout(ctx, p.budget)
	defer cancel()
	releases, err := p.client.versionTags(budget, spec)
	switch {
	case err == nil, errors.Is(err, errPrivateRepository):
		entry.releases, entry.err, entry.until = releases, nil, p.now().Add(releasesFresh)
	case ctx.Err() != nil:
		return nil, err // The reader left. That says nothing about GitHub.
	default:
		if entry.releases == nil {
			entry.err = err
		}
		entry.until = p.now().Add(releasesRetry)
	}
	return entry.releases, entry.err
}

// tagsQuery reads tags with their commit times in one request. An annotated tag
// is an object of its own that points to the commit.
const tagsQuery = `query($owner: String!, $name: String!, $after: String) {
  repository(owner: $owner, name: $name) {
    isPrivate
    refs(refPrefix: "refs/tags/", first: 100, after: $after, orderBy: {field: TAG_COMMIT_DATE, direction: DESC}) {
      pageInfo { hasNextPage endCursor }
      nodes { name target { ...commit ... on Tag { target { ...commit } } } }
    }
  }
}
fragment commit on Commit { oid committedDate }`

type tagTarget struct {
	Oid           string    `json:"oid"`
	CommittedDate time.Time `json:"committedDate"`
}

type tagsAnswer struct {
	Data struct {
		Repository *struct {
			IsPrivate bool `json:"isPrivate"`
			Refs      struct {
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []struct {
					Name   string `json:"name"`
					Target struct {
						tagTarget
						Target *tagTarget `json:"target"`
					} `json:"target"`
				} `json:"nodes"`
			} `json:"refs"`
		} `json:"repository"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// versionTags returns the commits with a version tag, newest first.
func (c *GitHubClient) versionTags(ctx context.Context, spec string) ([]Release, error) {
	owner, name, _ := strings.Cut(spec, "/")
	variables := map[string]string{"owner": owner, "name": name}
	releases := []Release{}
	for range maxTagPages {
		query, err := json.Marshal(map[string]any{"query": tagsQuery, "variables": variables})
		if err != nil {
			return nil, err
		}
		var answer tagsAnswer
		if err := c.requestJSON(ctx, c.baseURL+"/graphql", query, &answer); err != nil {
			return nil, err
		}
		repository := answer.Data.Repository
		if len(answer.Errors) > 0 {
			return nil, fmt.Errorf("list the tags of %s: %s", spec, answer.Errors[0].Message)
		}
		if repository == nil {
			return nil, fmt.Errorf("list the tags of %s: GitHub did not return the repository", spec)
		}
		if repository.IsPrivate && !c.private[strings.ToLower(spec)] {
			return nil, errPrivateRepository
		}
		for _, tag := range repository.Refs.Nodes {
			target := tag.Target.tagTarget
			if tag.Target.Target != nil {
				target = *tag.Target.Target
			}
			// A tag can also name a file or a folder, which has no commit time.
			if versionTag.MatchString(tag.Name) && target.Oid != "" && !target.CommittedDate.IsZero() {
				releases = append(releases, Release{Version: tag.Name, Sha: target.Oid, CommittedAt: target.CommittedDate.UTC()})
			}
		}
		if !repository.Refs.PageInfo.HasNextPage {
			break
		}
		variables["after"] = repository.Refs.PageInfo.EndCursor
	}
	return releases, nil
}

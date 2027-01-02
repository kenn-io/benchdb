package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/storage"
)

// ErrReleasesUnavailable reports that the releases could not be read from the
// repository's host.
var ErrReleasesUnavailable = errors.New("cannot read the repository's tags")

// ReleaseList is the GET /api/releases response.
type ReleaseList struct {
	Repository string    `json:"repository"`
	Releases   []Release `json:"releases" nullable:"false" doc:"Newest first. Empty without version tags, for a repository without results, and for a server without access to its tags."`
}

// Release is a commit with a version tag.
type Release struct {
	Version     string    `json:"version" doc:"The tag, such as v2.1.0."`
	CommitSHA   string    `json:"commit_sha"`
	CommittedAt time.Time `json:"committed_at" doc:"When the commit landed, the time that orders commits everywhere in BenchDB."`
}

// WithReleases sets where the releases of a repository come from. Without a
// source, no repository has any.
func (r *Reader) WithReleases(source commit.ReleaseSource) *Reader {
	r.releases = source
	return r
}

// ListReleases returns the releases of a repository that has results here. For
// any other, BenchDB does not ask the host: anyone can call this, and the
// request carries the server's credentials.
func (r *Reader) ListReleases(ctx context.Context, repository string) (*ReleaseList, error) {
	list := &ReleaseList{Repository: commit.NormalizeRepoURL(repository), Releases: []Release{}}
	if r.releases == nil {
		return list, nil
	}
	known, err := r.store.SelectRepositories(ctx)
	if err != nil {
		return nil, fmt.Errorf("list repositories: %w", err)
	}
	if !slices.ContainsFunc(known, func(row storage.RepositoryRow) bool { return row.Repository == list.Repository }) {
		return list, nil
	}
	releases, err := r.releases.Releases(ctx, list.Repository)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrReleasesUnavailable, err)
	}
	for _, release := range releases {
		list.Releases = append(list.Releases, Release{Version: release.Version, CommitSHA: release.Sha, CommittedAt: release.CommittedAt})
	}
	return list, nil
}

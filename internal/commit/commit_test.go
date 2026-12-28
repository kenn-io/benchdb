package commit_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/commit"
)

// LocalProvider must satisfy the Provider interface.
var _ commit.Provider = commit.LocalProvider{}

func TestLocalProviderSynthesizesDefaultBranchCommit(t *testing.T) {
	ts := time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC)
	info, err := commit.LocalProvider{}.Resolve(t.Context(), commit.Request{
		Commit:          "abc123",
		Repository:      "https://github.com/org/repo",
		ResultTimestamp: ts,
	})
	require.NoError(t, err)
	require.NotNil(t, info)
	assert.Equal(t, "abc123", info.Sha)
	assert.Equal(t, "https://github.com/org/repo", info.Repository)
	// sha == fork_point_sha is what makes the commit count as on the default
	// branch, so the result passes the history membership filter.
	if assert.NotNil(t, info.ForkPointSha) {
		assert.Equal(t, "abc123", *info.ForkPointSha)
	}
	if assert.NotNil(t, info.Timestamp) {
		assert.True(t, info.Timestamp.Equal(ts), "Timestamp = %v, want %v", info.Timestamp, ts)
	}
	assert.Empty(t, info.Message, "expected empty message")
	assert.Empty(t, info.AuthorName, "expected empty author")
}

func TestLocalProviderKeepsBranchAndPullRequestCommitsOffTheDefaultBranch(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, req := range map[string]commit.Request{
		"branch":       {Commit: "abc123", Repository: "https://github.com/org/repo", ResultTimestamp: ts, Branch: "org:feature"},
		"pull request": {Commit: "abc123", Repository: "https://github.com/org/repo", ResultTimestamp: ts, PRNumber: new(12)},
	} {
		t.Run(name, func(t *testing.T) {
			info, err := commit.LocalProvider{}.Resolve(t.Context(), req)
			require.NoError(t, err)
			assert.Nil(t, info.ForkPointSha, "without a fork point the commit stays out of history")
			require.NotNil(t, info.Timestamp)
			assert.True(t, info.Timestamp.Equal(ts))
			if req.Branch != "" {
				require.NotNil(t, info.Branch)
				assert.Equal(t, req.Branch, *info.Branch)
			}
		})
	}
}

func TestLocalProviderStripsTrailingSlash(t *testing.T) {
	info, err := commit.LocalProvider{}.Resolve(t.Context(), commit.Request{
		Commit:          "x",
		Repository:      "https://github.com/org/repo///",
		ResultTimestamp: time.Unix(0, 0).UTC(),
	})
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/org/repo", info.Repository, "want trailing slashes stripped")
}

func TestLocalProviderNoCommitHashYieldsNil(t *testing.T) {
	info, err := commit.LocalProvider{}.Resolve(t.Context(), commit.Request{
		Commit:          "",
		Repository:      "https://github.com/org/repo",
		ResultTimestamp: time.Unix(0, 0).UTC(),
	})
	require.NoError(t, err)
	assert.Nil(t, info, "expected nil info for empty commit hash")
}

func TestNormalizeRepoURL(t *testing.T) {
	cases := map[string]string{
		"https://github.com/org/repo":    "https://github.com/org/repo",
		"https://github.com/org/repo/":   "https://github.com/org/repo",
		"https://github.com/org/repo///": "https://github.com/org/repo",
		"":                               "",
		// Legacy rewrites git@ remotes to https URLs before any other
		// normalization (benchmark_result.py:1495), so the two spellings
		// cannot split history fingerprints.
		"git@github.com:org/repo":  "https://github.com/org/repo",
		"git@github.com:org/repo/": "https://github.com/org/repo",
		"git@gitlab.com:org/repo":  "git@gitlab.com:org/repo", // only github.com is rewritten
		// Credentials must not reach a stored or shown repository.
		"https://user:token@github.com/org/repo":       "https://github.com/org/repo",
		"https://token@github.com/org/repo/":           "https://github.com/org/repo",
		"HTTPS://user:p@ss%zz@git.example:8443/a/repo": "HTTPS://git.example:8443/a/repo",
		"ssh://git:secret@git.example/org/repo":        "ssh://git.example/org/repo",
		"ssh://git@git.example/org/repo":               "ssh://git@git.example/org/repo",
		"https://git.example/org/repo@v2":              "https://git.example/org/repo@v2",
	}
	for in, want := range cases {
		assert.Equal(t, want, commit.NormalizeRepoURL(in), "NormalizeRepoURL(%q)", in)
	}
}

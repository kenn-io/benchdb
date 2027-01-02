package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/api"
	"go.kenn.io/benchdb/internal/auth"
	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/service"
)

func listResults(t *testing.T, tapi humatest.TestAPI, query string) service.ResultPage {
	t.Helper()
	resp := tapi.Get("/api/benchmark-results" + query)
	require.Equal(t, http.StatusOK, resp.Code, "list: %s", resp.Body.String())
	var page service.ResultPage
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
	return page
}

func TestListResultsOrderingAndFields(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	a := seedResult(t, tapi, seedOpts{sha: "c1", ts: day(1), data: []float64{10}})
	_ = a
	b := seedResult(t, tapi, seedOpts{sha: "c2", ts: day(2), data: []float64{20}})

	page := listResults(t, tapi, "")
	require.Len(t, page.Results, 2)
	// id DESC: the most-recently inserted (b) is first.
	assert.Equal(t, b, page.Results[0].ID)
	first := page.Results[0]
	assert.Equal(t, "run-1", first.RunID)
	assert.Equal(t, "bench", first.CaseName)
	assert.Equal(t, map[string]any{"source": "test"}, first.CaseTags)
	require.NotNil(t, first.Unit)
	assert.Equal(t, "s", *first.Unit)
	require.NotNil(t, first.SVS)
	assert.InDelta(t, 20.0, *first.SVS, 1e-9)
	assert.Equal(t, "min", first.SVSType)
	assert.False(t, first.HasError)
	require.NotNil(t, first.Commit)
	assert.Equal(t, "c2", first.Commit.Hash)
	assert.True(t, first.Commit.IsDefaultBranch)
	assert.Nil(t, page.NextPageCursor, "non-full page has no next cursor")
}

func TestListResultsMarksOffBranchCommit(t *testing.T) {
	tapi, pool, ctx := seedAPI(t)
	id := seedResult(t, tapi, seedOpts{sha: "pr-sha", ts: day(1), data: []float64{10}})
	_, err := pool.Exec(ctx,
		`UPDATE commit SET fork_point_sha = $1 WHERE repository = $2 AND sha = $3`,
		"base-sha", defaultRepo, "pr-sha")
	require.NoError(t, err)

	page := listResults(t, tapi, "")
	require.Len(t, page.Results, 1)
	assert.Equal(t, id, page.Results[0].ID)
	if assert.NotNil(t, page.Results[0].Commit) {
		assert.False(t, page.Results[0].Commit.IsDefaultBranch)
	}
}

func TestListResultsNamesTheRepositoryOfAResultWithoutACommit(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	seedResult(t, tapi, seedOpts{ts: day(1), data: []float64{10}})
	page := listResults(t, tapi, "")
	require.Len(t, page.Results, 1)
	assert.Nil(t, page.Results[0].Commit)
	assert.Equal(t, defaultRepo, page.Results[0].CommitRepoURL)
}

func TestRecentRunsMarkDefaultBranchCommits(t *testing.T) {
	tapi, pool, ctx := seedAPI(t)
	seedResult(t, tapi, seedOpts{sha: "main-sha", ts: day(1), data: []float64{10}, runID: "main-run"})
	seedResult(t, tapi, seedOpts{sha: "pr-sha", ts: day(2), data: []float64{10}, runID: "pr-run"})
	_, err := pool.Exec(ctx, `UPDATE commit SET fork_point_sha = 'main-sha' WHERE sha = 'pr-sha'`)
	require.NoError(t, err)

	resp := tapi.Get("/api/runs/recent?page_size=10")
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var page struct {
		Runs []struct {
			RunID  string `json:"run_id"`
			Commit struct {
				IsDefaultBranch bool `json:"is_default_branch"`
			} `json:"commit"`
		} `json:"runs"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
	flags := map[string]bool{}
	for _, run := range page.Runs {
		flags[run.RunID] = run.Commit.IsDefaultBranch
	}
	assert.Equal(t, map[string]bool{"main-run": true, "pr-run": false}, flags)
}

func TestListResultsRunIDFilter(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	seedResult(t, tapi, seedOpts{sha: "c1", ts: day(1), data: []float64{10}, runID: "run-a"})
	want := seedResult(t, tapi, seedOpts{
		sha:       "c2",
		ts:        day(2),
		data:      []float64{20},
		runID:     "run-b",
		runReason: "pull-request",
	})

	page := listResults(t, tapi, "?run_id=run-b")
	require.Len(t, page.Results, 1)
	assert.Equal(t, want, page.Results[0].ID)

	resp := tapi.Get("/api/benchmark-results?run_id=run-b")
	require.Equal(t, http.StatusOK, resp.Code, "list: %s", resp.Body.String())
	var raw struct {
		Results []map[string]any `json:"results"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &raw))
	require.Len(t, raw.Results, 1)
	assert.Equal(t, "pull-request", raw.Results[0]["run_reason"])
}

func TestListResultsBatchIDFilter(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	seedResult(t, tapi, seedOpts{sha: "c1", ts: day(1), data: []float64{10}, batchID: "batch-a"})
	want := seedResult(t, tapi, seedOpts{sha: "c2", ts: day(2), data: []float64{20}, batchID: "batch-b"})

	page := listResults(t, tapi, "?batch_id=batch-b")
	require.Len(t, page.Results, 1)
	assert.Equal(t, want, page.Results[0].ID)

	resp := tapi.Get("/api/benchmark-results?batch_id=batch-b")
	require.Equal(t, http.StatusOK, resp.Code, "list: %s", resp.Body.String())
	var raw struct {
		Results []map[string]any `json:"results"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &raw))
	require.Len(t, raw.Results, 1)
	assert.Equal(t, "batch-b", raw.Results[0]["batch_id"])
}

func TestListResultsCursorPagination(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	ids := make([]string, 0, 3)
	for i := range 3 {
		ids = append(ids, seedResult(t, tapi, seedOpts{sha: shaN(i), ts: day(i), data: []float64{float64(i + 1)}}))
	}
	// Newest-first: ids[2], ids[1], ids[0].
	page1 := listResults(t, tapi, "?page_size=2")
	require.Len(t, page1.Results, 2)
	assert.Equal(t, []string{ids[2], ids[1]}, []string{page1.Results[0].ID, page1.Results[1].ID})
	require.NotNil(t, page1.NextPageCursor, "full page returns a cursor")
	assert.Equal(t, ids[1], *page1.NextPageCursor)

	page2 := listResults(t, tapi, "?page_size=2&cursor="+*page1.NextPageCursor)
	require.Len(t, page2.Results, 1)
	assert.Equal(t, ids[0], page2.Results[0].ID)
	assert.Nil(t, page2.NextPageCursor, "final partial page has no cursor")
}

func TestListResultsEmptyFinalPage(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	ids := []string{
		seedResult(t, tapi, seedOpts{sha: "c1", ts: day(1), data: []float64{1}}),
		seedResult(t, tapi, seedOpts{sha: "c2", ts: day(2), data: []float64{2}}),
	}
	// Exactly page_size rows => a cursor is returned even though no rows remain.
	page1 := listResults(t, tapi, "?page_size=2")
	require.Len(t, page1.Results, 2)
	require.NotNil(t, page1.NextPageCursor)
	assert.Equal(t, ids[0], *page1.NextPageCursor)
	page2 := listResults(t, tapi, "?page_size=2&cursor="+*page1.NextPageCursor)
	assert.Empty(t, page2.Results, "one empty final page is acceptable")
	assert.Nil(t, page2.NextPageCursor)
}

func TestListResultsBadTimestampIs422(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	resp := tapi.Get("/api/benchmark-results?earliest_timestamp=not-a-date")
	require.Equal(t, http.StatusUnprocessableEntity, resp.Code, "body %s", resp.Body.String())
}

func TestListResultsTimestampFilterUTCNormalized(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	// Result at exactly 2026-01-01T00:00:00Z (day(0)).
	id := seedResult(t, tapi, seedOpts{sha: "c1", ts: day(0), data: []float64{10}})
	// earliest = 2026-01-01T04:00:00+05:00 == 2025-12-31T23:00:00Z, which is BEFORE
	// the result (00:00Z Jan 1), so the result must be included. Without .UTC(), the
	// naive wall-clock 04:00 would be AFTER 00:00 and wrongly exclude it.
	page := listResults(t, tapi, "?earliest_timestamp=2026-01-01T04:00:00%2B05:00")
	require.Len(t, page.Results, 1, "UTC-normalized lower bound must include the result")
	assert.Equal(t, id, page.Results[0].ID)
}

func TestListRecentRunsGroupsResultsByRun(t *testing.T) {
	tapi, pool, ctx := seedAPI(t)
	olderA := seedResult(t, tapi, seedOpts{
		sha:       "c1",
		ts:        day(1),
		data:      []float64{10},
		runID:     "run-a",
		runReason: "nightly",
		batchID:   "batch-a",
		name:      "bench-a",
	})
	newerA := seedResult(t, tapi, seedOpts{
		sha:       "c2",
		ts:        day(3),
		data:      []float64{20},
		runID:     "run-a",
		runReason: "nightly",
		batchID:   "batch-c",
		name:      "bench-b",
	})
	_ = olderA
	latestB := seedResult(t, tapi, seedOpts{
		sha:       "c3",
		ts:        day(2),
		data:      []float64{30},
		runID:     "run-b",
		runReason: "pull-request",
		batchID:   "batch-b",
		name:      "bench-c",
		machine:   "benchmark-host-a",
		repo:      "https://github.com/org/other",
	})
	authorLogin := "contributor-a"
	authorAvatar := "https://avatars.githubusercontent.com/u/12345?v=4"
	_, err := pool.Exec(ctx, `
		UPDATE commit
		SET message = $1, author_name = $2, author_login = $3, author_avatar = $4
		WHERE repository = $5 AND sha = $6
	`, "Improve vector kernels", "Contributor A", authorLogin, authorAvatar, defaultRepo, "c2")
	require.NoError(t, err)

	resp := tapi.Get("/api/runs/recent?page_size=10")
	require.Equal(t, http.StatusOK, resp.Code, "recent runs: %s", resp.Body.String())

	var page struct {
		Runs []struct {
			RunID         string   `json:"run_id"`
			RunReason     *string  `json:"run_reason"`
			ResultCount   int      `json:"result_count"`
			ErrorCount    int      `json:"error_count"`
			SeriesCount   int      `json:"series_count"`
			MachineNames  []string `json:"machine_names"`
			BatchCount    int      `json:"batch_count"`
			LatestBatchID *string  `json:"latest_batch_id"`
			LatestResult  string   `json:"latest_result_id"`
			Repository    string   `json:"repository"`
			CommitSHA     string   `json:"commit_sha"`
			Commit        struct {
				Hash         string  `json:"hash"`
				Repository   string  `json:"repository"`
				Message      string  `json:"message"`
				AuthorName   string  `json:"author_name"`
				AuthorLogin  *string `json:"author_login"`
				AuthorAvatar *string `json:"author_avatar"`
			} `json:"commit"`
			FirstResultAt string `json:"first_result_at"`
			LastResultAt  string `json:"last_result_at"`
		} `json:"runs"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
	require.Len(t, page.Runs, 2)
	var raw struct {
		Runs []map[string]any `json:"runs"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &raw))
	require.NotContains(t, raw.Runs[0], "batch_ids", "recent runs must not return an unbounded batch id list")

	assert.Equal(t, "run-a", page.Runs[0].RunID)
	assert.Equal(t, "nightly", *page.Runs[0].RunReason)
	assert.Equal(t, 2, page.Runs[0].ResultCount)
	assert.Equal(t, 0, page.Runs[0].ErrorCount)
	assert.Equal(t, 2, page.Runs[0].SeriesCount)
	assert.Equal(t, []string{"m1"}, page.Runs[0].MachineNames)
	assert.Equal(t, 2, page.Runs[0].BatchCount)
	assert.Equal(t, "batch-c", *page.Runs[0].LatestBatchID)
	assert.Equal(t, newerA, page.Runs[0].LatestResult)
	assert.Equal(t, defaultRepo, page.Runs[0].Repository)
	assert.Equal(t, "c2", page.Runs[0].CommitSHA)
	assert.Equal(t, day(1).Format(time.RFC3339), page.Runs[0].FirstResultAt)
	assert.Equal(t, day(3).Format(time.RFC3339), page.Runs[0].LastResultAt)

	assert.Equal(t, "run-b", page.Runs[1].RunID)
	assert.Equal(t, []string{"benchmark-host-a"}, page.Runs[1].MachineNames)
	assert.Equal(t, latestB, page.Runs[1].LatestResult)
	assert.Equal(t, "https://github.com/org/other", page.Runs[1].Repository)
	assert.Equal(t, "c2", page.Runs[0].Commit.Hash)
	assert.Equal(t, defaultRepo, page.Runs[0].Commit.Repository)
	assert.Equal(t, "Improve vector kernels", page.Runs[0].Commit.Message)
	assert.Equal(t, "Contributor A", page.Runs[0].Commit.AuthorName)
	if assert.NotNil(t, page.Runs[0].Commit.AuthorLogin) {
		assert.Equal(t, authorLogin, *page.Runs[0].Commit.AuthorLogin)
	}
	if assert.NotNil(t, page.Runs[0].Commit.AuthorAvatar) {
		assert.Equal(t, authorAvatar, *page.Runs[0].Commit.AuthorAvatar)
	}
}

func TestListRecentRunsKeepsTheLatestBatch(t *testing.T) {
	tapi, pool, ctx := seedAPI(t)
	var last string
	for i, batch := range []string{"batch-1", "batch-2", "batch-3"} {
		last = seedResult(t, tapi, seedOpts{sha: "c1", ts: day(i + 1), data: []float64{10}, runID: "run-a", batchID: batch})
	}
	dbtest.UpdateResultFixture(t, ctx, pool, `UPDATE benchmark_result SET batch_id = NULL WHERE id = $1`, last)

	resp := tapi.Get("/api/runs/recent")
	require.Equal(t, http.StatusOK, resp.Code, "recent runs: %s", resp.Body.String())

	var page service.RecentRunsPage
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
	require.Len(t, page.Runs, 1)
	assert.Equal(t, new("batch-2"), page.Runs[0].LatestBatchID)
}

func TestListRepositoriesMostRecentFirst(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	resp := tapi.Get("/api/repositories")
	require.Equal(t, http.StatusOK, resp.Code, "empty: %s", resp.Body.String())
	var empty service.RepositoryList
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &empty))
	assert.Empty(t, empty.Repositories)

	seedResult(t, tapi, seedOpts{sha: "c1", ts: day(2), data: []float64{10}, repo: "https://github.com/apache/arrow"})
	seedResult(t, tapi, seedOpts{sha: "c2", ts: day(1), data: []float64{20}, repo: "https://github.com/apache/arrow-go"})
	seedResult(t, tapi, seedOpts{sha: "c3", ts: day(3), data: []float64{30}, repo: "https://github.com/apache/arrow-go"})

	resp = tapi.Get("/api/repositories")
	require.Equal(t, http.StatusOK, resp.Code, "repositories: %s", resp.Body.String())
	var list service.RepositoryList
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &list))
	assert.Equal(t, []service.RepositoryItem{
		{Repository: "https://github.com/apache/arrow-go"},
		{Repository: "https://github.com/apache/arrow"},
	}, list.Repositories)
}

func TestListRepositoriesFollowsExistingResults(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	listed := func() []string {
		t.Helper()
		resp := tapi.Get("/api/repositories")
		require.Equal(t, http.StatusOK, resp.Code, "repositories: %s", resp.Body.String())
		var list service.RepositoryList
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &list))
		urls := make([]string, 0, len(list.Repositories))
		for _, item := range list.Repositories {
			urls = append(urls, item.Repository)
		}
		return urls
	}

	// A result submitted without a commit still names its repository.
	seedResult(t, tapi, seedOpts{ts: day(1), data: []float64{10}, repo: "https://github.com/apache/commitless"})
	only := seedResult(t, tapi, seedOpts{sha: "c1", ts: day(2), data: []float64{20}, repo: "https://github.com/apache/arrow"})
	assert.ElementsMatch(t, []string{"https://github.com/apache/arrow", "https://github.com/apache/commitless"}, listed())

	// Deleting a repository's last result removes it, though its commit row stays.
	resp := tapi.Delete("/api/benchmark-results/"+only, "Authorization: Bearer "+testToken)
	require.Equal(t, http.StatusNoContent, resp.Code, "delete: %s", resp.Body.String())
	assert.Equal(t, []string{"https://github.com/apache/commitless"}, listed())
}

func TestListRecentRunsShowsStoredAttentionVerdicts(t *testing.T) {
	tapi, pool, ctx := seedAPI(t)
	seedEarlierHistory(t, tapi, seedOpts{runID: "main-run"}, 10, 20, 30, 10, 20, 30, 20)
	seedResult(t, tapi, seedOpts{runID: "main-run", sha: "c1", ts: day(1), data: []float64{10}})
	seedResult(t, tapi, seedOpts{runID: "main-run", sha: "c2", ts: day(2), data: []float64{20}})
	seedResult(t, tapi, seedOpts{runID: "main-run", sha: "c3", ts: day(3), data: []float64{30}})
	seedResult(t, tapi, seedOpts{runID: "ci-run", runReason: "pull request", sha: "c4", ts: day(4), data: []float64{100}})

	_, err := pool.Exec(ctx, `UPDATE commit SET parent = $1, fork_point_sha = $2 WHERE repository = $3 AND sha = $4`,
		"c3", "c3", defaultRepo, "c4")
	require.NoError(t, err)

	type attentionPage struct {
		AttentionRuns int64 `json:"attention_runs"`
		Runs          []struct {
			RunID            string `json:"run_id"`
			AttentionChecked bool   `json:"attention_checked"`
			Attention        *struct {
				Status       string `json:"status"`
				StatusReason string `json:"status_reason"`
				ReportURL    string `json:"report_url"`
				Summary      struct {
					Compared        int `json:"compared"`
					Regressions     int `json:"regressions"`
					BenchmarkErrors int `json:"benchmark_errors"`
				} `json:"summary"`
			} `json:"attention"`
		} `json:"runs"`
	}
	get := func(path string) attentionPage {
		t.Helper()
		resp := tapi.Get(path)
		require.Equal(t, http.StatusOK, resp.Code, "%s: %s", path, resp.Body.String())
		var page attentionPage
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
		return page
	}

	page := get("/api/runs/recent?page_size=10")
	require.Len(t, page.Runs, 2)
	for _, run := range page.Runs {
		assert.False(t, run.AttentionChecked, "%s has no verdict before the worker runs", run.RunID)
		assert.Nil(t, run.Attention)
	}
	assert.Zero(t, page.AttentionRuns)

	verdicts := service.NewVerdicts(db.NewStore(pool), 0)
	for {
		claimed, err := verdicts.Process(ctx)
		require.NoError(t, err)
		if claimed == 0 {
			break
		}
	}

	page = get("/api/runs/recent?page_size=10")
	require.Len(t, page.Runs, 2)
	assert.Equal(t, int64(1), page.AttentionRuns)
	assert.Equal(t, "ci-run", page.Runs[0].RunID)
	assert.True(t, page.Runs[0].AttentionChecked)
	if assert.NotNil(t, page.Runs[0].Attention) {
		assert.Equal(t, "failure", page.Runs[0].Attention.Status)
		assert.Equal(t, "lookback regression detected", page.Runs[0].Attention.StatusReason)
		assert.Equal(t, 1, page.Runs[0].Attention.Summary.Compared)
		assert.Equal(t, 1, page.Runs[0].Attention.Summary.Regressions)
		assert.Equal(t, 0, page.Runs[0].Attention.Summary.BenchmarkErrors)
		u, err := url.Parse(page.Runs[0].Attention.ReportURL)
		require.NoError(t, err)
		assert.Equal(t, "/ci/report", u.Path)
		assert.Equal(t, "ci-run", u.Query().Get("run_ids"))
		assert.Equal(t, "fork_point", u.Query().Get("baseline"))
	}
	assert.Equal(t, "main-run", page.Runs[1].RunID)
	assert.True(t, page.Runs[1].AttentionChecked)
	assert.Nil(t, page.Runs[1].Attention, "default-branch runs are not actionable CI attention")

	filtered := get("/api/runs/recent?page_size=10&needs_attention=true")
	require.Len(t, filtered.Runs, 1)
	assert.Equal(t, "ci-run", filtered.Runs[0].RunID)
	assert.Equal(t, int64(1), filtered.AttentionRuns)

	other := get("/api/runs/recent?page_size=10&needs_attention=true&repository=" + url.QueryEscape("https://github.com/other/repo"))
	assert.Empty(t, other.Runs)
	assert.Zero(t, other.AttentionRuns)
}

func TestListRecentRunsSearchAndPagination(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	for _, run := range []struct {
		id, sha string
		day     int
	}{
		{"old-run", "abcdef123456", 1}, {"middle-run", "abcdef999999", 2}, {"new-run", "fedcba123456", 3},
	} {
		seedResult(t, tapi, seedOpts{sha: run.sha, ts: day(run.day), data: []float64{10}, runID: run.id})
	}
	for _, tc := range []struct {
		query, id string
		more      bool
	}{
		{"page_size=1", "new-run", true},
		{"page_size=1&offset=1", "middle-run", true},
		{"page_size=1&offset=2", "old-run", false},
		{"page_size=1&q=ABCDEF", "middle-run", true},
		{"page_size=1&q=abcdef&offset=1", "old-run", false},
		{"q=" + url.QueryEscape(defaultRepo+"/commit/abcdef123"), "old-run", false},
		{"q=" + url.QueryEscape("commit/abcdef123"), "old-run", false},
	} {
		t.Run(tc.query, func(t *testing.T) {
			resp := tapi.Get("/api/runs/recent?" + tc.query)
			require.Equal(t, http.StatusOK, resp.Code)
			var page struct {
				Runs    []service.RecentRunListItem `json:"runs"`
				HasMore bool                        `json:"has_more"`
			}
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
			require.Len(t, page.Runs, 1)
			assert.Equal(t, tc.id, page.Runs[0].RunID)
			assert.Equal(t, tc.more, page.HasMore)
		})
	}
	resp := tapi.Get("/api/runs/recent?q=abcdef&repository=" + url.QueryEscape("https://github.com/another/project"))
	require.Equal(t, http.StatusOK, resp.Code)
	var page service.RecentRunsPage
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
	assert.Empty(t, page.Runs)
}

func TestRecentRunSearchOrdersWholeRunsBeforePagination(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	seedResult(t, tapi, seedOpts{sha: "abcdef111111", ts: day(1), data: []float64{10}, runID: "updated-run"})
	seedResult(t, tapi, seedOpts{sha: "abcdef222222", ts: day(2), data: []float64{10}, runID: "other-run"})
	seedResult(t, tapi, seedOpts{sha: "999999111111", ts: day(3), data: []float64{10}, runID: "updated-run"})
	for offset, expected := range []string{"updated-run", "other-run"} {
		resp := tapi.Get(fmt.Sprintf("/api/runs/recent?q=abcdef&page_size=1&offset=%d", offset))
		require.Equal(t, http.StatusOK, resp.Code)
		var page service.RecentRunsPage
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
		require.Len(t, page.Runs, 1)
		assert.Equal(t, expected, page.Runs[0].RunID)
		if offset == 0 {
			assert.EqualValues(t, 2, page.Runs[0].ResultCount)
		}
	}
}

func TestRecentRunsPageAcrossTiesAndInterleavedRuns(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	otherRepo := "https://github.com/org/other"
	for _, result := range []struct {
		run, repo string
		day       int
	}{
		{"run-a", defaultRepo, 1},
		{"run-b", defaultRepo, 2},
		{"run-c", defaultRepo, 3},
		{"run-a", defaultRepo, 3},
		{"run-a", defaultRepo, 3},
		{"run-b", otherRepo, 4},
	} {
		seedResult(t, tapi, seedOpts{
			sha: fmt.Sprintf("commit-%d", result.day), ts: day(result.day),
			data: []float64{10}, runID: result.run, repo: result.repo,
		})
	}
	for _, tc := range []struct {
		query string
		ids   []string
		repos []string
		count int64
		more  bool
	}{
		{"page_size=2", []string{"run-b", "run-c"}, []string{otherRepo, defaultRepo}, 1, true},
		{"page_size=2&offset=2", []string{"run-a", "run-b"}, []string{defaultRepo, defaultRepo}, 3, false},
		{"page_size=2&offset=3", []string{"run-b"}, []string{defaultRepo}, 1, false},
		{"page_size=2&offset=4", []string{}, []string{}, 0, false},
		{"page_size=2&repository=" + url.QueryEscape(defaultRepo), []string{"run-c", "run-a"}, []string{defaultRepo, defaultRepo}, 1, true},
		{"page_size=2&offset=2&repository=" + url.QueryEscape(defaultRepo), []string{"run-b"}, []string{defaultRepo}, 1, false},
		{"repository=" + url.QueryEscape(otherRepo), []string{"run-b"}, []string{otherRepo}, 1, false},
		{"repository=" + url.QueryEscape("https://github.com/org/absent"), []string{}, []string{}, 0, false},
	} {
		t.Run(tc.query, func(t *testing.T) {
			resp := tapi.Get("/api/runs/recent?" + tc.query)
			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			var page service.RecentRunsPage
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
			ids := make([]string, 0, len(page.Runs))
			repos := make([]string, 0, len(page.Runs))
			for _, run := range page.Runs {
				ids = append(ids, run.RunID)
				repos = append(repos, run.Repository)
			}
			assert.Equal(t, tc.ids, ids)
			assert.Equal(t, tc.repos, repos)
			assert.Equal(t, tc.more, page.HasMore)
			if len(page.Runs) > 0 {
				assert.Equal(t, tc.count, page.Runs[0].ResultCount)
			}
		})
	}
}

func TestRecentRunSearchTreatsWildcardsAsLiteralText(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	seedResult(t, tapi, seedOpts{sha: "abcdef111111", ts: day(1), data: []float64{10}, runID: "literal-run"})
	for _, ref := range []string{"%", "_", "!"} {
		resp := tapi.Get("/api/runs/recent?q=" + url.QueryEscape(ref))
		require.Equal(t, http.StatusOK, resp.Code)
		var page service.RecentRunsPage
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
		assert.Empty(t, page.Runs, "search %q must not match arbitrary characters", ref)
	}
}

func TestRecentRunsDiscoverPastLargeRunsAndTimestampTies(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool).WithRecentRunBatchSize(4)
	ingester := service.NewIngester(store, commit.LocalProvider{})
	_, tapi := humatest.New(t)
	api.NewHandler(ingester, service.NewReader(store), auth.New(testToken, false, store, nil)).Register(tapi)
	api.NewReadHandler(service.NewReader(store)).Register(tapi)
	seed := seedResult(t, tapi, seedOpts{sha: "c3", ts: day(3), data: []float64{10}, runID: "run-z"})
	seedResult(t, tapi, seedOpts{sha: "c3", ts: day(3), data: []float64{10}, runID: "run-y"})
	seedResult(t, tapi, seedOpts{sha: "c2", ts: day(2), data: []float64{10}, runID: "run-z"})
	seedResult(t, tapi, seedOpts{sha: "c1", ts: day(1), data: []float64{10}, runID: "run-a"})
	// Each timestamp/run group spans several discovery batches. The older
	// run-z result must not displace run-a when discovery reaches it again.
	_, err := pool.Exec(ctx, `
		INSERT INTO benchmark_result (id, case_id, context_id, info_id, hardware_id,
			run_id, "timestamp", run_tags, commit_repo_url, history_fingerprint)
		SELECT 'bulk-' || n, br.case_id, br.context_id, br.info_id, br.hardware_id,
			CASE WHEN n <= 10 THEN 'run-z' ELSE 'run-y' END,
			br."timestamp", br.run_tags, br.commit_repo_url, br.history_fingerprint
		FROM benchmark_result br CROSS JOIN generate_series(1, 20) n
		WHERE br.id = $1`, seed)
	require.NoError(t, err)
	for _, repository := range []string{"", defaultRepo} {
		for offset, id := range []string{"run-z", "run-y", "run-a"} {
			resp := tapi.Get(fmt.Sprintf("/api/runs/recent?page_size=1&offset=%d&repository=%s", offset, url.QueryEscape(repository)))
			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			var page service.RecentRunsPage
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
			require.Len(t, page.Runs, 1)
			assert.Equal(t, id, page.Runs[0].RunID)
			assert.Equal(t, offset < 2, page.HasMore)
			assert.Equal(t, []int64{12, 11, 1}[offset], page.Runs[0].ResultCount)
		}
	}
}

package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/service"
)

func getTrends(t *testing.T, tapi humatest.TestAPI, query url.Values) service.Trends {
	t.Helper()
	query.Set("repository", defaultRepo)
	resp := tapi.Get("/api/trends?" + query.Encode())
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var trends service.Trends
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &trends))
	return trends
}

func TestTrendsPutsAGroupOfBenchmarksOnSharedCommits(t *testing.T) {
	tapi, pool, ctx := seedAPI(t)
	sha := func(i int) string { return "trend" + shaN(i) }
	seed := func(i int, name string, seconds float64, change func(*seedOpts)) string {
		opts := seedOpts{name: name, sha: sha(i), ts: day(i), data: []float64{seconds, seconds * 1.1}}
		if change != nil {
			change(&opts)
		}
		return seedResult(t, tapi, opts)
	}
	for i := range 12 {
		seed(i, "suite-q2", 3, nil)
		if i == 5 {
			continue // suite-q1 has no result here, so this commit can be the cause of its step
		}
		seconds := 2.0
		if i > 5 {
			seconds = 1.5
		}
		seed(i, "suite-q1", seconds, nil)
	}
	rerun := seed(3, "suite-q1", 2.01, func(o *seedOpts) { o.runID = "rerun" })
	seed(3, "suite-q1", 9, func(o *seedOpts) { o.runID = "slow" })
	seed(4, "suite-q1", 7, func(o *seedOpts) { o.machine = "m2" })
	seed(4, "other-suite-q1", 7, nil)

	_, err := pool.Exec(ctx, `UPDATE commit SET message = $1 WHERE sha = $2`, "Title\n\nMore about the change.", sha(0))
	require.NoError(t, err)

	got := getTrends(t, tapi, url.Values{"hardware": {"m1"}, "name": {"suite-*"}})
	require.Len(t, got.Commits, 12)
	assert.Equal(t, sha(0), got.Commits[0].Sha)
	assert.Equal(t, "Title", got.Commits[0].Title)
	assert.Equal(t, sha(11), got.Commits[11].Sha)
	assert.False(t, got.OlderCommits)
	require.Len(t, got.Series, 2)

	q1 := got.Series[0]
	assert.Equal(t, "suite-q1", q1.Name)
	require.NotNil(t, q1.LessIsBetter)
	assert.True(t, *q1.LessIsBetter)
	require.Len(t, q1.Points, 11, "one point for each commit with a result")
	assert.Equal(t, service.TrendPoint{Commit: 3, Value: 2.01, ResultID: rerun}, q1.Points[3], "the middle one of three runs")
	assert.Equal(t, 6, q1.Points[5].Commit)
	require.Len(t, q1.Steps, 1)
	step := q1.Steps[0]
	assert.Equal(t, 4, step.PreviousCommit)
	assert.Equal(t, 6, step.Commit)
	assert.InDelta(t, -25, step.ChangePercent, 1e-9)
	assert.Equal(t, "improved", step.Status)

	assert.Equal(t, "suite-q2", got.Series[1].Name)
	assert.Len(t, got.Series[1].Points, 12)
	assert.Empty(t, got.Series[1].Steps)

	newest := getTrends(t, tapi, url.Values{"hardware": {"m1"}, "name": {"suite-q1"}, "commits": {"4"}})
	assert.True(t, newest.OlderCommits)
	require.Len(t, newest.Commits, 4)
	assert.Equal(t, sha(8), newest.Commits[0].Sha)
	require.Len(t, newest.Series, 1, "a name without * matches only itself")
	assert.Equal(t, 0, newest.Series[0].Points[0].Commit)

	window := getTrends(t, tapi, url.Values{
		"hardware": {"m1"}, "name": {"*q2"},
		"since": {day(2).Format(time.RFC3339)}, "until": {day(4).Format(time.RFC3339)},
	})
	require.Len(t, window.Commits, 3)
	assert.Equal(t, sha(2), window.Commits[0].Sha)
	assert.Equal(t, sha(4), window.Commits[2].Sha)
	require.Len(t, window.Series, 1)
	assert.Equal(t, "suite-q2", window.Series[0].Name)
}

func TestTrendsCountsTheCommitsBehindAStep(t *testing.T) {
	tapi, pool, ctx := seedAPI(t)
	for i := range 12 {
		seconds := 2.0
		if i > 5 {
			seconds = 1.5
		}
		seedResult(t, tapi, seedOpts{name: "suite-q1", sha: shaN(i), ts: day(i), data: []float64{seconds}})
	}
	candidates := func() *int {
		t.Helper()
		got := getTrends(t, tapi, url.Values{"hardware": {"m1"}, "name": {"suite-*"}})
		require.Len(t, got.Series, 1)
		require.Len(t, got.Series[0].Steps, 1)
		step := got.Series[0].Steps[0]
		require.Equal(t, shaN(5), got.Commits[step.PreviousCommit].Sha)
		require.Equal(t, shaN(6), got.Commits[step.Commit].Sha)
		return step.Candidates
	}
	parent := func(sha, parent, repository string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO commit (id, sha, parent, repository, message, author_name)
VALUES ($1 || $3, $1, $2, $3, '', '') ON CONFLICT (sha, repository) DO UPDATE SET parent = excluded.parent`, sha, parent, repository)
		require.NoError(t, err)
	}

	parent(shaN(6), "", defaultRepo)
	assert.Nil(t, candidates(), "the parent is unknown")
	parent(shaN(6), "unmeasured-2", defaultRepo)
	parent("unmeasured-2", "unmeasured-1", defaultRepo)
	parent("unmeasured-1", shaN(5), "https://github.com/org/fork")
	assert.Nil(t, candidates(), "a commit in between is not stored for this repository")
	parent("unmeasured-1", shaN(5), defaultRepo)
	assert.Equal(t, new(3), candidates())
	parent(shaN(6), shaN(5), defaultRepo)
	assert.Equal(t, new(1), candidates())
}

func TestTrendsKeepsSeriesWithDifferentContextsApart(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	for i := range 12 {
		context := map[string]any{"compiler": "old"}
		seconds := 2.0
		if i >= 6 {
			context, seconds = map[string]any{"compiler": "new"}, 1.0
		}
		seedResult(t, tapi, seedOpts{name: "suite-q1", sha: shaN(i), ts: day(i), data: []float64{seconds}, context: context})
	}
	got := getTrends(t, tapi, url.Values{"hardware": {"m1"}, "name": {"suite-*"}})
	require.Len(t, got.Series, 2)
	assert.Equal(t, "old", got.Series[0].Context["compiler"])
	assert.Equal(t, "new", got.Series[1].Context["compiler"])
	assert.Empty(t, got.Series[0].Steps)
	assert.Empty(t, got.Series[1].Steps, "a new context is not a change of the benchmark")
}

func TestTrendsRegressionOfAThroughput(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	for i := range 12 {
		rate := 100.0
		if i >= 6 {
			rate = 80
		}
		seedResult(t, tapi, seedOpts{name: "suite-scan", sha: shaN(i), ts: day(i), data: []float64{rate}, unit: "B/s"})
	}
	got := getTrends(t, tapi, url.Values{"hardware": {"m1"}, "name": {"suite-scan"}})
	require.Len(t, got.Series, 1)
	require.Len(t, got.Series[0].Steps, 1)
	assert.Equal(t, "regressed", got.Series[0].Steps[0].Status)
	assert.InDelta(t, -20, got.Series[0].Steps[0].ChangePercent, 1e-9)
}

func TestTrendsReadsOnlyTheRequestedCommits(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	// The first result had another unit. It must not hide the newer ones.
	seedResult(t, tapi, seedOpts{name: "suite-q1", sha: shaN(0), ts: day(0), data: []float64{2}, unit: "s"})
	for i := 1; i < 5; i++ {
		seedResult(t, tapi, seedOpts{name: "suite-q1", sha: shaN(i), ts: day(i), data: []float64{2e9}, unit: "ns"})
	}
	newest := getTrends(t, tapi, url.Values{"hardware": {"m1"}, "name": {"suite-*"}, "commits": {"4"}})
	assert.True(t, newest.OlderCommits)
	require.Len(t, newest.Series, 1)
	require.NotNil(t, newest.Series[0].Unit)
	assert.Equal(t, "ns", *newest.Series[0].Unit)
	assert.Len(t, newest.Series[0].Points, 4)

	mixed := getTrends(t, tapi, url.Values{"hardware": {"m1"}, "name": {"suite-*"}})
	assert.False(t, mixed.OlderCommits)
	assert.Empty(t, mixed.Series, "values in two units do not compare")
}

func TestTrendsNameTakesEverythingButTheStarLiterally(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	names := []string{`suite\q1`, "suite_q1", "suite%q1", "suite.q1"}
	for i, name := range names {
		seedResult(t, tapi, seedOpts{name: name, sha: shaN(i), ts: day(i), data: []float64{1}, tags: map[string]any{}})
	}
	for _, name := range names {
		got := getTrends(t, tapi, url.Values{"hardware": {"m1"}, "name": {name}})
		require.Len(t, got.Series, 1, name)
		assert.Equal(t, name, got.Series[0].Name)
	}
}

func TestTrendsAnswersWithExtremeValues(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	for i := range 10 {
		seconds := 1e-300
		if i >= 5 {
			seconds = 1e10
		}
		seedResult(t, tapi, seedOpts{name: "suite-q1", sha: shaN(i), ts: day(i), data: []float64{seconds}})
	}
	got := getTrends(t, tapi, url.Values{"hardware": {"m1"}, "name": {"suite-*"}})
	require.Len(t, got.Series[0].Steps, 1)
	assert.Equal(t, "regressed", got.Series[0].Steps[0].Status)
}

func TestTrendsWithoutMatchesAndWithBadInput(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	empty := tapi.Get("/api/trends?hardware=m1&name=nothing&repository=" + url.QueryEscape(defaultRepo))
	require.Equal(t, http.StatusOK, empty.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(empty.Body.Bytes(), &body))
	assert.Equal(t, []any{}, body["commits"])
	assert.Equal(t, []any{}, body["series"])

	for _, query := range []string{
		"hardware=m1&name=suite-*",
		"repository=r&name=suite-*",
		"repository=r&hardware=m1",
		"repository=r&hardware=m1&name=suite-*&since=yesterday",
		"repository=r&hardware=m1&name=suite-*&commits=" + strconv.Itoa(1001),
	} {
		assert.Equal(t, http.StatusUnprocessableEntity, tapi.Get("/api/trends?"+query).Code, query)
	}
}

package api_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/api"
	"go.kenn.io/benchdb/internal/service"
	"go.kenn.io/benchdb/internal/stats"
)

func TestBenchmarkBrowseAndHistoryGroupFleetMachines(t *testing.T) {
	tapi, pool, ctx := seedAPI(t)
	firstID := seedResult(t, tapi, seedOpts{
		name: "fleet-bench", machine: "machine-a", sha: "commit-a",
		ts: day(0), data: []float64{1},
	})
	seedResult(t, tapi, seedOpts{
		name: "fleet-bench", machine: "machine-b", sha: "commit-b",
		ts: day(1), data: []float64{2},
	})

	detail := getResultDetail(t, tapi, firstID)
	require.NotEmpty(t, detail.BenchmarkID)
	drainVerdicts(t, ctx, pool)

	resp := tapi.Get("/api/benchmarks")
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var page api.BenchmarkPage
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
	require.Len(t, page.Benchmarks, 1, "one logical benchmark, not one row per machine")
	benchmark := page.Benchmarks[0]
	assert.Equal(t, detail.BenchmarkID, benchmark.BenchmarkID)
	assert.Equal(t, []string{"machine-a", "machine-b"}, benchmark.MachineNames)
	assert.Equal(t, int64(2), benchmark.PointCount)
	require.Len(t, benchmark.PreviewTracks, 2)
	assert.Equal(t, "machine-a", benchmark.PreviewTracks[0].MachineName)
	assert.Equal(t, []service.BenchmarkPreviewPoint{{CommitTimestamp: day(0), ResultID: firstID, Value: 1, Unit: new("s")}},
		benchmark.PreviewTracks[0].Points)
	assert.Equal(t, "machine-b", benchmark.PreviewTracks[1].MachineName)

	resp = tapi.Get("/api/benchmarks/" + detail.BenchmarkID)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var history service.BenchmarkHistory
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &history))
	require.Len(t, history.Tracks, 2)
	assert.Equal(t, "machine-a", history.Tracks[0].MachineName)
	assert.Equal(t, "machine-b", history.Tracks[1].MachineName)
	require.Len(t, history.Tracks[0].Segments, 1)
	require.Len(t, history.Tracks[1].Segments, 1)
	assert.NotEqual(t,
		history.Tracks[0].Segments[0].HistoryFingerprint,
		history.Tracks[1].Segments[0].HistoryFingerprint,
		"machine-specific fingerprints remain separate statistical segments",
	)
}

func TestBenchmarkHistoryOrdersMachineSegmentsByNewestSample(t *testing.T) {
	tapi, pool, ctx := seedAPI(t)
	firstID := seedResult(t, tapi, seedOpts{
		sha: "commit-a", ts: day(0), data: []float64{1}, context: map[string]any{"epoch": "a"},
	})
	secondID := seedResult(t, tapi, seedOpts{
		sha: "commit-b", ts: day(1), data: []float64{2}, context: map[string]any{"epoch": "b"},
	})
	firstFP := fpForResult(t, tapi, firstID)
	secondFP := fpForResult(t, tapi, secondID)
	olderID, newerID := firstID, secondID
	newerEpoch := "b"
	if firstFP < secondFP {
		olderID, newerID = secondID, firstID
		newerEpoch = "a"
	}
	_, err := pool.Exec(ctx, `
		UPDATE commit c
		SET "timestamp" = updates.ts
		FROM (
			SELECT commit_id, $2::timestamp AS ts FROM benchmark_result WHERE id = $1
			UNION ALL
			SELECT commit_id, $4::timestamp AS ts FROM benchmark_result WHERE id = $3
		) updates
		WHERE c.id = updates.commit_id
	`, olderID, day(0), newerID, day(2))
	require.NoError(t, err)

	detail := getResultDetail(t, tapi, firstID)
	resp := tapi.Get("/api/benchmarks/" + detail.BenchmarkID)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var history service.BenchmarkHistory
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &history))
	require.Len(t, history.Tracks, 1)
	require.Len(t, history.Tracks[0].Segments, 2)
	assert.Equal(t, newerEpoch, history.Tracks[0].Segments[1].Context["epoch"])
}

func TestBenchmarkStatusFollowsMachineCurrentContext(t *testing.T) {
	tapi, pool, ctx := seedAPI(t)
	// The benchmark got about 2x faster when its context changed. The old
	// context ends on a slow spike that is a regression within its own history.
	preDrop := []float64{0.000269, 0.000274, 0.000271, 0.000275, 0.000276, 0.000266, 0.000265,
		0.0003077}
	postDrop := []float64{0.000141, 0.000118, 0.000133, 0.000126, 0.000138, 0.000121,
		0.000125096, 0.000123903, 0.000131488, 0.000119475, 0.00012778, 0.000130395}
	var firstID string
	for i, v := range preDrop {
		id := seedResult(t, tapi, seedOpts{
			sha: fmt.Sprintf("old-%d", i), ts: day(i), data: []float64{v},
			context: map[string]any{"build": "old"},
		})
		if firstID == "" {
			firstID = id
		}
	}
	for i, v := range postDrop {
		seedResult(t, tapi, seedOpts{
			sha: fmt.Sprintf("new-%d", i), ts: day(len(preDrop) + i), data: []float64{v},
			context: map[string]any{"build": "new"},
		})
	}
	drainVerdicts(t, ctx, pool)

	resp := tapi.Get("/api/benchmarks")
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var page api.BenchmarkPage
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
	require.Len(t, page.Benchmarks, 1)
	assert.Equal(t, "stable", page.Benchmarks[0].Status,
		"the superseded context's last point is not the benchmark's current state")

	detail := getResultDetail(t, tapi, firstID)
	resp = tapi.Get("/api/benchmarks/" + detail.BenchmarkID)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var history service.BenchmarkHistory
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &history))
	require.Len(t, history.Tracks, 1)
	require.Len(t, history.Tracks[0].Segments, 2)
	require.Len(t, page.Benchmarks[0].PreviewTracks, 1)
	require.NotNil(t, page.Benchmarks[0].PreviewTracks[0].HistoryFingerprint)
	assert.Equal(t, history.Tracks[0].Segments[1].HistoryFingerprint, *page.Benchmarks[0].PreviewTracks[0].HistoryFingerprint,
		"the list names the current context's series, which sets the status")
	samples := history.Tracks[0].Segments[1].Samples
	require.Len(t, samples, len(postDrop))
	latest := samples[len(samples)-1].ZScoreStats
	require.NotNil(t, latest)
	require.NotNil(t, latest.Residual)
	require.NotNil(t, latest.RollingStddev)
	assert.Less(t, math.Abs(*latest.Residual / *latest.RollingStddev), stats.ZScoreThresholdDefault,
		"the trend page scores the latest point inside the threshold band")
}

func TestBenchmarkListPagesRegressionsFirstWithStatusCounts(t *testing.T) {
	tapi, pool, ctx := seedAPI(t)
	// Twelve in-band results give the history a status needs; the regression
	// holds for the two latest results.
	history := []float64{1.00, 1.01, 0.99, 1.00, 1.02, 0.98, 1.01, 0.99, 1.00, 1.01, 0.99, 1.00}
	series := map[string][]float64{
		"a-steady":     append(slices.Clone(history), 1.005),
		"b-single":     {1},
		"z-regressing": append(slices.Clone(history), 1.20, 1.20),
	}
	for name, values := range series {
		for i, value := range values {
			seedResult(t, tapi, seedOpts{
				name: name, sha: fmt.Sprintf("%s-%d", name, i), ts: day(i), data: []float64{value},
			})
		}
	}
	drainVerdicts(t, ctx, pool)

	getPage := func(path string) api.BenchmarkPage {
		t.Helper()
		resp := tapi.Get(path)
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		var page api.BenchmarkPage
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
		return page
	}
	var names []string
	path := "/api/benchmarks?page_size=1"
	for {
		page := getPage(path)
		require.Len(t, page.Benchmarks, 1)
		names = append(names, page.Benchmarks[0].Name)
		assert.Equal(t, service.BenchmarkStatusCounts{Regressed: 1, Stable: 1, Insufficient: 1}, page.StatusCounts)
		if page.NextPageCursor == nil {
			break
		}
		path = "/api/benchmarks?page_size=1&cursor=" + url.QueryEscape(*page.NextPageCursor)
	}
	assert.Equal(t, []string{"z-regressing", "a-steady", "b-single"}, names,
		"regressions lead, then stable, then insufficient, and the last page offers no further page")

	insufficient := getPage("/api/benchmarks?status=insufficient")
	require.Len(t, insufficient.Benchmarks, 1)
	assert.Equal(t, "b-single", insufficient.Benchmarks[0].Name)
	assert.Equal(t, service.BenchmarkStatusCounts{Regressed: 1, Stable: 1, Insufficient: 1}, insufficient.StatusCounts)
	assert.False(t, insufficient.StatusesPending)

	unknownStatus := base64.StdEncoding.EncodeToString([]byte("broken|id|name"))
	for _, bad := range []string{"status=bogus", "cursor=not-base64!", "cursor=" + url.QueryEscape(unknownStatus)} {
		resp := tapi.Get("/api/benchmarks?" + bad)
		assert.Equal(t, http.StatusUnprocessableEntity, resp.Code, "%s: %s", bad, resp.Body.String())
	}
}

func TestListMachinesOffersEveryMachineWithBenchmarkHistory(t *testing.T) {
	tapi, pool, ctx := seedAPI(t)
	const other = "https://github.com/org/other"
	seedResult(t, tapi, seedOpts{name: "a", machine: "m7", sha: "c1", ts: day(0), data: []float64{1}})
	seedResult(t, tapi, seedOpts{name: "b", machine: "m5", sha: "c2", ts: day(1), data: []float64{1}})
	seedResult(t, tapi, seedOpts{name: "c", machine: "arm-1", sha: "c3", ts: day(2), data: []float64{1}, repo: other})
	drainVerdicts(t, ctx, pool)

	machines := func(query string) []string {
		t.Helper()
		resp := tapi.Get("/api/machines" + query)
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		var list service.MachineList
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &list))
		return list.Machines
	}

	assert.Equal(t, []string{"arm-1", "m5", "m7"}, machines(""), "every machine, by name")
	assert.Equal(t, []string{"arm-1"}, machines("?repository="+url.QueryEscape(other)))
	assert.Equal(t, []string{}, machines("?repository="+url.QueryEscape("https://github.com/org/none")))
}

func TestBenchmarkTrackHistory(t *testing.T) {
	h, pool, ctx := seedAPI(t)
	var ids []string
	// Together with the tied result and hardware upgrade, 21 eligible
	// points put the oldest result just beyond the 20-point preview.
	for i := range 19 {
		unit := "s"
		if i > 1 {
			unit = "B/s"
		}
		ids = append(ids, seedResult(t, h, seedOpts{sha: fmt.Sprint(i), ts: day(i), runID: fmt.Sprintf("run/%d", i), unit: unit, data: []float64{float64(i)}}))
	}
	tied := seedResult(t, h, seedOpts{sha: "same", ts: day(1), data: []float64{3}, context: map[string]any{"compiler": "clang"}})
	seedResult(t, h, seedOpts{sha: "excluded", ts: day(1), data: []float64{4}, changeAnnotations: map[string]any{"exclude_from_history": true}})
	seedResult(t, h, seedOpts{sha: "repo", ts: day(1), repo: "https://github.com/demo/other", data: []float64{4}})
	body := validBody()
	body["machine_info"].(map[string]any)["name"] = ""
	body["machine_info"].(map[string]any)["cpu_core_count"] = 12
	body["timestamp"] = "2026-01-01T00:00:00Z"
	resp := h.Post("/api/results", "Authorization: Bearer "+testToken, body)
	require.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())
	// Same name and context as the original machine, different hardware.
	body["machine_info"].(map[string]any)["name"] = "m1"
	body["github"] = map[string]string{"commit": "upgrade", "repository": defaultRepo}
	body["timestamp"] = "2026-01-03T00:00:00.000123Z"
	body["stats"] = map[string]any{"data": []float64{7}, "unit": "B/s"}
	resp = h.Post("/api/results", "Authorization: Bearer "+testToken, body)
	require.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())
	var upgrade struct {
		ID string `json:"id"`
	}
	decode(t, resp.Body.Bytes(), &upgrade)
	drainVerdicts(t, ctx, pool)
	get := func(path string, out any) {
		t.Helper()
		resp := h.Get(path)
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		decode(t, resp.Body.Bytes(), out)
	}
	const tracks = "/api/benchmark-tracks?page_size=1&repository=" + defaultRepo
	var a, b api.TracksOutput
	get(tracks, &a.Body)
	require.Len(t, a.Body.Tracks, 1)
	assert.Empty(t, a.Body.Tracks[0].Machine)
	require.NotNil(t, a.Body.NextPageCursor)
	get(tracks+"&cursor="+*a.Body.NextPageCursor, &b.Body)
	require.Len(t, b.Body.Tracks, 1)
	assert.Equal(t, "m1", b.Body.Tracks[0].Machine)
	assert.Nil(t, b.Body.NextPageCursor)

	// An older consumer must reject a different track format, including
	// when the same token is passed back as a paging cursor.
	raw, err := base64.RawURLEncoding.DecodeString(*a.Body.NextPageCursor)
	require.NoError(t, err)
	raw[0] = '9'
	future := base64.RawURLEncoding.EncodeToString(raw)
	assert.Equal(t, http.StatusUnprocessableEntity, h.Get(tracks+"&cursor="+future).Code)
	const path = "/api/benchmark-points?track="
	const window = "&since=2025-12-31T19:00:00-05:00&until=2026-01-02T00:00:00Z"
	assert.Equal(t, http.StatusUnprocessableEntity, h.Get(path+future+window).Code)
	unnamed := path + a.Body.Tracks[0].Track + window
	named := path + b.Body.Tracks[0].Track
	var empty, units api.TrackHistoryOutput
	get(unnamed+"&unit=s", &empty.Body)
	require.Len(t, empty.Body.Points, 1)
	get(named+window+"&repository="+defaultRepo, &units.Body)
	assert.Equal(t, []string{"s"}, units.Body.Units)
	assert.Empty(t, units.Body.Points)
	// Grafana can retain the old track if discovery fails after a repository switch.
	for _, unit := range []string{"", "&unit=s"} {
		var stale api.TrackHistoryOutput
		get(named+window+"&repository=https://github.com/demo/other"+unit, &stale.Body)
		assert.Empty(t, stale.Body.Units)
		assert.Empty(t, stale.Body.Points)
		assert.Nil(t, stale.Body.NextPageCursor)
	}
	hardware := named + "&since=2026-01-02T00:00:00Z&until=2026-01-03T00:00:01Z&unit=B%2Fs&page_size=1"
	var first, second api.TrackHistoryOutput
	get(hardware, &first.Body)
	require.Len(t, first.Body.Points, 1)
	require.NotNil(t, first.Body.NextPageCursor)
	get(hardware+"&cursor="+*first.Body.NextPageCursor, &second.Body)
	require.Len(t, second.Body.Points, 1)
	assert.Nil(t, second.Body.NextPageCursor)
	assert.Equal(t, upgrade.ID, first.Body.Points[0].ResultID)
	assert.Equal(t, ids[2], second.Body.Points[0].ResultID)
	assert.NotEqual(t, first.Body.Points[0].HistoryFingerprint, second.Body.Points[0].HistoryFingerprint)

	raw, err = base64.RawURLEncoding.DecodeString(*first.Body.NextPageCursor)
	require.NoError(t, err)
	for _, field := range []string{"version", "future_filter", "unversioned"} {
		var fields map[string]any
		decode(t, raw, &fields)
		if field == "unversioned" {
			delete(fields, "version")
		} else {
			fields[field] = 99
		}
		changed, err := json.Marshal(fields)
		require.NoError(t, err)
		assert.Equal(t, http.StatusUnprocessableEntity, h.Get(hardware+"&cursor="+base64.RawURLEncoding.EncodeToString(changed)).Code, field)
	}

	// Keep both tied points, but exclude midnight even one nanosecond later.
	const afterMidnight = "&since=2025-12-31T19:00:00.000000001-05:00"
	exact := named + afterMidnight + "&until=2026-01-02T00:00:00Z&unit=s&page_size=1"
	var left, right api.TrackHistoryOutput
	get(exact, &left.Body)
	require.NotNil(t, left.Body.NextPageCursor)
	continuation := exact + "&cursor=" + *left.Body.NextPageCursor
	get(continuation, &right.Body)
	// The same storage window with different nanoseconds is a new filter.
	moved := strings.Replace(continuation, ".000000001-05:00", ".000000002-05:00", 1)
	assert.Equal(t, http.StatusUnprocessableEntity, h.Get(moved).Code)
	require.Len(t, right.Body.Points, 1)
	assert.Equal(t, min(tied, ids[1]), right.Body.Points[0].ResultID)
	assert.Nil(t, right.Body.NextPageCursor)
	for _, end := range []string{"2026-01-01T00:00:00.000000999Z", "2026-01-01T23:59:59.999999999Z"} {
		for _, unit := range []string{"", "&unit=s"} {
			var none api.TrackHistoryOutput
			get(named+afterMidnight+"&until="+end+unit, &none.Body)
			assert.Empty(t, none.Body.Points)
			assert.Empty(t, none.Body.Units)
			assert.Nil(t, none.Body.NextPageCursor)
		}
	}

	type point struct {
		service.TrackPoint
		Value *float64 `json:"value"`
	}
	var got []point
	query := named + window + "&repository=" + defaultRepo + "&unit=s&page_size=1"
	u := query
	for i := range 3 {
		var page struct {
			Points         []point `json:"points"`
			NextPageCursor *string `json:"next_page_cursor"`
		}
		get(u, &page)
		require.Len(t, page.Points, 1)
		got = append(got, page.Points...)
		if i == 2 {
			assert.Nil(t, page.NextPageCursor)
			break
		}
		require.NotNil(t, page.NextPageCursor)
		u = query + "&cursor=" + *page.NextPageCursor
	}
	require.Len(t, got, 3)
	assert.Equal(t, []string{max(tied, ids[1]), min(tied, ids[1]), ids[0]}, []string{got[0].ResultID, got[1].ResultID, got[2].ResultID})
	assert.NotEqual(t, got[0].HistoryFingerprint, got[1].HistoryFingerprint)
	assert.Equal(t, "run/0", got[2].RunID)
	values := map[string]float64{ids[0]: 0, ids[1]: 1, tied: 3}
	for _, p := range got {
		require.NotNil(t, p.Value, p.ResultID)
		assert.InDelta(t, values[p.ResultID], *p.Value, 0, p.ResultID)
	}
	for _, invalid := range []string{
		tracks + "&cursor=bad",
		named,
		named + "&since=2026-02-01T00:00:00Z&until=2026-01-01T00:00:00Z",
		named + "&since=2026-01-01T00:00:00Z&until=2026-02-01T00:00:01Z",
		named + window + "&page_size=101",
		query + "&cursor=bad",
		strings.Replace(u, named, path+a.Body.Tracks[0].Track, 1),
		strings.Replace(u, "&repository="+defaultRepo, "", 1),
		strings.Replace(u, "&unit=s", "&unit=B%2Fs", 1),
		strings.Replace(u, "&until=2026-01-02", "&until=2026-01-03", 1),
	} {
		assert.Equal(t, http.StatusUnprocessableEntity, h.Get(invalid).Code, invalid)
	}
}

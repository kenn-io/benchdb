package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/service"
)

func getTable(t *testing.T, tapi humatest.TestAPI, query url.Values) service.Table {
	t.Helper()
	query.Set("repository", defaultRepo)
	resp := tapi.Get("/api/table?" + query.Encode())
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var table service.Table
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &table))
	return table
}

// labels returns what the rows or columns are called.
func labels(headers ...service.TableHeader) []string {
	out := make([]string, len(headers))
	for i, header := range headers {
		out[i] = header.Label
	}
	return out
}

func rowLabels(part service.TablePart) []string {
	headers := make([]service.TableHeader, len(part.Rows))
	for i, row := range part.Rows {
		headers[i] = row.TableHeader
	}
	return labels(headers...)
}

func TestTableComparesVersionsOnEachMachine(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	seed := func(day_ int, version, machine, name string, seconds float64, change func(*seedOpts)) string {
		opts := seedOpts{
			name: name, sha: "release" + shaN(day_), ts: day(day_), data: []float64{seconds * 1.2, seconds},
			machine: machine, runID: strings.Join([]string{version, machine, shaN(day_)}, "-"), runTags: map[string]string{"version": version},
		}
		if change != nil {
			change(&opts)
		}
		return seedResult(t, tapi, opts)
	}
	seed(1, "0.9.0", "large", "total", 10, nil)
	middle := seed(2, "0.10.0", "large", "total", 8, nil)
	seed(3, "0.11.0", "large", "total", 8.1, nil)
	seed(1, "0.9.0", "small", "total", 40, nil)
	// small has no 0.10.0, so its change counts from the version before that.
	seed(3, "0.11.0", "small", "total", 50, nil)
	seed(3, "0.11.0", "new", "total", 5, nil)
	// This machine got another compiler, so its two results do not compare.
	seed(1, "0.9.0", "rebuilt", "total", 9, nil)
	seed(3, "0.11.0", "rebuilt", "total", 3, func(o *seedOpts) { o.context = map[string]any{"compiler": "new"} })
	// Neither a newer result without a version nor another benchmark gets in.
	seedResult(t, tapi, seedOpts{name: "total", sha: "nightly", ts: day(9), data: []float64{1}, machine: "large", runID: "nightly"})
	seed(3, "0.11.0", "large", "startup", 1, nil)

	table := getTable(t, tapi, url.Values{
		"name": {"total"}, "rows": {"machine"}, "columns": {"run_tags.version"}, "hardware": {"small", "large", "new", "rebuilt"},
	})
	require.Len(t, table.Parts, 1)
	part := table.Parts[0]
	assert.Contains(t, part.Benchmark, "total")
	assert.Empty(t, part.Machine)
	assert.Equal(t, []string{"0.9.0", "0.10.0", "0.11.0"}, labels(part.Columns...), "in the order of their commits")
	assert.Equal(t, []string{"small", "large", "new", "rebuilt"}, rowLabels(part), "in the order of the request")
	require.NotNil(t, part.Columns[1].Commit)
	assert.Equal(t, "release"+shaN(2), table.Commits[*part.Columns[1].Commit].Sha)

	small, large, fresh, rebuilt := part.Rows[0].Cells, part.Rows[1].Cells, part.Rows[2].Cells, part.Rows[3].Cells
	require.Len(t, large, 3)
	assert.Equal(t, middle, large[1].ResultID)
	assert.InDelta(t, 8, large[1].Value, 1e-9)
	assert.InDelta(t, -20, *large[1].ChangePercent, 1e-9)
	assert.Equal(t, []string{"none", "improved", "unchanged"}, []string{large[0].Status, large[1].Status, large[2].Status})
	assert.Equal(t, []bool{false, true, false}, []bool{large[0].Best, large[1].Best, large[2].Best})
	assert.InDelta(t, 25, *large[0].FromBestPercent, 1e-9)

	require.Len(t, small, 2, "a missing result is a missing cell")
	assert.Equal(t, 2, small[1].Column)
	assert.Equal(t, 0, *small[1].Previous)
	assert.InDelta(t, 25, *small[1].ChangePercent, 1e-9)
	assert.Equal(t, "regressed", small[1].Status)

	require.Len(t, fresh, 1)
	assert.Equal(t, "none", fresh[0].Status)
	assert.False(t, fresh[0].Best, "one result is not the best of anything")

	require.Len(t, rebuilt, 2)
	assert.Equal(t, "setup_changed", rebuilt[1].Status)
	assert.Nil(t, rebuilt[1].ChangePercent)
	assert.Nil(t, rebuilt[1].FromBestPercent)
}

func TestTableGivesWhatRowsAndColumnsLeaveOpenAPartOfItsOwn(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	for d := 1; d <= 12; d++ {
		for _, machine := range []string{"m1", "m2"} {
			for _, codec := range []string{"zstd", "gzip"} {
				value := float64(100 + d)
				if codec == "gzip" {
					value *= 2
				}
				seedResult(t, tapi, seedOpts{
					name: "read", tags: map[string]any{"codec": codec, "rows": 10 * d % 20}, machine: machine,
					sha: "commit" + shaN(d), ts: day(d), data: []float64{value}, runID: machine + codec + shaN(d),
				})
			}
		}
	}

	table := getTable(t, tapi, url.Values{"name": {"read"}, "rows": {"tags.codec"}, "columns": {"machine"}})
	require.Len(t, table.Parts, 2, "one for each value of the other tag")
	assert.Equal(t, []string{"read rows=0", "read rows=10"}, []string{table.Parts[0].Benchmark, table.Parts[1].Benchmark})
	assert.Equal(t, []string{"gzip", "zstd"}, rowLabels(table.Parts[0]))
	cell := table.Parts[0].Rows[1].Cells[0]
	assert.InDelta(t, 112, cell.Value, 1e-9, "the newest result")
	assert.Equal(t, "none", cell.Status, "machines have no order in time")
	assert.True(t, cell.Best && table.Parts[0].Rows[1].Cells[1].Best, "both are the best")

	table = getTable(t, tapi, url.Values{"name": {"read"}, "rows": {"benchmark"}, "columns": {"commit"}, "hardware": {"m2"}, "commits": {"4"}})
	require.Len(t, table.Parts, 1)
	assert.True(t, table.OlderCommits)
	assert.Equal(t, "m2", table.Parts[0].Machine)
	assert.Equal(t, []string{"read codec=gzip rows=0", "read codec=gzip rows=10", "read codec=zstd rows=0", "read codec=zstd rows=10"}, rowLabels(table.Parts[0]))
	require.Len(t, table.Parts[0].Columns, 4)

	table = getTable(t, tapi, url.Values{"name": {"read"}, "rows": {"machine"}, "columns": {"benchmark"}, "hardware": {"m1"}})
	for _, cell := range table.Parts[0].Rows[0].Cells {
		assert.False(t, cell.Best, "different benchmarks do not compete")
		assert.Nil(t, cell.FromBestPercent)
	}

	assert.Empty(t, getTable(t, tapi, url.Values{"name": {"nothing"}, "rows": {"machine"}, "columns": {"benchmark"}}).Parts)
}

func TestTableOfHigherIsBetterTurnsAround(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	for d, rate := range []float64{100, 120, 90} {
		seedResult(t, tapi, seedOpts{name: "rate", unit: "i/s", sha: "rate" + shaN(d), ts: day(d), data: []float64{rate}, runID: "r" + shaN(d)})
	}
	table := getTable(t, tapi, url.Values{"name": {"rate"}, "rows": {"benchmark"}, "columns": {"commit"}})
	cells := table.Parts[0].Rows[0].Cells
	assert.Equal(t, []string{"none", "improved", "regressed"}, []string{cells[0].Status, cells[1].Status, cells[2].Status})
	assert.True(t, cells[1].Best)
	assert.InDelta(t, -25, *cells[2].FromBestPercent, 1e-9)
}

func TestTableRefusesWhatItCannotLayOut(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	for query, want := range map[string]string{
		"rows=machine&columns=machine":                    "are both",
		"rows=machine&columns=version":                    "columns must be benchmark, machine, commit, tags.NAME, or run_tags.NAME",
		"rows=run_tags.&columns=machine":                  "rows must be",
		"rows=commit&columns=run_tags.version":            "cannot both be commits or run tags",
		"rows=machine&columns=commit&since=yesterday":     "since",
		"rows=machine&columns=commit&commits=1001":        "commits",
		"rows=machine&columns=benchmark&hardware=m&name=": "",
	} {
		resp := tapi.Get("/api/table?repository=" + url.QueryEscape(defaultRepo) + "&name=x&" + query)
		if want == "" {
			assert.Equal(t, http.StatusOK, resp.Code, query)
			continue
		}
		assert.GreaterOrEqual(t, resp.Code, 400, query)
		assert.Less(t, resp.Code, 500, query)
		assert.Contains(t, resp.Body.String(), want, query)
	}
}

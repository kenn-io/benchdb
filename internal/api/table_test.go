package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/service"
)

func getTable(t *testing.T, tapi humatest.TestAPI, query url.Values) service.Table {
	t.Helper()
	if !query.Has("repository") {
		query.Set("repository", defaultRepo)
	}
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
	seed(3, "0.9.1", "large", "total", 8.1, nil)
	seed(1, "0.9.0", "small", "total", 40, nil)
	// small has no 0.10.0, so its change counts from the version before that.
	seed(3, "0.9.1", "small", "total", 50, nil)
	seed(3, "0.9.1", "new", "total", 5, nil)
	// This machine got another compiler, so its two results do not compare.
	seed(1, "0.9.0", "rebuilt", "total", 9, nil)
	seed(3, "0.9.1", "rebuilt", "total", 3, func(o *seedOpts) { o.context = map[string]any{"compiler": "new"} })
	// Neither a newer result without a version nor another benchmark gets in.
	seedResult(t, tapi, seedOpts{name: "total", sha: "nightly", ts: day(9), data: []float64{1}, machine: "large", runID: "nightly"})
	seed(3, "0.9.1", "large", "startup", 1, nil)

	table := getTable(t, tapi, url.Values{
		"name": {"total"}, "rows": {"machine"}, "columns": {"run_tags.version"}, "hardware": {"small", "large", "new", "rebuilt"},
	})
	require.Len(t, table.Parts, 1)
	part := table.Parts[0]
	assert.Contains(t, part.Benchmark, "total")
	assert.Empty(t, part.Machine)
	assert.Equal(t, []string{"0.9.0", "0.10.0", "0.9.1"}, labels(part.Columns...), "in the order of their commits: 0.9.1 came after 0.10.0")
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

func TestTableKeepsTheNewestVersionsAndTheRowsInThem(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	seed := func(machine string, version int) {
		seedResult(t, tapi, seedOpts{
			name: "total", machine: machine, sha: "release" + strconv.Itoa(version), ts: day(1).AddDate(0, 0, version), data: []float64{1},
			runID: machine + strconv.Itoa(version), runTags: map[string]string{"version": strconv.Itoa(version)},
		})
	}
	for version := range 51 {
		seed("current", version)
	}
	seed("retired", 0)
	seed("occasional", 1)
	table := getTable(t, tapi, url.Values{"name": {"total"}, "rows": {"machine"}, "columns": {"run_tags.version"}})
	require.Len(t, table.Parts, 1)
	columns := labels(table.Parts[0].Columns...)
	assert.Len(t, columns, 50)
	assert.Equal(t, []string{"1", "50"}, []string{columns[0], columns[49]})
	assert.Equal(t, []string{"current", "occasional"}, rowLabels(table.Parts[0]))
	assert.True(t, table.OlderCommits, "the reader learns that a version is missing")
}

func TestTableTakesTheSetupThatMeasuredACommitLast(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	compiler := func(name string) map[string]any { return map[string]any{"compiler": name} }
	// Commit 1 is measured with three compilers. Whichever series sorts first, the last run counts.
	for i, name := range []string{"gcc-13", "gcc-15", "gcc-14"} {
		seedResult(t, tapi, seedOpts{
			name: "total", sha: "again", ts: day(1).Add(time.Duration(i) * time.Hour), data: []float64{float64(10 + i)}, context: compiler(name), runID: name,
		})
	}
	seedResult(t, tapi, seedOpts{name: "total", sha: "later", ts: day(2), data: []float64{6}, context: compiler("gcc-14"), runID: "later"})
	table := getTable(t, tapi, url.Values{"name": {"total"}, "rows": {"machine"}, "columns": {"commit"}})
	cells := table.Parts[0].Rows[0].Cells
	assert.InDelta(t, 12, cells[0].Value, 1e-9)
	assert.InDelta(t, -50, *cells[1].ChangePercent, 1e-9, "the same compiler, so the two compare")
}

func TestTableComparesMachinesAsTheyAre(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	for machine, compiler := range map[string]string{"arm": "clang", "x86": "gcc"} {
		seedResult(t, tapi, seedOpts{
			name: "read", machine: machine, sha: "same", ts: day(1), data: []float64{float64(len(compiler))},
			context: map[string]any{"compiler": compiler}, runID: machine,
		})
	}
	cells := getTable(t, tapi, url.Values{"name": {"read"}, "rows": {"benchmark"}, "columns": {"machine"}}).Parts[0].Rows[0].Cells
	assert.InDelta(t, 100.0*2/3, *cells[0].FromBestPercent, 1e-9, "each with its own compiler")
	assert.True(t, cells[1].Best)
}

func TestTableComparesTagsWhereNothingElseDiffers(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	for i, one := range []struct {
		codec, sha, compiler string
		cores                int
		seconds              float64
	}{
		{"none", "older", "gcc-13", 8, 0.1},
		{"lz4", "newer", "gcc-15", 4, 0.2},    // The machine had fewer cores then.
		{"zstd", "newer", "gcc-14", 8, 0.3},   // Measured before the new compiler, at the same commit.
		{"brotli", "newer", "gcc-15", 8, 1.0}, // The newest setup from here on.
		{"gzip", "newer", "gcc-15", 8, 2.0},
	} {
		seedResult(t, tapi, seedOpts{
			name: "read", tags: map[string]any{"codec": one.codec}, machine: "x86", cores: one.cores, sha: one.sha,
			ts: day(1).Add(time.Duration(i) * time.Hour), data: []float64{one.seconds}, context: map[string]any{"compiler": one.compiler}, runID: one.codec,
		})
	}
	part := getTable(t, tapi, url.Values{"name": {"read"}, "rows": {"machine"}, "columns": {"tags.codec"}}).Parts[0]
	require.Equal(t, []string{"brotli", "gzip", "lz4", "none", "zstd"}, labels(part.Columns...))
	cells := part.Rows[0].Cells
	assert.True(t, cells[0].Best)
	assert.InDelta(t, 100, *cells[1].FromBestPercent, 1e-9)
	for _, other := range cells[2:] {
		assert.False(t, other.Best)
		assert.Nil(t, other.FromBestPercent, "faster, but with another setup than the newest results")
		assert.Equal(t, "setup_changed", other.Status)
	}
}

func TestTableKeepsBenchmarksApartWhoseLabelsLookTheSame(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	seedResult(t, tapi, seedOpts{name: "read", tags: map[string]any{"a": "1 b=2"}, sha: "same", ts: day(1), data: []float64{1}})
	seedResult(t, tapi, seedOpts{name: "read", tags: map[string]any{"a": "1", "b": "2"}, sha: "same", ts: day(1), data: []float64{2}, runID: "run-2"})
	rows := getTable(t, tapi, url.Values{"name": {"read"}, "rows": {"benchmark"}, "columns": {"machine"}}).Parts[0].Rows
	require.Len(t, rows, 2)
	assert.ElementsMatch(t, []float64{1, 2}, []float64{rows[0].Cells[0].Value, rows[1].Cells[0].Value})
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

func TestTableJudgesAChangeTheSameInEveryUnit(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	changes := map[string]struct {
		unit   string
		values [2]float64
		status string
	}{
		"tenths":      {"s", [2]float64{0.1, 0.103}, "regressed"},
		"seconds":     {"s", [2]float64{1, 1.03}, "regressed"},
		"nanoseconds": {"ns", [2]float64{100_000_000, 103_000_000}, "regressed"},
		"smaller":     {"s", [2]float64{1, 1.0299}, "unchanged"},
		"faster":      {"s", [2]float64{0.1, 0.097}, "improved"},
		"allocations": {"B", [2]float64{0, 64}, "regressed"},
		"zero":        {"B", [2]float64{0, 0}, "unchanged"},
		"terabyte":    {"B", [2]float64{1e12, 1.03e12 - 1}, "unchanged"},
	}
	for name, change := range changes {
		for i, value := range change.values {
			seedResult(t, tapi, seedOpts{name: name, unit: change.unit, sha: "c" + shaN(i), ts: day(i + 1), data: []float64{value}, runID: name + shaN(i)})
		}
	}
	table := getTable(t, tapi, url.Values{"name": {"*"}, "rows": {"benchmark"}, "columns": {"commit"}})
	require.Len(t, table.Parts, 1)
	require.Len(t, table.Parts[0].Rows, len(changes))
	for _, row := range table.Parts[0].Rows {
		name, _, _ := strings.Cut(row.Label, " ")
		before, after := row.Cells[0], row.Cells[1]
		assert.Equal(t, changes[name].status, after.Status, name)
		if before.Value != 0 {
			assert.NotNil(t, after.ChangePercent, name)
			continue
		}
		assert.Nil(t, after.ChangePercent, "0 has no percentage")
		assert.Nil(t, after.FromBestPercent)
		assert.True(t, before.Best)
		assert.Equal(t, name == "zero", after.Best)
	}
}

func TestTableComparesSecondsWithNanoseconds(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	for i, result := range []struct {
		machine, unit string
		value         float64
	}{{"faster", "ns", 500_000_000}, {"fast", "s", 1}, {"slow", "s", 2}} {
		seedResult(t, tapi, seedOpts{name: "query", machine: result.machine, unit: result.unit, sha: "c" + shaN(i), ts: day(i + 1), data: []float64{result.value}, runID: result.machine})
	}
	cells := getTable(t, tapi, url.Values{
		"name": {"query"}, "rows": {"benchmark"}, "columns": {"machine"}, "hardware": {"faster", "fast", "slow"},
	}).Parts[0].Rows[0].Cells
	require.Len(t, cells, 3)
	assert.InDelta(t, 0.5, cells[0].Value, 1e-12)
	assert.Equal(t, "s", cells[0].Unit)
	assert.Equal(t, []bool{true, false, false}, []bool{cells[0].Best, cells[1].Best, cells[2].Best})
	assert.InDelta(t, 300, *cells[2].FromBestPercent, 1e-9)

	// A benchmark can change its unit. Its time still compares, and its size does not.
	for i, result := range []seedOpts{{unit: "s", data: []float64{1}}, {unit: "ns", data: []float64{900_000_000}}, {unit: "B", data: []float64{7}}} {
		result.name, result.sha, result.ts, result.runID = "changed", "d"+shaN(i), day(i+1), "changed"+shaN(i)
		seedResult(t, tapi, result)
	}
	cells = getTable(t, tapi, url.Values{"name": {"changed"}, "rows": {"benchmark"}, "columns": {"commit"}}).Parts[0].Rows[0].Cells
	require.Len(t, cells, 3)
	assert.Equal(t, []string{"none", "improved", "setup_changed"}, []string{cells[0].Status, cells[1].Status, cells[2].Status})
	assert.InDelta(t, -10, *cells[1].ChangePercent, 1e-9)
	assert.Equal(t, "B", cells[2].Unit)
}

func TestTableLooksOnlyAtCommitsWithTheTag(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	tagged := seedResult(t, tapi, seedOpts{name: "read-column", tags: map[string]any{"codec": "zstd"}, sha: "c1", ts: day(1), data: []float64{1}, runID: "r1"})
	seedResult(t, tapi, seedOpts{name: "read-all", sha: "c2", ts: day(2), data: []float64{1}, runID: "r2"})
	table := getTable(t, tapi, url.Values{"name": {"read-*"}, "rows": {"tags.codec"}, "columns": {"commit"}, "commits": {"1"}})
	require.Len(t, table.Parts, 1)
	assert.Equal(t, tagged, table.Parts[0].Rows[0].Cells[0].ResultID)
}

func TestTableTakesEveryFormOfARepositoryAddress(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	seedResult(t, tapi, seedOpts{name: "bench", sha: "c1", ts: day(1), data: []float64{1}})
	for _, repository := range []string{"git@github.com:org/repo", defaultRepo + "/", "https://user:secret@github.com/org/repo"} {
		table := getTable(t, tapi, url.Values{"repository": {repository}, "name": {"bench"}, "rows": {"benchmark"}, "columns": {"machine"}})
		assert.Len(t, table.Parts, 1, repository)
		assert.Equal(t, defaultRepo, table.Repository, "the address as it is stored")
	}
}

func TestTableRefusesWhatItCannotLayOut(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	for query, want := range map[string]string{
		"rows=machine&columns=machine":                    "are both",
		"rows=machine&columns=version":                    "columns must be benchmark, machine, commit, tags.NAME, or run_tags.NAME",
		"rows=run_tags.&columns=machine":                  "rows must be",
		"rows=tags.name&columns=machine":                  "write benchmark instead",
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

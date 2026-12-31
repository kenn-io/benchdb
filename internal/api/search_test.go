package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSearchFindsTextAsPeopleReadIt(t *testing.T) {
	tapi, pool, ctx := seedAPI(t)
	for name, tag := range map[string]string{
		"read_csv": "95% full", "read-csv": "95GB full", "windows": `bench\input.csv`, "sql": `SELECT "city" FROM trips`, "greeting": "Grüße\n<all>",
	} {
		seedResult(t, tapi, seedOpts{name: name, tags: map[string]any{"text": tag}, sha: "c1", ts: day(1), data: []float64{1}, runID: name})
	}
	drainVerdicts(t, ctx, pool)

	for search, want := range map[string][]string{
		"read_csv":         {"read_csv"},
		"95% full":         {"read_csv"},
		"READ-":            {"read-csv"},
		`bench\input.csv`:  {"windows"},
		`h\i`:              {"windows"},
		`select "city"`:    {"sql"},
		`"`:                {"sql"},
		"grüße\n<all>":     {"greeting"},
		"!":                nil,
		"text":             {"greeting", "read-csv", "read_csv", "sql", "windows"},
		"not in any of it": nil,
	} {
		for _, path := range []string{"/api/benchmarks", "/api/series"} {
			resp := tapi.Get(path + "?q=" + url.QueryEscape(search))
			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			var page struct {
				Benchmarks   []struct{ Name string }
				Series       []struct{ Tags map[string]string }
				StatusCounts map[string]int `json:"status_counts"`
			}
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
			var names []string
			for _, benchmark := range page.Benchmarks {
				names = append(names, benchmark.Name)
			}
			for _, series := range page.Series {
				names = append(names, series.Tags["name"])
			}
			slices.Sort(names)
			assert.Equal(t, want, names, "%s with %q", path, search)
			if path == "/api/benchmarks" {
				assert.Equal(t, len(want), page.StatusCounts["insufficient"], "the counts cover the same benchmarks")
			}
		}
	}
}

func TestListsTakeEveryFormOfARepositoryAddress(t *testing.T) {
	tapi, pool, ctx := seedAPI(t)
	seedResult(t, tapi, seedOpts{name: "bench", machine: "m1", sha: "c1", ts: day(1), data: []float64{1}})
	drainVerdicts(t, ctx, pool)

	for _, repository := range []string{defaultRepo, "git@github.com:org/repo", defaultRepo + "/", "https://user:secret@github.com/org/repo"} {
		query := "repository=" + url.QueryEscape(repository)
		for path, found := range map[string]string{
			"/api/benchmarks?":                    `"name":"bench"`,
			"/api/series?":                        `"history_fingerprint":`,
			"/api/runs/recent?":                   `"run_id":"run-1"`,
			"/api/machines?":                      `"m1"`,
			"/api/trends?hardware=m1&name=bench&": `"name":"bench"`,
		} {
			resp := tapi.Get(path + query)
			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			assert.Contains(t, resp.Body.String(), found, "%s%s", path, query)
			assert.NotContains(t, resp.Body.String(), "secret", "%s returns the address as it is stored", path)
		}
	}
}

func TestRunSearchFindsACommitByAnyOfItsAddresses(t *testing.T) {
	tapi, _, _ := seedAPI(t)
	const base, head = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"
	seedResult(t, tapi, seedOpts{sha: base, ts: day(1), data: []float64{1}, runID: "base-run"})
	seedResult(t, tapi, seedOpts{sha: head, ts: day(2), data: []float64{1}, runID: "head-run"})
	for _, address := range []string{
		"/pull/3/commits/" + head, "/commit/" + head + "?w=1", "/commit/" + head + "/", "/commit/" + strings.ToUpper(head) + "#diff-0",
		"/compare/" + base + "..." + head,
	} {
		resp := tapi.Get("/api/runs/recent?q=" + url.QueryEscape(defaultRepo+address))
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		var page struct {
			Runs []struct {
				RunID string `json:"run_id"`
			}
		}
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &page))
		if assert.Len(t, page.Runs, 1, address) {
			assert.Equal(t, "head-run", page.Runs[0].RunID, address)
		}
	}
}

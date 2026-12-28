package columnar

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/seed"
	"go.kenn.io/benchdb/internal/storage"
)

// Pages, reports, and verdicts name few commits and few rows of build
// information, and must not copy the tables that hold all of them.
func TestLookupsReadOnlyReferencedDimensions(t *testing.T) {
	t.Parallel()
	pool, ctx := dbtest.NewPool(t)
	pg := db.NewStore(pool)
	summary, err := seed.Run(ctx, pg)
	require.NoError(t, err)
	result, err := pg.GetBenchmarkResultByID(ctx, summary.ProductSmoke.LatestResultID)
	require.NoError(t, err)
	var benchmarkID string
	require.NoError(t, pool.QueryRow(ctx, `SELECT benchmark_id FROM benchmark_result WHERE id=$1`, result.ID).Scan(&benchmarkID))
	run := storage.CIReportRunKey{RunID: result.RunID, CommitID: *result.CommitID}
	long := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	addUnrelatedDimensions(t, ctx, pool, summary.ProductSmoke.Repository)

	cfg := Config{Dir: t.TempDir(), ExtensionDir: os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR"), Readers: 1}
	reads := map[string]func(storage.Store) (any, error){
		"result":            func(s storage.Store) (any, error) { return s.GetBenchmarkResultDetail(ctx, result.ID) },
		"result to compare": func(s storage.Store) (any, error) { return s.GetResultForCompare(ctx, result.ID) },
		"results of a run": func(s storage.Store) (any, error) {
			return s.SelectBenchmarkResults(ctx, storage.ListResultsParams{RunID: &result.RunID, PageSize: 50})
		},
		"recent runs": func(s storage.Store) (any, error) {
			return s.SelectRecentRuns(ctx, storage.RecentRunsParams{PageSize: 5})
		},
		"runs of a report": func(s storage.Store) (any, error) { return s.SelectCIReportRunsByIDs(ctx, []string{result.RunID}) },
		"runs of a commit": func(s storage.Store) (any, error) {
			return s.SelectCIReportRunsByCommits(ctx, summary.ProductSmoke.Repository, []string{summary.ProductSmoke.CIRegressionCommitSHA})
		},
		"rows of a report": func(s storage.Store) (any, error) {
			return s.SelectCIReportRows(ctx, []storage.CIReportRunKey{run}, nil)
		},
		"run for its verdict":       func(s storage.Store) (any, error) { return s.SelectRunVerdictSubjects(ctx, result.RunID) },
		"benchmark for its verdict": func(s storage.Store) (any, error) { return s.SelectHistoryForBenchmark(ctx, benchmarkID) },
		"repository for its verdicts": func(s storage.Store) (any, error) {
			return s.SelectRepositoryVerdictRuns(ctx, result.CommitRepoUrl, long, &long)
		},
	}
	want := map[string]any{}
	for name, read := range reads {
		want[name], err = read(pg)
		require.NoError(t, err, name)
		require.NotEmpty(t, want[name], name)
	}
	copied := measureDimensionReads(t, ctx, pool, cfg, func(e *Engine) {
		store := NewStore(pg, e)
		for name, read := range reads {
			got, err := read(store)
			require.NoError(t, err, name)
			assert.Equal(t, want[name], got, name)
		}
	})
	for _, table := range []string{"info", "commit"} {
		assert.Positive(t, copied[table], "the lookups read %s rows", table)
		assert.Less(t, copied[table], int64(unrelatedDimensions), "no lookup copies every %s row", table)
	}
}

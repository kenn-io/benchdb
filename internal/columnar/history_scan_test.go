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

// unrelatedDimensions is how many rows of a dimension no request references.
const unrelatedDimensions = 20000

func TestHistoryReadsOnlyReferencedDimensions(t *testing.T) {
	t.Parallel()
	pool, ctx := dbtest.NewPool(t)
	pg := db.NewStore(pool)
	summary, err := seed.Run(ctx, pg)
	require.NoError(t, err)
	baseline, err := pg.GetBenchmarkResultByID(ctx, summary.ProductSmoke.BaselineResultID)
	require.NoError(t, err)
	addUnrelatedDimensions(t, ctx, pool)

	want, err := pg.SelectHistoryForFingerprint(ctx, baseline.HistoryFingerprint)
	require.NoError(t, err)
	require.NotEmpty(t, want)
	asOf := want[len(want)-1].CommitTimestamp
	require.NotNil(t, asOf)
	wantAsOf, err := pg.SelectHistoryForFingerprintsAsOf(ctx, []string{baseline.HistoryFingerprint}, *asOf)
	require.NoError(t, err)

	cfg := Config{Dir: t.TempDir(), ExtensionDir: os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR"), Readers: 1}
	reads := measureDimensionReads(t, ctx, pool, cfg, func(e *Engine) {
		store := NewStore(pg, e)
		got, err := store.SelectHistoryForFingerprint(ctx, baseline.HistoryFingerprint)
		require.NoError(t, err)
		assert.Equal(t, want, got)
		gotAsOf, err := store.SelectHistoryForFingerprintsAsOf(ctx, []string{baseline.HistoryFingerprint}, *asOf)
		require.NoError(t, err)
		assert.Equal(t, wantAsOf, gotAsOf)
	})
	for _, table := range []string{"info", "commit"} {
		assert.Positive(t, reads[table], "the history reads %s rows", table)
		assert.Less(t, reads[table], int64(unrelatedDimensions), "two history reads must not copy every %s row", table)
	}
}

func TestTrackHistoryReadsOnlyReferencedContexts(t *testing.T) {
	t.Parallel()
	pool, ctx := dbtest.NewPool(t)
	pg := db.NewStore(pool)
	_, results := insertScopeHistory(t, ctx, pg)
	at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	q := storage.TrackQuery{Machine: "scope-machine", Since: at, Until: at, Unit: "s", Take: 101}
	require.NoError(t, pool.QueryRow(ctx, "SELECT benchmark_id FROM benchmark_result WHERE id=$1", results["a1"]).Scan(&q.BenchmarkID))
	want, err := pg.SelectTrackHistory(ctx, q)
	require.NoError(t, err)
	require.Len(t, want, 1)
	cfg := archiveResults(t, ctx, pool, "UPDATE benchmark_result SET arrived_at='-infinity'")
	_, err = pool.Exec(ctx, `INSERT INTO context (id,tags)
SELECT 'unrelated-'||i, jsonb_build_object('compiler',i::text) FROM generate_series(1,$1::int) i`, unrelatedDimensions)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, "ANALYZE context")
	require.NoError(t, err)
	reads := measureDimensionReads(t, ctx, pool, cfg, func(e *Engine) {
		got, err := NewStore(pg, e).SelectTrackHistory(ctx, q)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})
	assert.Positive(t, reads["context"])
	assert.Less(t, reads["context"], int64(unrelatedDimensions), "one point must not copy every context")
}

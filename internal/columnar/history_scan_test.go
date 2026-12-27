package columnar

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/seed"
	"go.kenn.io/benchdb/internal/storage"
)

// unrelatedDimensions is how many info and commit rows no request references.
// It exceeds what all lookups of one test fetch together.
const unrelatedDimensions = 100

// lookbackHistory drops what a lookback read leaves out from the rows of the
// PostgreSQL query that serves as its reference.
func lookbackHistory(rows []storage.HistoryRow, err error) ([]storage.HistoryRow, error) {
	for i := range rows {
		rows[i].RunTags, rows[i].InfoTags, rows[i].CommitMessage = nil, nil, ""
	}
	return rows, err
}

func TestHistoryReadsOnlyReferencedDimensions(t *testing.T) {
	t.Parallel()
	pool, ctx := dbtest.NewPool(t)
	pg := db.NewStore(pool)
	summary, err := seed.Run(ctx, pg)
	require.NoError(t, err)
	baseline, err := pg.GetBenchmarkResultByID(ctx, summary.ProductSmoke.BaselineResultID)
	require.NoError(t, err)
	addUnrelatedDimensions(t, ctx, pool, summary.ProductSmoke.Repository)

	want, err := pg.SelectHistoryForFingerprint(ctx, baseline.HistoryFingerprint)
	require.NoError(t, err)
	require.NotEmpty(t, want)
	asOf := want[len(want)-1].CommitTimestamp
	require.NotNil(t, asOf)
	wantAsOf, err := lookbackHistory(pg.SelectHistoryForFingerprintsAsOf(ctx, []string{baseline.HistoryFingerprint}, *asOf))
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

		store.readBytes = 1
		_, err = store.SelectHistoryForFingerprint(ctx, baseline.HistoryFingerprint)
		assert.ErrorIs(t, err, storage.ErrReadTooLarge)
	})
	for _, table := range []string{"info", "commit"} {
		assert.Positive(t, reads[table], "the history reads %s rows", table)
		assert.Less(t, reads[table], int64(unrelatedDimensions), "two history reads must not copy every %s row", table)
	}
}

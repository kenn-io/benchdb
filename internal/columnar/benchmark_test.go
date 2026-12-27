package columnar

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/seed"
	"go.kenn.io/benchdb/internal/service"
	"go.kenn.io/benchdb/internal/storage"
)

// Every result here is still in PostgreSQL, so the list opens no archive file.
// The limits of an archive read hold all the same.
func TestBenchmarkListKeepsTheReadLimitsInPostgres(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	pg := db.NewStore(pool)
	_, err := seed.Run(ctx, pg)
	require.NoError(t, err)
	verdicts := service.NewVerdicts(pg, 0)
	for claimed := 1; claimed > 0; {
		claimed, err = verdicts.Process(ctx)
		require.NoError(t, err)
	}
	e, err := Open(ctx, pool, Config{Dir: t.TempDir(), ExtensionDir: os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR"), Readers: 1})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, e.Close()) })
	store := NewStore(pg, e)
	page := storage.BenchmarkListParams{PageSize: 10}
	list, err := store.SelectBenchmarkList(ctx, page)
	require.NoError(t, err)
	require.NotEmpty(t, list.Rows)

	// The status counts fit into this limit, and a row of the page does not. A
	// page of no rows still reads one, to tell whether another page follows.
	for _, pageSize := range []int32{10, 0} {
		_, err = store.SelectBenchmarkList(storage.WithReadBudget(ctx, 100), storage.BenchmarkListParams{PageSize: pageSize})
		require.ErrorIs(t, err, storage.ErrReadTooLarge, "page size %d", pageSize)
	}

	// A deadline that has passed, so nothing waits.
	e.cfg.ReadTimeout = -time.Second
	_, err = store.SelectBenchmarkList(ctx, page)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

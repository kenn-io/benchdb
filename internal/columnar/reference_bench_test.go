package columnar

import (
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/seed"
	"go.kenn.io/benchdb/internal/storage"
)

// BenchmarkLookups times reads of a few results while the commits and build
// information of other results grow. Needs Docker and the DuckDB extensions:
//
//	go test -run '^$' -bench '^BenchmarkLookups$' -benchtime 20x ./internal/columnar
func BenchmarkLookups(b *testing.B) {
	for _, commits := range []int{10_000, 100_000} {
		pool, ctx := dbtest.NewPool(b)
		pg := db.NewStore(pool)
		summary, err := seed.Run(ctx, pg)
		require.NoError(b, err)
		result, err := pg.GetBenchmarkResultByID(ctx, summary.ProductSmoke.LatestResultID)
		require.NoError(b, err)
		for _, insert := range []string{
			`INSERT INTO "commit" (id,sha,repository,message,author_name,"timestamp",fork_point_sha)
SELECT 'other-'||i,md5(i::text),'https://example.com/other-'||i,'Change number '||i,'someone',
TIMESTAMP '2020-01-01'+i*INTERVAL '1 minute',md5(i::text) FROM generate_series(1,$1::int) i`,
			`INSERT INTO info (id,tags) SELECT 'other-'||i,jsonb_build_object('build',md5(i::text),'flags',repeat('x',200)) FROM generate_series(1,$1::int) i`,
		} {
			_, err := pool.Exec(ctx, insert, commits)
			require.NoError(b, err)
		}
		_, err = pool.Exec(ctx, `VACUUM ANALYZE`)
		require.NoError(b, err)
		e, err := Open(ctx, pool, Config{Dir: b.TempDir(), ExtensionDir: os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR"), Readers: 1})
		require.NoError(b, err)
		b.Cleanup(func() { require.NoError(b, e.Close()) })
		store := NewStore(pg, e)
		for name, read := range map[string]func() error{
			"result": func() error {
				_, err := store.GetBenchmarkResultDetail(ctx, result.ID)
				return err
			},
			"report rows": func() error {
				_, err := store.SelectCIReportRows(ctx, []storage.CIReportRunKey{{RunID: result.RunID, CommitID: *result.CommitID}}, nil)
				return err
			},
			"recent runs": func() error {
				_, err := store.SelectRecentRuns(ctx, storage.RecentRunsParams{PageSize: 25})
				return err
			},
		} {
			b.Run(fmt.Sprintf("commits=%d/%s", commits, name), func(b *testing.B) {
				for b.Loop() {
					require.NoError(b, read())
				}
			})
		}
	}
}

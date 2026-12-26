package columnar

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/seed"
	"go.kenn.io/benchdb/internal/storage"
)

// BenchmarkSelectBenchmarkList times one page of the benchmark list while the
// number of benchmarks grows. Needs Docker and the DuckDB extensions:
//
//	go test -run '^$' -bench '^BenchmarkSelectBenchmarkList$' -benchtime 20x ./internal/columnar
func BenchmarkSelectBenchmarkList(b *testing.B) {
	for _, benchmarks := range []int{1_000, 10_000} {
		pool, ctx := dbtest.NewPool(b)
		pg := db.NewStore(pool)
		_, err := seed.Run(ctx, pg)
		require.NoError(b, err)
		for _, insert := range []string{
			`INSERT INTO "case" (id,name,tags) SELECT 'other-'||i,'other-'||i,jsonb_build_object('scale',i) FROM generate_series(1,$1::int) i`,
			`INSERT INTO benchmark_verdict (benchmark_id,machine_name,repository,case_id,point_count,preview_points,unit,status,
latest_result_id,latest_result_timestamp,latest_commit_sha,latest_commit_timestamp,computed_at)
SELECT md5(i::text),'machine-'||i%4,'https://example.com/other-'||i%10,'other-'||i,100,
(SELECT jsonb_agg(jsonb_build_object('result_id',md5(p::text),'value',p,'commit_timestamp','2020-01-01T00:00:00Z')) FROM generate_series(1,40) p),
's','stable','other',TIMESTAMP '2020-01-01','other',TIMESTAMP '2020-01-01',now() FROM generate_series(1,$1::int) i`,
		} {
			_, err := pool.Exec(ctx, insert, benchmarks)
			require.NoError(b, err)
		}
		_, err = pool.Exec(ctx, `VACUUM ANALYZE`)
		require.NoError(b, err)
		cfg := Config{Dir: b.TempDir(), ExtensionDir: os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR"), Readers: 1, Settle: time.Nanosecond}
		e, err := Open(ctx, pool, cfg)
		require.NoError(b, err)
		b.Cleanup(func() { require.NoError(b, e.Close()) })
		stats, err := e.Maintain(ctx)
		require.NoError(b, err)
		require.Positive(b, stats.ExportedRows)

		store := NewStore(pg, e)
		since := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		for name, params := range map[string]storage.BenchmarkListParams{
			"all time": {PageSize: 50},
			"window":   {PageSize: 50, ActiveSince: &since},
		} {
			b.Run(fmt.Sprintf("benchmarks=%d/%s", benchmarks, name), func(b *testing.B) {
				for b.Loop() {
					list, err := store.SelectBenchmarkList(ctx, params)
					require.NoError(b, err)
					require.Len(b, list.Rows, 50)
				}
			})
		}
	}
}

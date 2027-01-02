package columnar

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/seed"
	"go.kenn.io/benchdb/internal/storage"
)

func TestRecentRunsAvoidsFullPostgresScan(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	pg := db.NewStore(pool).WithRecentRunBatchSize(16)
	summary, err := seed.Run(ctx, pg)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO benchmark_result_backlog
(id,case_id,context_id,info_id,hardware_id,commit_id,run_id,run_tags,commit_repo_url,history_fingerprint,"timestamp",unit,data)
SELECT 'recent-'||lpad(i::text,8,'0'),case_id,context_id,info_id,hardware_id,commit_id,
CASE WHEN i>700 THEN 'repeated-latest' ELSE 'run-'||lpad((i/5)::text,4,'0') END,
run_tags,commit_repo_url,history_fingerprint,TIMESTAMP '2030-01-01'+(i/2)*INTERVAL '1 second',unit,ARRAY[1.0]::numeric[]
FROM benchmark_result CROSS JOIN generate_series(1,800) i WHERE id=$1`, summary.ProductSmoke.BaselineResultID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `ANALYZE benchmark_result_backlog`)
	require.NoError(t, err)
	p := storage.RecentRunsParams{PageSize: 3, Offset: 1}
	want, err := pg.SelectRecentRuns(ctx, p)
	require.NoError(t, err)
	require.Len(t, want, 3)
	quiescePostgresBackends(t, ctx, pool)
	_, err = pool.Exec(ctx, `SELECT pg_stat_reset()`)
	require.NoError(t, err)
	e, err := Open(ctx, pool, Config{Dir: t.TempDir(), ExtensionDir: os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR"), Readers: 1})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, e.Close()) })
	got, err := NewStore(pg, e).SelectRecentRuns(ctx, p)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	// Closing the extension and pooled backends publishes their PostgreSQL scan counters.
	require.NoError(t, e.Close())
	quiescePostgresBackends(t, ctx, pool)
	var sequential, indexed int64
	require.NoError(t, pool.QueryRow(ctx, `SELECT seq_tup_read,idx_tup_fetch FROM pg_stat_user_tables WHERE relname='benchmark_result_backlog'`).Scan(&sequential, &indexed))
	assert.Less(t, sequential, int64(800), "a recent page must not scan the complete PostgreSQL history")
	assert.Positive(t, indexed, "recent discovery and selected-run reads use existing indexes")
}

func TestRecentRunsDoesNotRescanTimestampTies(t *testing.T) {
	t.Parallel()
	pool, ctx := dbtest.NewPool(t)
	pg := db.NewStore(pool).WithRecentRunBatchSize(16)
	summary, err := seed.Run(ctx, pg)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO benchmark_result_backlog
(id,case_id,context_id,info_id,hardware_id,commit_id,run_id,run_tags,commit_repo_url,history_fingerprint,"timestamp",unit,data)
SELECT 'tied-'||lpad(i::text,8,'0'),case_id,context_id,info_id,hardware_id,commit_id,
'tied-run-'||lpad(((i-1)/20)::text,2,'0'),run_tags,commit_repo_url,history_fingerprint,
TIMESTAMP '2030-01-01',unit,ARRAY[1.0]::numeric[]
FROM benchmark_result CROSS JOIN generate_series(1,600) i WHERE id=$1`, summary.ProductSmoke.BaselineResultID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `ANALYZE benchmark_result_backlog`)
	require.NoError(t, err)
	p := storage.RecentRunsParams{PageSize: 20, Offset: 5}
	want, err := pg.SelectRecentRuns(ctx, p)
	require.NoError(t, err)
	require.Len(t, want, 20)
	quiescePostgresBackends(t, ctx, pool)
	_, err = pool.Exec(ctx, `SELECT pg_stat_reset()`)
	require.NoError(t, err)
	e, err := Open(ctx, pool, Config{Dir: t.TempDir(), ExtensionDir: os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR"), Readers: 1})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, e.Close()) })
	got, err := NewStore(pg, e).SelectRecentRuns(ctx, p)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	require.NoError(t, e.Close())
	quiescePostgresBackends(t, ctx, pool)
	var sequential, indexed int64
	require.NoError(t, pool.QueryRow(ctx, `SELECT seq_tup_read,idx_tup_fetch FROM pg_stat_user_tables WHERE relname='benchmark_result_backlog'`).Scan(&sequential, &indexed))
	t.Logf("tied page: sequential tuples %d, indexed tuples %d", sequential, indexed)
	require.Positive(t, sequential+indexed, "recent discovery and selected-run reads must be counted")
	assert.Less(t, sequential+indexed, int64(4*600), "discovery must not rescan the timestamp tie for each run")

	// Exhaust the tied timestamp, then continue to the older seeded runs.
	p = storage.RecentRunsParams{PageSize: 100}
	want, err = pg.SelectRecentRuns(ctx, p)
	require.NoError(t, err)
	require.Greater(t, len(want), 30)
	require.Less(t, len(want), 100)
	full, err := Open(ctx, pool, Config{Dir: t.TempDir(), ExtensionDir: os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR"), Readers: 1})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, full.Close()) })
	got, err = NewStore(pg, full).SelectRecentRuns(ctx, p)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestRecentRunCandidatesShareManifestSnapshot(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	pg := db.NewStore(pool)
	summary, err := seed.Run(ctx, pg)
	require.NoError(t, err)
	base, err := pg.GetBenchmarkResultByID(ctx, summary.ProductSmoke.BaselineResultID)
	require.NoError(t, err)
	want, err := pg.SelectRecentRuns(ctx, storage.RecentRunsParams{PageSize: 1})
	require.NoError(t, err)
	require.Len(t, want, 1)
	e, err := Open(ctx, pool, Config{Dir: t.TempDir(), ExtensionDir: os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR"), Readers: 1})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, e.Close()) })
	require.NoError(t, e.Read(ctx, func(ctx context.Context, tx *ReadSnapshot) error {
		// Engine.Read has read the manifest, but postgres_query has not run.
		_, err := pg.InsertBenchmarkResult(ctx, storage.InsertBenchmarkResultParams{
			CaseID: base.CaseID, ContextID: base.ContextID, InfoID: base.InfoID, HardwareID: base.HardwareID,
			RunID: "after-manifest-snapshot", RunTags: []byte(`{}`), CommitRepoUrl: base.CommitRepoUrl,
			HistoryFingerprint: base.HistoryFingerprint, Timestamp: time.Date(2040, 1, 1, 0, 0, 0, 0, time.UTC),
			Unit: base.Unit, Data: []*float64{new(1.0)},
		})
		if err != nil {
			return err
		}
		before, err := postgresRecentCandidates(ctx, tx, nil, 1, pg.RecentRunBatchSize())
		if err != nil {
			return err
		}
		assert.Equal(t, []recentCandidate{{runID: want[0].RunID, repository: want[0].Repository, at: want[0].LastResultAt}}, before,
			"the first postgres_query must use the earlier manifest snapshot")
		after, err := postgresRecentCandidates(ctx, tx, nil, 1, pg.RecentRunBatchSize())
		assert.Equal(t, before, after, "postgres_query must retain the manifest's PostgreSQL snapshot")
		return err
	}))
	page, err := NewStore(pg, e).SelectRecentRuns(ctx, storage.RecentRunsParams{PageSize: 1})
	require.NoError(t, err)
	require.Len(t, page, 1)
	assert.Equal(t, "after-manifest-snapshot", page[0].RunID)
}

func TestRecentRunsMergesTiersBeforePaging(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	pg := db.NewStore(pool)
	summary, err := seed.Run(ctx, pg)
	require.NoError(t, err)
	base, err := pg.GetBenchmarkResultByID(ctx, summary.ProductSmoke.BaselineResultID)
	require.NoError(t, err)
	var coldIDs []string
	var deletedID string
	for _, fixture := range []struct {
		run        string
		day        int
		cold       bool
		repository string
	}{
		{"shared", 3, true, base.CommitRepoUrl},
		{"shared", 10, false, base.CommitRepoUrl},
		{"shared", 6, true, "https://example.test/other"},
		{"tie-z", 5, true, base.CommitRepoUrl},
		{"tie-a", 5, false, base.CommitRepoUrl},
		{"run'quote", 4, false, base.CommitRepoUrl},
		{"deleted", 9, true, base.CommitRepoUrl},
	} {
		id, err := pg.InsertBenchmarkResult(ctx, storage.InsertBenchmarkResultParams{
			CaseID: base.CaseID, ContextID: base.ContextID, InfoID: base.InfoID, HardwareID: base.HardwareID,
			RunID: fixture.run, RunTags: []byte(`{}`), CommitID: base.CommitID, CommitRepoUrl: fixture.repository,
			HistoryFingerprint: base.HistoryFingerprint, Timestamp: time.Date(2030, 1, fixture.day, 0, 0, 0, 0, time.UTC),
			Unit: base.Unit, Data: []*float64{new(1.0)},
		})
		require.NoError(t, err)
		if fixture.cold {
			coldIDs = append(coldIDs, id)
		}
		if fixture.run == "deleted" {
			deletedID = id
		}
	}
	dbtest.UpdateResultFixture(t, ctx, pool, `UPDATE benchmark_result SET arrived_at=
CASE WHEN id=ANY($1::text[]) THEN '-infinity'::timestamptz ELSE '2100-01-01'::timestamptz END`, coldIDs)
	// Give the older repository of "shared" an attention verdict while its
	// newer repository is clean, so both tiers test multi-repo attention + search.
	_, err = pool.Exec(ctx, `INSERT INTO run_verdict
(run_id,repository,last_result_at,last_result_id,default_branch,needs_attention,computed_at)
VALUES
('shared',$1,TIMESTAMP '2030-01-10','r-clean',false,false,TIMESTAMP '2030-01-10'),
('shared','https://example.test/other',TIMESTAMP '2030-01-06','r-attn',false,true,TIMESTAMP '2030-01-06')`,
		base.CommitRepoUrl)
	require.NoError(t, err)
	queries := []storage.RecentRunsParams{
		{PageSize: 2}, {PageSize: 2, Offset: 1}, {PageSize: 2, Offset: 4}, {PageSize: 2, Offset: 1000},
		{PageSize: 2, Repository: &base.CommitRepoUrl}, {PageSize: 2, Repository: new("https://example.test/other")},
		{PageSize: 2, Repository: new("https://example.test/missing")}, {PageSize: 20, Search: "commit-"},
		{PageSize: 20, NeedsAttention: true}, {PageSize: 20, NeedsAttention: true, Search: "commit-"},
	}
	expected := make([][]storage.RecentRunRow, len(queries))
	for i, query := range queries {
		query.PageSize, query.Offset = 1000, 0
		expected[i], err = pg.SelectRecentRuns(ctx, query)
		require.NoError(t, err)
	}
	var sharedRepos []string
	for _, row := range expected[0] {
		if row.RunID == "shared" {
			sharedRepos = append(sharedRepos, row.Repository)
		}
	}
	assert.Equal(t, []string{base.CommitRepoUrl, "https://example.test/other"}, sharedRepos,
		"one run spanning two repositories lists both repositories")
	e, err := Open(ctx, pool, Config{Dir: t.TempDir(), ExtensionDir: os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR"), Readers: 1, Settle: time.Nanosecond})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, e.Close()) })
	store := NewStore(pg, e)
	for _, phase := range []string{"hot", "mixed", "archived"} {
		if phase == "mixed" {
			stats, err := e.Maintain(ctx)
			require.NoError(t, err)
			require.EqualValues(t, len(coldIDs), stats.ExportedRows)
			require.NoError(t, store.DeleteBenchmarkResult(ctx, deletedID))
			for i, rows := range expected {
				expected[i] = slices.DeleteFunc(rows, func(row storage.RecentRunRow) bool { return row.RunID == "deleted" })
			}
		}
		if phase == "archived" {
			dbtest.UpdateResultFixture(t, ctx, pool, `UPDATE benchmark_result SET arrived_at='-infinity'`)
			_, err := e.Maintain(ctx)
			require.NoError(t, err)
		}
		t.Run(phase, func(t *testing.T) {
			for i, query := range queries {
				start := min(int(query.Offset), len(expected[i]))
				end := min(start+int(query.PageSize), len(expected[i]))
				got, err := store.SelectRecentRuns(ctx, query)
				require.NoError(t, err)
				assert.Equal(t, expected[i][start:end], got, "query %d", i)
			}
		})
	}
}

func TestRecentRunsPagesAcrossTiedRepositories(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	pg := db.NewStore(pool).WithRecentRunBatchSize(2)
	summary, err := seed.Run(ctx, pg)
	require.NoError(t, err)
	base, err := pg.GetBenchmarkResultByID(ctx, summary.ProductSmoke.BaselineResultID)
	require.NoError(t, err)

	tiedAt := time.Date(2035, 1, 1, 0, 0, 0, 0, time.UTC)
	repos := []string{
		"https://example.test/repo-a",
		"https://example.test/repo-b",
		"https://example.test/repo-c",
		"https://example.test/repo-d",
	}
	for _, repo := range repos {
		for range 2 {
			_, err := pg.InsertBenchmarkResult(ctx, storage.InsertBenchmarkResultParams{
				CaseID: base.CaseID, ContextID: base.ContextID, InfoID: base.InfoID, HardwareID: base.HardwareID,
				RunID: "tied-multi-repo", RunTags: []byte(`{}`), CommitID: base.CommitID, CommitRepoUrl: repo,
				HistoryFingerprint: base.HistoryFingerprint, Timestamp: tiedAt,
				Unit: base.Unit, Data: []*float64{new(1.0)},
			})
			require.NoError(t, err)
		}
	}

	e, err := Open(ctx, pool, Config{Dir: t.TempDir(), ExtensionDir: os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR"), Readers: 1})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, e.Close()) })
	store := NewStore(pg, e)

	wantOrder := []string{
		"https://example.test/repo-d",
		"https://example.test/repo-c",
		"https://example.test/repo-b",
		"https://example.test/repo-a",
	}
	for offset, wantRepo := range wantOrder {
		p := storage.RecentRunsParams{PageSize: 1, Offset: int32(offset)}
		pgRows, err := pg.SelectRecentRuns(ctx, p)
		require.NoError(t, err)
		require.Len(t, pgRows, 1)
		assert.Equal(t, "tied-multi-repo", pgRows[0].RunID)
		assert.Equal(t, wantRepo, pgRows[0].Repository)
		assert.EqualValues(t, 2, pgRows[0].ResultCount)

		colRows, err := store.SelectRecentRuns(ctx, p)
		require.NoError(t, err)
		assert.Equal(t, pgRows, colRows)
	}
}

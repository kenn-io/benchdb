package columnar

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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

func TestCIReportRepeatedBaselineFitsDefaultMemory(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	pg := db.NewStore(pool)
	summary, err := seed.Run(ctx, pg)
	require.NoError(t, err)
	baseline, err := pg.GetBenchmarkResultByID(ctx, summary.ProductSmoke.BaselineResultID)
	require.NoError(t, err)
	contender, err := pg.GetBenchmarkResultByID(ctx, summary.ProductSmoke.ContenderResultID)
	require.NoError(t, err)
	dir := t.TempDir()
	e, err := Open(ctx, pool, Config{Dir: dir, ExtensionDir: os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR"), Readers: 1, Settle: time.Nanosecond})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, e.Close()) })
	_, err = e.Maintain(ctx)
	require.NoError(t, err)

	// Publish bounded synthetic Parquet batches using a real archived row's
	// schema and PostgreSQL dimensions. A wide baseline window would retain
	// 100 million samples even though the caller needs only its latest result.
	for start := 0; start < 100000; start += 10000 {
		relative := fmt.Sprintf("data/repeated-baseline-%06d.parquet", start)
		path := filepath.Join(dir, relative)
		require.NoError(t, e.Read(ctx, func(ctx context.Context, tx *ReadSnapshot) error {
			if err := tx.selectFacts(ctx, queryScope{ResultIDs: []string{baseline.ID}}); err != nil {
				return err
			}
			_, err := tx.tx.ExecContext(ctx, `COPY (
SELECT br.* REPLACE (
'repeated-baseline-'||lpad(generated.i::VARCHAR,6,'0') AS id,
TIMESTAMP '2030-01-01' + generated.i * INTERVAL '1 microsecond' AS "timestamp",
range(1000)::DOUBLE[] AS data)
FROM benchmark_result br CROSS JOIN range($2::BIGINT,$3::BIGINT) generated(i)
WHERE br.id=$1) TO `+literal(path)+` (FORMAT PARQUET, COMPRESSION ZSTD, ROW_GROUP_SIZE 2048)`, baseline.ID, start, start+10000)
			return err
		}))
		publishArchiveFixture(t, ctx, e, relative, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), 10000)
		indexArchiveFixture(t, ctx, e, relative)
	}
	rows, err := NewStore(pg, e).SelectCIReportRows(ctx,
		[]storage.CIReportRunKey{{RunID: contender.RunID, CommitID: *contender.CommitID}},
		[]storage.CIReportRunKey{{RunID: baseline.RunID, CommitID: *baseline.CommitID}})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, contender.ID, rows[0].ResultID)
	assert.Equal(t, "repeated-baseline-099999", rows[1].ResultID)
	require.Len(t, rows[1].Data, 1000)
	require.NotNil(t, rows[1].Data[999])
	assert.InDelta(t, 999.0, *rows[1].Data[999], 1e-9)

	candidates, err := NewStore(pg, e).SelectCIReportCandidateRows(ctx,
		[]storage.CIReportRunKey{{RunID: baseline.RunID, CommitID: *baseline.CommitID}})
	require.NoError(t, err)
	ts := time.Date(2030, 1, 1, 0, 0, 0, 99999*1000, time.UTC)
	assert.Equal(t, []storage.CIReportCandidateRow{{
		RunID: baseline.RunID, CommitID: *baseline.CommitID, HistoryFingerprint: baseline.HistoryFingerprint,
		ResultTimestamp: ts, UsableTimestamp: &ts,
	}}, candidates, "ranking collapses repeated measurements without loading their samples")
}

func TestCIReportRetainsToleranceAfterArchive(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	pg := db.NewStore(pool)
	summary, err := seed.Run(ctx, pg)
	require.NoError(t, err)
	baseline, err := pg.GetBenchmarkResultByID(ctx, summary.ProductSmoke.BaselineResultID)
	require.NoError(t, err)
	contender, err := pg.GetBenchmarkResultByID(ctx, summary.ProductSmoke.ContenderResultID)
	require.NoError(t, err)
	var baselineWinner string
	for _, value := range []float64{100, 101} {
		id, err := pg.InsertBenchmarkResult(ctx, storage.InsertBenchmarkResultParams{
			CaseID: baseline.CaseID, ContextID: baseline.ContextID, InfoID: baseline.InfoID, HardwareID: baseline.HardwareID,
			RunID: baseline.RunID, RunTags: baseline.RunTags, RunReason: baseline.RunReason,
			CommitID: baseline.CommitID, CommitRepoUrl: baseline.CommitRepoUrl, HistoryFingerprint: baseline.HistoryFingerprint,
			Timestamp: baseline.Timestamp.Add(time.Minute), Unit: baseline.Unit, Data: []*float64{new(value)},
		})
		require.NoError(t, err)
		baselineWinner = max(baselineWinner, id)
	}
	const runID = "ci-custom-tolerance"
	_, err = pg.InsertBenchmarkResult(ctx, storage.InsertBenchmarkResultParams{
		CaseID: baseline.CaseID, ContextID: baseline.ContextID, InfoID: baseline.InfoID, HardwareID: baseline.HardwareID,
		RunID: runID, RunTags: []byte(`{}`), CommitID: contender.CommitID, CommitRepoUrl: baseline.CommitRepoUrl,
		HistoryFingerprint: baseline.HistoryFingerprint, Timestamp: contender.Timestamp, Unit: baseline.Unit,
		Data:                  []*float64{new(100000.0), new(100001.0)},
		OptionalBenchmarkInfo: []byte(`{"tolerance":{"absolute":100000000}}`),
	})
	require.NoError(t, err)
	query := service.CIReportQuery{RunIDs: []string{runID}, BaselineRunIDs: []string{baseline.RunID}}
	want, err := service.NewCIReporter(pg).Report(ctx, query)
	require.NoError(t, err)
	require.Len(t, want.Comparisons, 1)
	require.NotNil(t, want.Comparisons[0].Baseline)
	assert.Equal(t, baselineWinner, want.Comparisons[0].Baseline.ResultID, "latest baseline timestamp ties use descending ID")
	require.NotNil(t, want.Comparisons[0].Analysis)
	require.NotNil(t, want.Comparisons[0].Analysis.Pairwise)
	assert.True(t, want.Comparisons[0].Analysis.Pairwise.Tolerance.WithinTolerance)
	assert.False(t, want.Comparisons[0].Analysis.Pairwise.RegressionIndicated)
	assert.InDelta(t, 100000000.0, want.Comparisons[0].Analysis.Pairwise.Tolerance.MinimumChange, 1e-9)
	require.Len(t, want.Runs, 1)
	require.NotNil(t, want.Runs[0].Commit)
	require.NotEmpty(t, want.Runs[0].Commit.Message, "each phase must load the contender's commit message")

	e, err := Open(ctx, pool, Config{Dir: t.TempDir(), ExtensionDir: os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR"), Readers: 1, BatchRows: 7, Settle: time.Nanosecond})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, e.Close()) })
	store := NewStore(pg, e)
	for _, phase := range []string{"hot", "mixed", "archived"} {
		if phase != "hot" {
			for {
				stats, err := e.Maintain(ctx)
				require.NoError(t, err)
				if phase == "mixed" {
					require.EqualValues(t, 7, stats.ExportedRows)
					break
				}
				if stats.ExportedRows == 0 {
					break
				}
			}
		}
		t.Run(phase, func(t *testing.T) {
			got, err := service.NewCIReporter(store).Report(ctx, query)
			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
	var remaining int64
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM benchmark_result`).Scan(&remaining))
	require.Zero(t, remaining)
}

func TestCIReportIgnoresErroredBaselinesAcrossArchive(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	pg := db.NewStore(pool)
	summary, err := seed.Run(ctx, pg)
	require.NoError(t, err)
	baseline, err := pg.GetBenchmarkResultByID(ctx, summary.ProductSmoke.BaselineResultID)
	require.NoError(t, err)
	contender, err := pg.GetBenchmarkResultByID(ctx, summary.ProductSmoke.ContenderResultID)
	require.NoError(t, err)

	// Add a later failed measurement to the existing baseline run, plus a
	// second fingerprint whose only baseline measurement failed.
	_, err = pg.InsertBenchmarkResult(ctx, storage.InsertBenchmarkResultParams{
		CaseID: baseline.CaseID, ContextID: baseline.ContextID, InfoID: baseline.InfoID, HardwareID: baseline.HardwareID,
		RunID: baseline.RunID, RunTags: baseline.RunTags, RunReason: baseline.RunReason,
		CommitID: baseline.CommitID, CommitRepoUrl: baseline.CommitRepoUrl, HistoryFingerprint: baseline.HistoryFingerprint,
		Timestamp: baseline.Timestamp.Add(time.Minute), Error: []byte(`{"message":"runner lost network"}`),
	})
	require.NoError(t, err)

	const failedOnlyFP = "fp-failed-only-baseline"
	failedOnlyBaseID, err := pg.InsertBenchmarkResult(ctx, storage.InsertBenchmarkResultParams{
		CaseID: baseline.CaseID, ContextID: baseline.ContextID, InfoID: baseline.InfoID, HardwareID: baseline.HardwareID,
		RunID: baseline.RunID, RunTags: baseline.RunTags, RunReason: baseline.RunReason,
		CommitID: baseline.CommitID, CommitRepoUrl: baseline.CommitRepoUrl, HistoryFingerprint: failedOnlyFP,
		Timestamp: baseline.Timestamp.Add(2 * time.Minute), Error: []byte(`{"message":"only failure"}`),
	})
	require.NoError(t, err)
	_, err = pg.InsertBenchmarkResult(ctx, storage.InsertBenchmarkResultParams{
		CaseID: baseline.CaseID, ContextID: baseline.ContextID, InfoID: baseline.InfoID, HardwareID: baseline.HardwareID,
		RunID: contender.RunID, RunTags: contender.RunTags, RunReason: contender.RunReason,
		CommitID: contender.CommitID, CommitRepoUrl: contender.CommitRepoUrl, HistoryFingerprint: failedOnlyFP,
		Timestamp: contender.Timestamp.Add(time.Minute), Unit: contender.Unit, Data: []*float64{new(50.0)},
	})
	require.NoError(t, err)

	baseKeys := []storage.CIReportRunKey{{RunID: baseline.RunID, CommitID: *baseline.CommitID}}
	contKeys := []storage.CIReportRunKey{{RunID: contender.RunID, CommitID: *contender.CommitID}}

	wantCandidates, err := pg.SelectCIReportCandidateRows(ctx, baseKeys)
	require.NoError(t, err)
	wantRows, err := pg.SelectCIReportRows(ctx, contKeys, baseKeys)
	require.NoError(t, err)

	// Confirm PostgreSQL records nil UsableTimestamp for the failed-only
	// fingerprint, keeps UsableTimestamp at the good measurement on the mixed
	// fingerprint, and still surfaces the failed-only row when that run is read.
	var sawGoodCand, sawFailedOnlyCand bool
	for _, cand := range wantCandidates {
		switch cand.HistoryFingerprint {
		case failedOnlyFP:
			assert.Nil(t, cand.UsableTimestamp, "failed-only fingerprint has no usable timestamp")
			assert.True(t, cand.ResultTimestamp.Equal(baseline.Timestamp.Add(2*time.Minute)))
			sawFailedOnlyCand = true
		case baseline.HistoryFingerprint:
			require.NotNil(t, cand.UsableTimestamp)
			assert.True(t, cand.UsableTimestamp.Equal(baseline.Timestamp),
				"later errored row must not advance usable timestamp")
			assert.True(t, cand.ResultTimestamp.Equal(baseline.Timestamp.Add(time.Minute)))
			sawGoodCand = true
		}
	}
	require.True(t, sawGoodCand)
	require.True(t, sawFailedOnlyCand)
	var sawGoodBase, sawFailedOnlyBase bool
	for _, row := range wantRows {
		if row.RunID != baseline.RunID {
			continue
		}
		switch row.HistoryFingerprint {
		case baseline.HistoryFingerprint:
			assert.Equal(t, baseline.ID, row.ResultID)
			assert.Nil(t, row.Error)
			sawGoodBase = true
		case failedOnlyFP:
			assert.Equal(t, failedOnlyBaseID, row.ResultID)
			assert.NotNil(t, row.Error)
			sawFailedOnlyBase = true
		}
	}
	require.True(t, sawGoodBase)
	require.True(t, sawFailedOnlyBase)

	e, err := Open(ctx, pool, Config{Dir: t.TempDir(), ExtensionDir: os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR"), Readers: 1, BatchRows: 7, Settle: time.Nanosecond})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, e.Close()) })
	store := NewStore(pg, e)
	for _, phase := range []string{"hot", "mixed", "archived"} {
		if phase != "hot" {
			for {
				stats, err := e.Maintain(ctx)
				require.NoError(t, err)
				if phase == "mixed" {
					require.EqualValues(t, 7, stats.ExportedRows)
					break
				}
				if stats.ExportedRows == 0 {
					break
				}
			}
		}
		t.Run(phase, func(t *testing.T) {
			gotCandidates, err := store.SelectCIReportCandidateRows(ctx, baseKeys)
			require.NoError(t, err)
			assert.Equal(t, wantCandidates, gotCandidates)

			gotRows, err := store.SelectCIReportRows(ctx, contKeys, baseKeys)
			require.NoError(t, err)
			assert.Equal(t, wantRows, gotRows)

			limited := NewStore(pg, e)
			limited.historyBytes = gotRows[0].Size()
			_, err = limited.SelectCIReportRows(ctx, contKeys, baseKeys)
			require.ErrorIs(t, err, storage.ErrHistoryTooLarge)
			limited.historyBytes = 1
			_, err = limited.SelectCIReportCandidateRows(ctx, baseKeys)
			require.ErrorIs(t, err, storage.ErrHistoryTooLarge)
			_, err = limited.SelectCIReportRunsByIDs(ctx, []string{baseline.RunID})
			require.ErrorIs(t, err, storage.ErrHistoryTooLarge)
			runs, err := store.SelectCIReportRunsByIDs(ctx, []string{baseline.RunID})
			require.NoError(t, err)
			_, err = limited.SelectCIReportRunsByCommits(ctx, *runs[0].CommitRepository, []string{*runs[0].CommitSha})
			assert.ErrorIs(t, err, storage.ErrHistoryTooLarge)
		})
	}
}

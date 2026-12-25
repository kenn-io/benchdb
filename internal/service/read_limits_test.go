package service

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/storage"
)

// limitsStore answers only the reads the limits below govern. Any other call
// fails on the nil Store.
type limitsStore struct {
	storage.Store
	history     []storage.HistoryRow
	historyErr  error
	series      int
	seriesPages []int32
	finished    []string
	runs        []storage.CIReportRunRow
	runsErr     error
	results     []storage.CIReportResultRow
}

func (s *limitsStore) SelectCIReportRunsByIDs(context.Context, []string) ([]storage.CIReportRunRow, error) {
	return s.runs, s.runsErr
}

func (s *limitsStore) CountCIReportRows(context.Context, []storage.CIReportRunKey) (int64, error) {
	return int64(len(s.results)), nil
}

func (s *limitsStore) SelectCIReportRows(context.Context, []storage.CIReportRunKey, []storage.CIReportRunKey) ([]storage.CIReportResultRow, error) {
	return slices.Clone(s.results), nil
}

func (s *limitsStore) SelectHistoryForFingerprint(context.Context, string) ([]storage.HistoryRow, error) {
	return nil, s.historyErr
}

func (s *limitsStore) SelectHistoryForFingerprintsAsOf(context.Context, []string, time.Time) ([]storage.HistoryRow, error) {
	return s.history, nil
}

func (s *limitsStore) SelectHistoryForBenchmark(context.Context, string) ([]storage.BenchmarkHistoryRow, error) {
	return nil, s.historyErr
}

func (s *limitsStore) FinishVerdictClaim(_ context.Context, claim storage.VerdictClaim) error {
	s.finished = append(s.finished, claim.Key)
	return nil
}

// SelectSeriesPage serves s.series series, newest first, with no members, so
// each one scores as insufficient.
func (s *limitsStore) SelectSeriesPage(_ context.Context, p storage.SeriesListParams) ([]storage.SeriesPageRow, error) {
	s.seriesPages = append(s.seriesPages, p.PageSize)
	next := 0
	if p.CursorFp != nil {
		if _, err := fmt.Sscanf(*p.CursorFp, "fp-%d", &next); err != nil {
			return nil, err
		}
		next++
	}
	var rows []storage.SeriesPageRow
	for i := next; i < s.series && len(rows) < int(p.PageSize); i++ {
		rows = append(rows, storage.SeriesPageRow{HistoryFingerprint: fmt.Sprintf("fp-%d", i)})
	}
	return rows, nil
}

func (s *limitsStore) SelectSeriesMembers(context.Context, storage.SeriesMembersParams) ([]storage.HistoryRow, error) {
	return nil, nil
}

func TestReportHistoryLimitCoversEveryBaselineTime(t *testing.T) {
	row := storage.HistoryRow{HistoryFingerprint: "fp"}
	store := &limitsStore{history: []storage.HistoryRow{row}}
	reporter := NewCIReporter(store)
	reporter.historyBytes = row.Size()
	load := reporter.batchedHistory(nil, 0)
	baseline := func(day int) storage.CompareResultRow {
		return storage.CompareResultRow{CommitTimestamp: new(time.Date(2024, 1, day, 0, 0, 0, 0, time.UTC))}
	}

	rows, err := load(t.Context(), "fp", baseline(1))
	require.NoError(t, err)
	assert.Len(t, rows, 1)

	_, err = load(t.Context(), "fp", baseline(2))
	var invalid *ValidationError
	require.ErrorAs(t, err, &invalid)
	assert.Contains(t, invalid.Message, "too large")

	_, err = reporter.batchedHistory(nil, 1)(t.Context(), "fp", baseline(1))
	require.ErrorAs(t, err, &invalid, "the report's own results count toward the limit")
}

func TestOversizedReportResultsAreTheClientsToFix(t *testing.T) {
	var invalid *ValidationError

	_, err := NewCIReporter(&limitsStore{runsErr: storage.ErrHistoryTooLarge}).Report(t.Context(), CIReportQuery{RunIDs: []string{"run"}})
	require.ErrorAs(t, err, &invalid, "the store refuses runs over the limit")

	run := storage.CIReportRunRow{
		RunID: "run", RunTags: []byte(`{}`), CommitRepoURL: "https://github.com/org/repo", CommitRepository: new("https://github.com/org/repo"),
		CommitID: new("commit"), CommitSha: new("abc"),
	}
	// A failed result has no baseline to search for.
	result := storage.CIReportResultRow{RunID: "run", CommitID: run.CommitID, Error: []byte(`{}`)}
	reporter := NewCIReporter(&limitsStore{runs: []storage.CIReportRunRow{run}, results: []storage.CIReportResultRow{result}})
	reporter.historyBytes = run.Size() + result.Size()
	_, err = reporter.Report(t.Context(), CIReportQuery{RunIDs: []string{"run"}})
	require.NoError(t, err)

	reporter.historyBytes--
	_, err = reporter.Report(t.Context(), CIReportQuery{RunIDs: []string{"run"}})
	require.ErrorAs(t, err, &invalid, "runs and results share one limit")
}

func TestOversizedHistoryIsTheClientsToFix(t *testing.T) {
	reader := NewReader(&limitsStore{historyErr: storage.ErrHistoryTooLarge})
	var invalid *ValidationError

	_, err := reader.History(t.Context(), "fp")
	require.ErrorAs(t, err, &invalid)
	_, err = reader.BenchmarkHistory(t.Context(), "benchmark")
	require.ErrorAs(t, err, &invalid)
}

func TestVerdictsDoNotRetryAnOversizedHistory(t *testing.T) {
	store := &limitsStore{historyErr: storage.ErrHistoryTooLarge}

	err := NewVerdicts(store, 0).process(t.Context(), storage.VerdictClaim{Kind: storage.VerdictKindBenchmark, Key: "benchmark"})

	require.NoError(t, err)
	assert.Equal(t, []string{"benchmark"}, store.finished)
}

func TestStatusFilterStopsAndResumes(t *testing.T) {
	store := &limitsStore{series: 5}
	reader := NewReader(store)
	reader.seriesFilterBatch, reader.seriesFilterLimit = 2, 4
	query := SeriesQuery{PageSize: 1, Status: new("regressed")}

	page, err := reader.ListSeries(t.Context(), query)
	require.NoError(t, err)
	assert.Empty(t, page.Series)
	require.NotNil(t, page.NextCursor)
	assert.Equal(t, "fp-3", page.NextCursor.Fp)
	assert.Len(t, store.seriesPages, 2, "a small page size must not multiply reads")

	query.CursorTs, query.CursorFp = &page.NextCursor.Ts, &page.NextCursor.Fp
	page, err = reader.ListSeries(t.Context(), query)
	require.NoError(t, err)
	assert.Empty(t, page.Series)
	assert.Nil(t, page.NextCursor)
}

func TestOversizedReportIsNotSaved(t *testing.T) {
	reports := NewRunReports(nil, "")
	reports.maxBytes = 10

	_, err := reports.encodeEvaluation("run", &CIReport{}, 1)

	var invalid *ValidationError
	require.ErrorAs(t, err, &invalid)
}

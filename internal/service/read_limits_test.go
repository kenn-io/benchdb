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
	// readSize is what each read of results or history spends.
	readSize    int
	historyErr  error
	series      int
	seriesPages []int32
	finished    []string
	runs        []storage.CIReportRunRow
	results     []storage.CIReportResultRow
}

func (s *limitsStore) spend(ctx context.Context) error {
	return storage.ReadBudgetFrom(ctx).Spend(s.readSize)
}

func (s *limitsStore) SelectCIReportRunsByIDs(ctx context.Context, ids []string) ([]storage.CIReportRunRow, error) {
	var out []storage.CIReportRunRow
	for _, run := range s.runs {
		if slices.Contains(ids, run.RunID) {
			out = append(out, run)
		}
	}
	return out, s.spend(ctx)
}

func (s *limitsStore) GetCIReportCommit(_ context.Context, repository, sha string) (storage.CIReportCommitRow, error) {
	return storage.CIReportCommitRow{CommitID: sha, CommitSha: sha, Repository: repository}, nil
}

func (s *limitsStore) CountCIReportRows(context.Context, []storage.CIReportRunKey) (int64, error) {
	return 1, nil
}

func (s *limitsStore) SelectCIReportRows(ctx context.Context, runs, baselines []storage.CIReportRunKey) ([]storage.CIReportResultRow, error) {
	var out []storage.CIReportResultRow
	for _, result := range s.results {
		if slices.ContainsFunc(slices.Concat(runs, baselines), func(key storage.CIReportRunKey) bool { return key.RunID == result.RunID }) {
			out = append(out, result)
		}
	}
	return out, s.spend(ctx)
}

func (s *limitsStore) GetResultForCompare(ctx context.Context, id string) (storage.CompareResultRow, error) {
	return storage.CompareResultRow{
		ID: id, HistoryFingerprint: "fp", Unit: new("s"), Data: []*float64{new(1.0)},
		CommitID: &id, CommitTimestamp: new(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)),
	}, s.spend(ctx)
}

func (s *limitsStore) SelectHistoryForFingerprintsAsOf(ctx context.Context, _ []string, _ time.Time) ([]storage.HistoryRow, error) {
	return nil, s.spend(ctx)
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

func (s *limitsStore) SelectSeriesMembers(ctx context.Context, _ storage.SeriesMembersParams) ([]storage.HistoryRow, error) {
	return nil, s.spend(ctx)
}

func TestAReportsReadsShareOneBudget(t *testing.T) {
	at := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	repository := "https://github.com/org/repo"
	run := func(id string) storage.CIReportRunRow {
		return storage.CIReportRunRow{
			RunID: id, RunTags: []byte(`{}`), CommitRepoURL: repository, CommitRepository: &repository,
			CommitID: &id, CommitSha: &id, CommitTimestamp: &at,
		}
	}
	result := func(id string) storage.CIReportResultRow {
		return storage.CIReportResultRow{
			ResultID: id, RunID: id, HistoryFingerprint: "fp", CommitID: &id, CommitSha: &id, CommitRepository: &repository,
			CommitTimestamp: &at, Unit: new("s"), Data: []*float64{new(1.0)},
			CaseTags: []byte(`{}`), ContextTags: []byte(`{}`), InfoTags: []byte(`{}`),
		}
	}
	store := &limitsStore{
		readSize: 10,
		runs:     []storage.CIReportRunRow{run("contender"), run("baseline")},
		results:  []storage.CIReportResultRow{result("contender"), result("baseline")},
	}
	reporter := NewCIReporter(store)
	query := CIReportQuery{RunIDs: []string{"contender"}, BaselineRunIDs: []string{"baseline"}}

	// The contender's run and results, the baseline's run, both sides'
	// results, and the lookback history.
	reporter.readBytes = 50
	_, err := reporter.Report(t.Context(), query)
	require.NoError(t, err)

	reporter.readBytes = 49
	_, err = reporter.Report(t.Context(), query)
	require.ErrorIs(t, err, storage.ErrReadTooLarge)
}

func TestAComparisonsReadsShareOneBudget(t *testing.T) {
	reader := NewReader(&limitsStore{readSize: 10})

	// Two results and the lookback history.
	reader.readBytes = 30
	_, err := reader.Compare(t.Context(), "baseline", "contender", 5, 2, false)
	require.NoError(t, err)

	reader.readBytes = 29
	_, err = reader.Compare(t.Context(), "baseline", "contender", 5, 2, false)
	require.ErrorIs(t, err, storage.ErrReadTooLarge)
}

func TestEachSeriesBatchHasItsOwnBudget(t *testing.T) {
	reader := NewReader(&limitsStore{series: 5, readSize: 10})
	reader.seriesFilterBatch = 2
	query := SeriesQuery{PageSize: 1, Status: new("regressed")}

	reader.readBytes = 10
	_, err := reader.ListSeries(t.Context(), query)
	require.NoError(t, err, "three batches of 10 bytes, held one at a time")

	reader.readBytes = 9
	_, err = reader.ListSeries(t.Context(), query)
	require.ErrorIs(t, err, storage.ErrReadTooLarge)
}

func TestARunTooLargeToEvaluateNeedsAttention(t *testing.T) {
	reporter := NewCIReporter(&limitsStore{readSize: 10})
	reporter.readBytes = 9

	attention, _, err := runAttention(t.Context(), reporter, "run", "", nil)

	require.NoError(t, err, "a retry would fail the same way")
	require.NotNil(t, attention)
	assert.Contains(t, attention.StatusReason, "too large")
}

func TestVerdictsDoNotRetryAnOversizedHistory(t *testing.T) {
	store := &limitsStore{historyErr: storage.ErrReadTooLarge}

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

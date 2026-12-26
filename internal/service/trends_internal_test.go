package service

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
)

func TestTrendsLimitIgnoresSeriesWithoutAResultInTheAnswer(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	ingester := NewIngester(store, commit.LocalProvider{})
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	// Each new compiler retires the series before it.
	for i := range 4 {
		_, err := ingester.Submit(ctx, SubmitRequest{
			Tags:        map[string]any{"name": "suite-q1"},
			Context:     map[string]any{"compiler": i},
			MachineInfo: &MachineInfo{Name: "m1"},
			GitHub:      GitHubInfo{Commit: fmt.Sprintf("%040x", i+1), Repository: "https://github.com/org/repo"},
			RunID:       fmt.Sprintf("run-%d", i),
			BatchID:     "batch",
			Timestamp:   start.AddDate(0, 0, i),
			Stats:       &StatsInput{Data: []*float64{new(1.0)}, Unit: "s"},
		})
		require.NoError(t, err)
	}
	reader := NewReader(store)
	reader.trendSeriesLimit = 2
	query := TrendQuery{Repository: "https://github.com/org/repo", Hardware: "m1", Names: []string{"suite-*"}}

	query.Commits = 2
	newest, err := reader.Trends(ctx, query)
	require.NoError(t, err)
	assert.Len(t, newest.Series, 2)

	query.Commits = 3
	_, err = reader.Trends(ctx, query)
	require.ErrorIs(t, err, ErrTooManySeries)
}

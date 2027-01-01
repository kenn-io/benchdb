package seed_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/auth"
	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/seed"
	"go.kenn.io/benchdb/internal/service"
)

func TestSeedIdempotent(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)

	s1, err := seed.Run(ctx, store)
	require.NoError(t, err, "seed 1")
	require.False(t, s1.Skipped, "first seed skipped, want inserted")
	count1, err := store.CountBenchmarkResults(ctx)
	require.NoError(t, err, "count")
	if int(count1) != s1.Inserted || count1 == 0 {
		require.FailNowf(t, "unexpected count", "count1=%d, inserted=%d", count1, s1.Inserted)
	}

	s2, err := seed.Run(ctx, store)
	require.NoError(t, err, "seed 2")
	assert.True(t, s2.Skipped, "second seed not skipped (not idempotent)")
	count2, err := store.CountBenchmarkResults(ctx)
	require.NoError(t, err, "count")
	assert.Equal(t, count1, count2, "result count changed across runs")
}

func TestSeededDashboardsShowTheirSuite(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	require.NoError(t, seed.Dashboard(ctx, store))

	dashboards, err := service.NewDashboards(store).List(ctx)
	require.NoError(t, err)
	require.Len(t, dashboards, 2)
	section := dashboards[0].Sections[0]
	for _, machine := range dashboards[0].Machines {
		trends, err := service.NewReader(store).Trends(ctx, service.TrendQuery{
			Repository: dashboards[0].Repository, Hardware: machine, Names: append(section.Benchmarks, section.Total),
		})
		require.NoError(t, err)
		require.Len(t, trends.Series, 9, machine)
		steps := map[string]int{}
		for _, series := range trends.Series {
			steps[series.Name] = len(series.Steps)
		}
		assert.Positive(t, steps["queries-q03"], "%s: the change that a query is meant to show", machine)
	}

	for _, section := range dashboards[1].Sections {
		table, err := service.NewReader(store).Table(ctx, service.TableQuery{
			Repository: dashboards[1].Repository, Machines: dashboards[1].Machines[:1], Names: section.Benchmarks,
			Rows: section.Table.Rows, Columns: section.Table.Columns,
		})
		require.NoError(t, err)
		require.Len(t, table.Parts, 1, section.Title)
		var releases []string
		for _, column := range table.Parts[0].Columns {
			releases = append(releases, column.Label)
		}
		assert.Equal(t, []string{"1.8", "1.9", "1.10", "2.0"}, releases, section.Title)
	}
}

func TestDevTokenCreatesUserOwnedToken(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)

	prefix, err := seed.DevToken(ctx, store, "cb_e2e_dev_token_value")
	require.NoError(t, err)
	assert.Equal(t, "cb_e2e_d", prefix)

	row, err := store.GetAPITokenByHash(ctx, auth.HashToken("cb_e2e_dev_token_value"))
	require.NoError(t, err)
	assert.NotEmpty(t, row.UserID)
	assert.Equal(t, "dev seed token", row.Name)
}

func TestDevTokenIsIdempotent(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)

	_, err := seed.DevToken(ctx, store, "cb_e2e_dev_token_value")
	require.NoError(t, err)
	_, err = seed.DevToken(ctx, store, "cb_e2e_dev_token_value")
	require.NoError(t, err, "second call is a no-op, not a duplicate-key error")

	userID, err := store.GetOrCreateUserByEmail(ctx, "dev@benchdb.local", "Dev (seeded)", "!")
	require.NoError(t, err)
	rows, err := store.ListAPITokensByUser(ctx, userID)
	require.NoError(t, err)
	assert.Len(t, rows, 1, "second call inserted a duplicate token")
}

func TestDevTokenRejectsShortValue(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)

	_, err := seed.DevToken(ctx, store, "short")
	require.Error(t, err)
}

func TestSeedHistoryOrderedPoints(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)

	s, err := seed.Run(ctx, store)
	require.NoError(t, err, "seed")
	require.NotEmpty(t, s.Fingerprint, "seed returned no fingerprint")

	series, err := service.NewReader(store).History(ctx, s.Fingerprint)
	require.NoError(t, err, "History")
	require.Len(t, series.Samples, seed.IncludedHistoryPoints)

	// The excluded rows (off-branch, errored) are persisted but not in history.
	count, err := store.CountBenchmarkResults(ctx)
	require.NoError(t, err, "count")
	assert.Greater(t, int(count), seed.IncludedHistoryPoints, "excluded rows present")

	// Ordered oldest-commit-first, with both ordinary improvement and a visible
	// regression so the demo exercises meaningful chart states.
	improved := false
	regressed := false
	for i := 1; i < len(series.Samples); i++ {
		prev, cur := series.Samples[i-1], series.Samples[i]
		require.NotNil(t, prev.CommitTimestamp, "sample missing commit timestamp")
		require.NotNil(t, cur.CommitTimestamp, "sample missing commit timestamp")
		assert.False(t, cur.CommitTimestamp.Before(*prev.CommitTimestamp),
			"sample %d commit time %v is before %v", i, cur.CommitTimestamp, prev.CommitTimestamp)
		improved = improved || cur.SVS < prev.SVS
		regressed = regressed || cur.SVS > prev.SVS
	}
	assert.True(t, improved, "seed history contains no improvement")
	assert.True(t, regressed, "seed history contains no regression")
}

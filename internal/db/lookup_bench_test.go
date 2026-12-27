package db_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/storage"
)

// BenchmarkLookups times small answers that must not get slower as reports,
// runs, and commits pile up. Needs Docker:
//
//	go test -run '^$' -bench '^BenchmarkLookups$' ./internal/db
func BenchmarkLookups(b *testing.B) {
	for _, reports := range []int{1_000, 10_000} {
		b.Run(fmt.Sprintf("reports=%d", reports), func(b *testing.B) {
			st, pool, ctx := newTestStore(b)
			owner := dbtest.SeedUser(b, ctx, pool)
			for _, seed := range []string{
				// Ten repositories, and one whose newest commit is older than all of theirs.
				`INSERT INTO commit (id, sha, repository, message, author_name, "timestamp", fork_point_sha)
				 SELECT 'commit-' || g, md5(g::text), 'https://github.com/org/repo-' || g % 10, 'Change', 'someone',
				   timestamp '2026-01-01' + g * interval '1 minute', md5(g::text)
				 FROM generate_series(1, $1::int * 5) g`,
				`INSERT INTO commit (id, sha, repository, message, author_name, "timestamp", fork_point_sha)
				 SELECT 'quiet-' || g, md5('quiet' || g), 'https://github.com/org/quiet', 'Change', 'someone',
				   timestamp '2020-01-01' + g * interval '1 minute', md5('quiet' || g)
				 FROM generate_series(1, 10 + $1::int * 0) g`,
				`INSERT INTO run_membership (run_id, repository, result_count)
				 SELECT 'run-' || g, 'https://github.com/org/repo-' || g % 10, 50 FROM generate_series(1, $1::int * 5) g`,
				// A report of 60 comparisons is about 8 kB.
				`INSERT INTO ci_run_report (run_id, result_ids, evaluated_at, report, summary)
				 SELECT 'run-' || g, ARRAY['result'], timestamptz '2026-01-01' + g * interval '1 minute',
				   jsonb_build_object('repository', 'https://github.com/org/repo-' || g % 10, 'commit_sha', md5(g::text),
				     'runs', jsonb_build_array(jsonb_build_object('run_id', 'run-' || g, 'run_reason', 'merge', 'comparisons', (
				       SELECT jsonb_agg(jsonb_build_object('name', md5((g * c)::text), 'baseline', md5((g + c)::text), 'contender', md5((g - c)::text)))
				       FROM generate_series(1, 60) c)))), '{}'
				 FROM generate_series(1, $1::int) g`,
			} {
				_, err := pool.Exec(ctx, seed, reports)
				require.NoError(b, err)
			}
			_, err := pool.Exec(ctx, `
				INSERT INTO alert_rule (id, user_id, name, repository, baseline, threshold, threshold_z, created_at, updated_at, report_start_at)
				VALUES ('rule', $1, 'Nightly', 'https://github.com/org/repo-1', 'parent', 5, 5, now(), now(), timestamptz '2026-01-01')`, owner)
			require.NoError(b, err)
			_, err = pool.Exec(ctx, `
				INSERT INTO alert_scored_run (rule_id, run_id, finalized_at, scored_at)
				SELECT 'rule', run_id, evaluated_at, now() FROM ci_run_report WHERE report->>'repository' = 'https://github.com/org/repo-1'`)
			require.NoError(b, err)
			_, err = pool.Exec(ctx, `VACUUM ANALYZE`)
			require.NoError(b, err)

			b.Run("alert rule without new runs", func(b *testing.B) {
				for b.Loop() {
					runs, err := st.SelectAlertRuns(ctx, storage.SelectAlertRunsParams{RuleID: "rule", Limit: 50})
					require.NoError(b, err)
					require.Empty(b, runs)
				}
			})
			b.Run("repositories", func(b *testing.B) {
				for b.Loop() {
					rows, err := st.SelectRepositories(ctx)
					require.NoError(b, err)
					require.Len(b, rows, 10)
				}
			})
			b.Run("newest commit of a quiet repository", func(b *testing.B) {
				for b.Loop() {
					_, err := st.SelectLatestDefaultCommit(ctx, "https://github.com/org/quiet")
					require.NoError(b, err)
				}
			})
		})
	}
}

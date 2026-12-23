package db_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/service"
	"go.kenn.io/benchdb/internal/storage"
)

// BenchmarkEnqueueAlertDeliveries times a deliver run's queueing step for a
// target that already has every stored event. Needs Docker:
//
//	go test -run '^$' -bench '^BenchmarkEnqueueAlertDeliveries$' -benchmem ./internal/db
func BenchmarkEnqueueAlertDeliveries(b *testing.B) {
	const (
		target    = "https://hooks.example/benchdb"
		batchSize = 100
		// Stores events numbered $1 to $2, spread over 50 rules.
		insertEvents = `
			INSERT INTO alert_event (
				id, rule_id, kind, status, status_reason, run_id, commit_sha, report_url,
				summary, created_at, repository
			)
			SELECT md5('event-' || g), 'rule-' || (1 + g % 50), 'opened', 'failure',
				'regressions detected', 'run-' || g, md5(g::text), '/ci/report?run_ids=run-' || g,
				jsonb_build_object('regressions', g % 9, 'stable', g % 300, 'note', repeat('x', 200)),
				timestamp '2026-01-01' + g * interval '1 minute', $3
			FROM generate_series($1::int, $2::int) g`
	)
	for _, stored := range []int{50_000, 500_000} {
		b.Run(fmt.Sprintf("stored=%d", stored), func(b *testing.B) {
			st, pool, ctx := newTestStore(b)
			_, err := pool.Exec(ctx, `
				INSERT INTO alert_rule (
					id, user_id, name, repository, baseline, threshold, threshold_z, created_at, updated_at
				)
				SELECT 'rule-' || g, $1, 'Arrow nightly', $2, 'parent', 5, 5, now(), now()
				FROM generate_series(1, 50) g`, dbtest.SeedUser(b, ctx, pool), ciReportRepo)
			require.NoError(b, err)
			_, err = pool.Exec(ctx, insertEvents, 1, stored, ciReportRepo)
			require.NoError(b, err)
			_, err = pool.Exec(ctx, `
				INSERT INTO alert_delivery (
					id, event_id, channel, target, status, attempt_count, last_attempt_at,
					delivered_at, created_at, updated_at
				)
				SELECT md5('delivery-' || id), id, $1, $2, 'delivered', 1, created_at,
					created_at, created_at, created_at
				FROM alert_event`, service.AlertDeliveryChannelWebhook, target)
			require.NoError(b, err)
			for _, table := range []string{"alert_event", "alert_delivery"} {
				_, err = pool.Exec(ctx, "VACUUM ANALYZE "+table)
				require.NoError(b, err)
			}
			enqueue := func(b *testing.B, want int) {
				b.Helper()
				enqueued, err := st.EnqueueAlertDeliveries(ctx, storage.EnqueueAlertDeliveriesParams{
					Channel: service.AlertDeliveryChannelWebhook, Target: target, Limit: batchSize,
					CreatedAt: time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC),
				})
				require.NoError(b, err)
				require.Equal(b, want, enqueued)
			}
			// The target's first run reads all history; later runs start after it.
			enqueue(b, 0)

			b.Run("idle", func(b *testing.B) {
				for b.Loop() {
					enqueue(b, 0)
				}
			})
			newest := stored
			b.Run(fmt.Sprintf("queue=%d", batchSize), func(b *testing.B) {
				for b.Loop() {
					b.StopTimer()
					_, err := pool.Exec(ctx, insertEvents, newest+1, newest+batchSize, ciReportRepo)
					require.NoError(b, err)
					newest += batchSize
					b.StartTimer()
					enqueue(b, batchSize)
				}
			})
		})
	}
}

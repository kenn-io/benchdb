package columnar

import (
	"context"
	"reflect"
	"slices"

	"go.kenn.io/benchdb/internal/storage"
)

// SelectBenchmarkList takes the page, the counts, and the pending flag from
// PostgreSQL, which stores every benchmark's status. Only two parts can be in
// the archive: the latest measurements, and the results that a time window
// counts. A result deleted between the two reads leaves its benchmark without a
// latest value, as it does until the status is computed again.
func (s *Store) SelectBenchmarkList(ctx context.Context, p storage.BenchmarkListParams) (storage.BenchmarkList, error) {
	// PostgreSQL's part shares the deadline and the memory limit of the archive's.
	ctx, cancel := context.WithTimeout(ctx, s.engine.cfg.ReadTimeout)
	defer cancel()
	ctx = storage.EnsureReadBudget(ctx, s.readBytes)
	list, err := s.Store.SelectBenchmarkList(ctx, p)
	if err != nil {
		return storage.BenchmarkList{}, err
	}
	if err := storage.ReadBudgetFrom(ctx).Spend(pointedBytes(reflect.ValueOf(list.Rows))); err != nil {
		return storage.BenchmarkList{}, err
	}
	var missing, benchmarks []string
	for _, row := range list.Rows {
		if row.LatestUnit == nil && len(row.LatestData) == 0 {
			missing = append(missing, row.LatestResultID)
		}
		if p.ActiveSince != nil || p.ActiveUntil != nil {
			benchmarks = append(benchmarks, row.BenchmarkID)
		}
	}
	if len(missing) == 0 && len(benchmarks) == 0 {
		return list, nil
	}
	err = s.pinned(ctx, func(ctx context.Context, q *ReadSnapshot) error {
		if err := latestMeasurements(ctx, q, list.Rows, missing); err != nil || len(benchmarks) == 0 {
			return err
		}
		return countWindow(ctx, q, list.Rows, benchmarks, p)
	})
	if err != nil {
		return storage.BenchmarkList{}, err
	}
	return list, nil
}

// latestMeasurements fills in the unit and data of the rows whose latest
// result is one of ids.
func latestMeasurements(ctx context.Context, q *ReadSnapshot, rows []storage.BenchmarkPageRow, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if err := q.selectFacts(ctx, queryScope{ResultIDs: ids}); err != nil {
		return err
	}
	type measurement struct {
		id   string
		unit *string
		data []float64
	}
	found, err := collectRows(ctx, q, `SELECT id,unit,coalesce(data,[]::DOUBLE[]) FROM benchmark_result
WHERE id IN (SELECT unnest($1::VARCHAR[]))`, []any{ids}, func(row rowScanner) (out measurement, err error) {
		err = row.Scan(&out.id, &out.unit, denseFloats{&out.data})
		return
	})
	if err != nil {
		return err
	}
	latest := make(map[string]measurement, len(found))
	for _, m := range found {
		latest[m.id] = m
	}
	for i := range rows {
		if m, ok := latest[rows[i].LatestResultID]; ok {
			rows[i].LatestUnit, rows[i].LatestData = m.unit, m.data
		}
	}
	return nil
}

// countWindow sets each row's point count to its history members within the
// window, on the machines the row lists.
func countWindow(ctx context.Context, q *ReadSnapshot, rows []storage.BenchmarkPageRow, benchmarks []string, p storage.BenchmarkListParams) error {
	// The series summaries keep each group's case and repository, which
	// determine its benchmark ID.
	if err := q.seriesSummaries(ctx); err != nil {
		return err
	}
	fingerprints, err := collectRows(ctx, q, `SELECT DISTINCT history_fingerprint FROM archive_series_catalog
WHERE md5(case_id||commit_repo_url) IN (SELECT unnest($1::VARCHAR[]))`, []any{benchmarks}, scanString)
	if err != nil {
		return err
	}
	if err := q.selectFacts(ctx, queryScope{Fingerprints: fingerprints}); err != nil {
		return err
	}
	const members = `br.benchmark_id IN (SELECT unnest($1::VARCHAR[]))`
	dimensions, err := referencedRows(ctx, q, `SELECT DISTINCT br.commit_id,br.hardware_id FROM benchmark_result br
WHERE br.error IS NULL AND br.commit_id IS NOT NULL AND `+members, []any{benchmarks}, "commit", "hardware")
	if err != nil {
		return err
	}
	type track struct {
		benchmark, machine string
		count              int64
	}
	tracks, err := collectRows(ctx, q, `SELECT br.benchmark_id,hw.name,count(*) FROM benchmark_result br
JOIN `+dimensions[0]+` c ON c.id=br.commit_id JOIN `+dimensions[1]+` hw ON hw.id=br.hardware_id
WHERE `+historyMembership+` AND `+members+`
AND ($2::TIMESTAMP IS NULL OR c."timestamp">=$2) AND ($3::TIMESTAMP IS NULL OR c."timestamp"<=$3)
GROUP BY br.benchmark_id,hw.name`, []any{benchmarks, p.ActiveSince, p.ActiveUntil}, func(row rowScanner) (out track, err error) {
		err = row.Scan(&out.benchmark, &out.machine, &out.count)
		return
	})
	if err != nil {
		return err
	}
	for i := range rows {
		rows[i].PointCount = 0
		for _, t := range tracks {
			if t.benchmark == rows[i].BenchmarkID && slices.Contains(rows[i].MachineNames, t.machine) {
				rows[i].PointCount += t.count
			}
		}
	}
	return nil
}

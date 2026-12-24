package columnar

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"go.kenn.io/benchdb/internal/storage"
)

// JSON extraction compares the boolean token, not the string "true". SQL NULL,
// missing keys, JSON null, and false all remain eligible for history.
const historyMembership = `br.error IS NULL
AND json_extract(br.change_annotations, '$.exclude_from_history') IS DISTINCT FROM 'true'::JSON
AND c.sha=c.fork_point_sha AND c."timestamp" IS NOT NULL`

const historyColumns = `br.id, br.history_fingerprint, br."timestamp", br.unit, br.mean,
br.data, br.run_tags, inf.tags, br.change_annotations, br.optional_benchmark_info, hw.hash, '' AS hardware_name,
c.sha, c.repository, c.message, c."timestamp" AS commit_timestamp`

const historyJoins = ` FROM benchmark_result br
JOIN info inf ON inf.id=br.info_id JOIN hardware hw ON hw.id=br.hardware_id
JOIN "commit" c ON c.id=br.commit_id `

func scanHistory(row rowScanner) (out storage.HistoryRow, err error) {
	err = row.Scan(&out.ID, &out.HistoryFingerprint, &out.Timestamp, &out.Unit, &out.Mean,
		denseFloats{&out.Data}, &out.RunTags, &out.InfoTags, &out.ChangeAnnotations, &out.OptionalBenchmarkInfo,
		&out.HardwareHash, &out.HardwareName, &out.CommitSha, &out.CommitRepository, &out.CommitMessage, &out.CommitTimestamp)
	return
}

func (s *Store) SelectHistoryForFingerprint(ctx context.Context, fingerprint string) ([]storage.HistoryRow, error) {
	return s.selectHistory(ctx, []string{fingerprint}, `br.history_fingerprint=$1`, fingerprint, nil, `ORDER BY c."timestamp",br.id`)
}

func (s *Store) SelectHistoryForFingerprintsAsOf(ctx context.Context, fingerprints []string, asOf time.Time) ([]storage.HistoryRow, error) {
	return s.selectHistory(ctx, fingerprints, `br.history_fingerprint IN (SELECT unnest($1::VARCHAR[]))`, fingerprints, &asOf,
		`ORDER BY br.history_fingerprint,c."timestamp",br.id`)
}

// selectHistory reads the history of the facts matching facts, whose only
// parameter, $1, is selected.
func (s *Store) selectHistory(ctx context.Context, fingerprints []string, facts string, selected any, asOf *time.Time, order string) (out []storage.HistoryRow, err error) {
	err = s.read(ctx, queryScope{Fingerprints: fingerprints}, func(ctx context.Context, q queryer) error {
		args := []any{selected}
		rows, err := referencedRows(ctx, q, `SELECT DISTINCT br.info_id,br.hardware_id,br.commit_id FROM benchmark_result br
WHERE br.error IS NULL AND br.commit_id IS NOT NULL AND `+facts, args, "info", "hardware", "commit")
		if err != nil {
			return err
		}
		where := historyMembership + ` AND ` + facts
		if asOf != nil {
			where += ` AND c."timestamp"<=$2`
			args = append(args, *asOf)
		}
		out, err = collectRows(ctx, q, `SELECT `+historyColumns+` FROM benchmark_result br
JOIN `+rows[0]+` inf ON inf.id=br.info_id
JOIN `+rows[1]+` hw ON hw.id=br.hardware_id
JOIN `+rows[2]+` c ON c.id=br.commit_id
WHERE `+where+` `+order, args, scanHistory)
		return err
	})
	return
}

// referencedRows returns, for each table, a source of only the rows that
// the facts selected by keys reference. Each column of keys holds IDs of the
// table in the same position. DuckDB does not pass join keys to the
// PostgreSQL extension, so a join with a live dimension view copies the
// whole table. Reading the keys first lets PostgreSQL fetch only those rows
// by primary key.
func referencedRows(ctx context.Context, q queryer, keys string, args []any, tables ...string) ([]string, error) {
	ids := make([][]string, len(tables))
	rows, err := q.QueryContext(ctx, keys, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make([]sql.NullString, len(tables))
	targets := make([]any, len(tables))
	for i := range values {
		targets[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		for i, value := range values {
			if value.Valid {
				ids[i] = append(ids[i], value.String)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, len(tables))
	for i, table := range tables {
		out[i] = postgresRows(table, ids[i])
	}
	return out, nil
}

// postgresRows reads the table's rows with the given IDs inside PostgreSQL,
// where the primary key index serves the lookup.
func postgresRows(table string, ids []string) string {
	slices.Sort(ids)
	ids = slices.Compact(ids)
	list := "NULL"
	if len(ids) > 0 {
		quoted := make([]string, len(ids))
		for i, id := range ids {
			quoted[i] = literal(id)
		}
		list = strings.Join(quoted, ",")
	}
	return `postgres_query('pg',` + literal(`SELECT * FROM public."`+table+`" WHERE id IN (`+list+`)`) + `)`
}

// SelectHistoryForBenchmark discovers the benchmark's series from the summary
// catalogs, which keep every group's case and repository, then reads only
// those series' facts. Hot rows need no discovery.
func (s *Store) SelectHistoryForBenchmark(ctx context.Context, benchmarkID string) (out []storage.BenchmarkHistoryRow, err error) {
	err = s.pinned(ctx, func(ctx context.Context, snapshot *ReadSnapshot) error {
		if err := snapshot.seriesSummaries(ctx); err != nil {
			return err
		}
		fingerprints, err := collectRows(ctx, snapshot, `SELECT DISTINCT history_fingerprint FROM archive_series_catalog
WHERE `+catalogBenchmarkID+`=$1`, []any{benchmarkID}, scanString)
		if err != nil {
			return err
		}
		if err := snapshot.selectFacts(ctx, queryScope{Fingerprints: fingerprints}); err != nil {
			return err
		}
		out, err = collectRows(ctx, snapshot, `SELECT br.id,br.history_fingerprint,br."timestamp",br.unit,br.mean,
br.data,br.run_tags,inf.tags,br.change_annotations,br.optional_benchmark_info,hw.hash,hw.name,
c.sha,c.repository,c.message,c."timestamp",br.benchmark_id,br.case_id,cs.name,cs.tags,
ctx.tags,hw.id,hw.type,br.commit_repo_url`+historyJoins+`
JOIN "case" cs ON cs.id=br.case_id JOIN context ctx ON ctx.id=br.context_id
WHERE `+historyMembership+` AND br.benchmark_id=$1
ORDER BY hw.name,br.history_fingerprint,c."timestamp",br.id`, []any{benchmarkID}, scanBenchmarkHistory)
		return err
	})
	return
}

func scanBenchmarkHistory(row rowScanner) (out storage.BenchmarkHistoryRow, err error) {
	err = row.Scan(&out.ID, &out.HistoryFingerprint, &out.Timestamp, &out.Unit, &out.Mean,
		denseFloats{&out.Data}, &out.RunTags, &out.InfoTags, &out.ChangeAnnotations, &out.OptionalBenchmarkInfo,
		&out.HardwareHash, &out.HardwareName, &out.CommitSha, &out.CommitRepository, &out.CommitMessage,
		&out.CommitTimestamp, &out.BenchmarkID, &out.CaseID, &out.CaseName, &out.CaseTags,
		&out.ContextTags, &out.HardwareID, &out.HardwareType, &out.Repository)
	return
}

func (s *Store) SelectSeriesMembers(ctx context.Context, p storage.SeriesMembersParams) (out []storage.HistoryRow, err error) {
	var throughTimestamp *time.Time
	var throughID *string
	if p.Through != nil {
		throughTimestamp, throughID = &p.Through.CommitTimestamp, &p.Through.ResultID
	}
	err = s.read(ctx, queryScope{Fingerprints: p.Fingerprints}, func(ctx context.Context, q queryer) error {
		rows, err := referencedRows(ctx, q, `SELECT DISTINCT br.hardware_id,br.commit_id FROM benchmark_result br
WHERE br.error IS NULL AND br.history_fingerprint IN (SELECT unnest($1::VARCHAR[]))`, []any{p.Fingerprints}, "hardware", "commit")
		if err != nil {
			return err
		}
		out, err = collectRows(ctx, q, `WITH members AS (
SELECT br.id,br.history_fingerprint,br."timestamp",br.unit,br.mean,br.data,
NULL::VARCHAR AS run_tags,NULL::VARCHAR AS info_tags,br.change_annotations,br.optional_benchmark_info,hw.hash AS hardware_hash,
hw.name AS hardware_name,c.sha AS commit_sha,c.repository AS commit_repository,
c.message AS commit_message,c."timestamp" AS commit_timestamp,
row_number() OVER (PARTITION BY br.history_fingerprint ORDER BY c."timestamp" DESC,br.id DESC) AS position
FROM benchmark_result br JOIN `+rows[0]+` hw ON hw.id=br.hardware_id JOIN `+rows[1]+` c ON c.id=br.commit_id
WHERE `+historyMembership+`
AND br.history_fingerprint IN (SELECT unnest($1::VARCHAR[]))
AND ($2::TIMESTAMP IS NULL OR c."timestamp">=$2)
AND ($3::TIMESTAMP IS NULL OR c."timestamp"<=$3)
AND ($4::TIMESTAMP IS NULL OR (c."timestamp",br.id)<=($4::TIMESTAMP,$5::VARCHAR)))
SELECT id,history_fingerprint,"timestamp",unit,mean,data,run_tags,info_tags,change_annotations,optional_benchmark_info,
hardware_hash,hardware_name,commit_sha,commit_repository,commit_message,commit_timestamp
FROM members WHERE position<=256 ORDER BY history_fingerprint,commit_timestamp,id`,
			[]any{p.Fingerprints, p.ActiveSince, p.ActiveUntil, throughTimestamp, throughID}, scanHistory)
		return err
	})
	return
}

// SelectSeriesPriorBoundaries reads hot and archived facts, so a boundary
// that has moved to the archive still governs the series list's member tail.
func (s *Store) SelectSeriesPriorBoundaries(ctx context.Context, bounds []storage.SeriesBoundaryQuery) (out []storage.SeriesBoundary, err error) {
	if len(bounds) == 0 {
		return nil, nil
	}
	fingerprints := make([]string, len(bounds))
	timestamps := make([]string, len(bounds))
	ids := make([]string, len(bounds))
	for i, b := range bounds {
		fingerprints[i] = b.Fingerprint
		timestamps[i] = b.Before.CommitTimestamp.UTC().Format("2006-01-02 15:04:05.999999")
		ids[i] = b.Before.ResultID
	}
	err = s.read(ctx, queryScope{Fingerprints: fingerprints}, func(ctx context.Context, q queryer) error {
		commits, err := referencedRows(ctx, q, `SELECT DISTINCT br.commit_id FROM benchmark_result br
WHERE br.error IS NULL AND br.history_fingerprint IN (SELECT unnest($1::VARCHAR[]))
AND (json_extract(br.change_annotations,'$.begins_distribution_change')='true'::JSON
OR json_type(br.change_annotations,'$.baseline_override.value') IN ('BIGINT','UBIGINT','DOUBLE'))`, []any{fingerprints}, "commit")
		if err != nil {
			return err
		}
		out, err = collectRows(ctx, q, `WITH bounds AS (
SELECT unnest($1::VARCHAR[]) AS fingerprint, unnest($2::VARCHAR[])::TIMESTAMP AS before_timestamp,
unnest($3::VARCHAR[]) AS before_id),
candidates AS (
SELECT br.history_fingerprint,br.id,c."timestamp" AS commit_timestamp,br.unit,br.change_annotations,
row_number() OVER (PARTITION BY br.history_fingerprint ORDER BY c."timestamp" DESC,
CASE WHEN json_type(br.change_annotations,'$.baseline_override.value') IN ('BIGINT','UBIGINT','DOUBLE') THEN 0 ELSE 1 END,
br.id ASC) AS position
FROM benchmark_result br JOIN `+commits[0]+` c ON c.id=br.commit_id
JOIN bounds b ON b.fingerprint=br.history_fingerprint
WHERE `+historyMembership+`
AND (json_extract(br.change_annotations,'$.begins_distribution_change')='true'::JSON
OR json_type(br.change_annotations,'$.baseline_override.value') IN ('BIGINT','UBIGINT','DOUBLE'))
AND (c."timestamp",br.id)<(b.before_timestamp,b.before_id))
SELECT history_fingerprint,id,commit_timestamp,unit,change_annotations FROM candidates
WHERE position=1 ORDER BY history_fingerprint`, []any{fingerprints, timestamps, ids}, scanSeriesBoundary)
		return err
	})
	return
}

func scanSeriesBoundary(row rowScanner) (out storage.SeriesBoundary, err error) {
	err = row.Scan(&out.HistoryFingerprint, &out.ResultID, &out.CommitTimestamp, &out.Unit, &out.ChangeAnnotations)
	return
}

// SelectTrackHistory checks live commits and the mutation overlay again
// after pruning files. Catalog membership alone cannot qualify a point.
func (s *Store) SelectTrackHistory(ctx context.Context, p storage.TrackQuery) (out []storage.TrackRow, err error) {
	err = s.read(ctx, queryScope{Track: &p}, func(ctx context.Context, q queryer) error {
		const facts = `br.benchmark_id=$1 AND ($2::VARCHAR IS NULL OR br.commit_repo_url=$2)
AND br.unit IS NOT NULL AND ($3='' OR br.unit=$3)`
		args := []any{p.BenchmarkID, p.Repository, p.Unit}
		keys := "br.hardware_id,br.commit_id"
		tables := []string{"hardware", "commit"}
		if p.Unit != "" {
			keys += ",br.context_id"
			tables = append(tables, "context")
		}
		rows, err := referencedRows(ctx, q, "SELECT DISTINCT "+keys+" FROM benchmark_result br WHERE br.error IS NULL AND "+facts, args, tables...)
		if err != nil {
			return err
		}
		members := ` FROM benchmark_result br JOIN ` + rows[0] + ` hw ON hw.id=br.hardware_id
JOIN ` + rows[1] + ` c ON c.id=br.commit_id
WHERE ` + facts + ` AND ` + historyMembership + ` AND hw.name=$4 AND c."timestamp" BETWEEN $5 AND $6`
		args = append(args, p.Machine, p.Since, p.Until)
		if p.Unit == "" {
			out, err = collectRows(ctx, q, "SELECT DISTINCT br.unit"+members+" ORDER BY br.unit", args, func(row rowScanner) (r storage.TrackRow, e error) {
				e = row.Scan(&r.Unit)
				return
			})
			return err
		}
		var before *time.Time
		if p.Before.ResultID != "" {
			before = &p.Before.CommitTimestamp
		}
		args = append(args, before, p.Before.ResultID, p.Take)
		out, err = collectRows(ctx, q, `WITH page AS (
 SELECT br.id,br.run_id,br.hardware_id,br.history_fingerprint,c."timestamp" AS commit_time,br.unit,br.data,br.context_id`+members+`
 AND ($7::TIMESTAMP IS NULL OR (c."timestamp",br.id)<($7::TIMESTAMP,$8))
 ORDER BY c."timestamp" DESC,br.id DESC LIMIT $9)
SELECT p.id,p.run_id,p.hardware_id,p.history_fingerprint,p.commit_time,p.unit,p.data,ctx.tags
FROM page p JOIN `+rows[2]+` ctx ON ctx.id=p.context_id ORDER BY p.commit_time DESC,p.id DESC`, args, scanTrackPoint)
		return err
	})
	return
}

func scanTrackPoint(row rowScanner) (r storage.TrackRow, err error) {
	err = row.Scan(&r.ResultID, &r.RunID, &r.HardwareID, &r.HistoryFingerprint, &r.CommitTimestamp, &r.Unit, denseFloats{&r.Data}, &r.ContextTags)
	return
}

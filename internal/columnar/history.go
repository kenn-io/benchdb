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

// lookbackColumns leaves out what only a history page shows. One report can
// read hundreds of thousands of these rows.
const lookbackColumns = `br.id, br.history_fingerprint, br."timestamp", br.unit, br.mean,
br.data, NULL::VARCHAR AS run_tags, NULL::VARCHAR AS info_tags, br.change_annotations, br.optional_benchmark_info,
hw.hash, '' AS hardware_name, c.sha, c.repository, '' AS message, c."timestamp" AS commit_timestamp`

func scanHistory(row rowScanner) (out storage.HistoryRow, err error) {
	err = row.Scan(&out.ID, &out.HistoryFingerprint, &out.Timestamp, &out.Unit, &out.Mean,
		denseFloats{&out.Data}, &out.RunTags, &out.InfoTags, &out.ChangeAnnotations, &out.OptionalBenchmarkInfo,
		&out.HardwareHash, &out.HardwareName, &out.CommitSha, &out.CommitRepository, &out.CommitMessage, &out.CommitTimestamp)
	return
}

func (s *Store) SelectHistoryForFingerprint(ctx context.Context, fingerprint string) ([]storage.HistoryRow, error) {
	return s.selectHistory(ctx, historyColumns, []string{fingerprint}, `br.history_fingerprint=$1`, fingerprint, nil, `ORDER BY c."timestamp",br.id`)
}

func (s *Store) SelectHistoryForFingerprintsAsOf(ctx context.Context, fingerprints []string, asOf time.Time) ([]storage.HistoryRow, error) {
	return s.selectHistory(ctx, lookbackColumns, fingerprints, `br.history_fingerprint IN (SELECT unnest($1::VARCHAR[]))`, fingerprints, &asOf,
		`ORDER BY br.history_fingerprint,c."timestamp",br.id`)
}

// selectHistory reads the history of the facts matching facts, whose only
// parameter, $1, is selected.
func (s *Store) selectHistory(ctx context.Context, columns string, fingerprints []string, facts string, selected any, asOf *time.Time, order string) (out []storage.HistoryRow, err error) {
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
		out, err = collectRows(ctx, q, `SELECT `+columns+` FROM benchmark_result br
JOIN `+rows[0]+` inf ON inf.id=br.info_id
JOIN `+rows[1]+` hw ON hw.id=br.hardware_id
JOIN `+rows[2]+` c ON c.id=br.commit_id
WHERE `+where+` `+order, args, scanHistory)
		return err
	})
	return
}

// SelectTrendSeries finds the series in the summaries and among the hot results.
// It opens no archived facts, so an archived series whose only member in the
// time bounds left history can be listed too.
func (s *Store) SelectTrendSeries(ctx context.Context, p storage.TrendSeriesParams) (out []storage.TrendSeriesRow, err error) {
	err = s.pinned(ctx, func(ctx context.Context, q *ReadSnapshot) error {
		if err := q.seriesSummaries(ctx); err != nil {
			return err
		}
		if err := q.staleSeries(ctx); err != nil {
			return err
		}
		if err := q.selectFacts(ctx, queryScope{}); err != nil {
			return err
		}
		commits, err := referencedRows(ctx, q, `SELECT DISTINCT commit_id FROM benchmark_result
WHERE commit_repo_url=$1 AND error IS NULL AND commit_id IS NOT NULL`, []any{p.Repository}, "commit")
		if err != nil {
			return err
		}
		// A changed or stale summary's times say nothing, so its series stay in.
		series := `SELECT DISTINCT found.history_fingerprint,hw.name AS hardware_name,hw.hash AS hardware_hash,found.case_id,found.context_id FROM (
SELECT history_fingerprint,case_id,context_id,hardware_id FROM archive_series_catalog
WHERE commit_repo_url=$1 AND ((point_count>0 AND ($3::TIMESTAMP IS NULL OR commit_timestamp>=$3)
AND ($4::TIMESTAMP IS NULL OR first_commit_timestamp<=$4)) OR history_fingerprint IN (` + affectedSeriesSQL + `))
UNION ALL SELECT br.history_fingerprint,br.case_id,br.context_id,br.hardware_id FROM benchmark_result br
JOIN ` + commits[0] + ` c ON c.id=br.commit_id WHERE br.commit_repo_url=$1 AND ` + historyMembership + `
AND ($3::TIMESTAMP IS NULL OR c."timestamp">=$3) AND ($4::TIMESTAMP IS NULL OR c."timestamp"<=$4)) found JOIN hardware hw ON hw.id=found.hardware_id
WHERE $2::VARCHAR[] IS NULL OR hw.name IN (SELECT unnest($2::VARCHAR[]))`
		args := []any{p.Repository, p.Machines, p.Since, p.Until}
		rows, err := referencedRows(ctx, q, `SELECT DISTINCT case_id,context_id FROM (`+series+`)`, args, "case", "context")
		if err != nil {
			return err
		}
		out, err = collectRows(ctx, q, `SELECT s.history_fingerprint,s.hardware_name,s.hardware_hash,cs.name,cs.tags,ctx.tags FROM (`+series+`) s
JOIN `+rows[0]+` cs ON cs.id=s.case_id JOIN `+rows[1]+` ctx ON ctx.id=s.context_id
ORDER BY s.history_fingerprint`, args, func(row rowScanner) (out storage.TrendSeriesRow, err error) {
			err = row.Scan(&out.HistoryFingerprint, &out.HardwareName, &out.HardwareHash, &out.CaseName, &out.CaseTags, &out.ContextTags)
			return
		})
		return err
	})
	return
}

// SelectTrendRows picks the commits and then the series first, so measurements
// are read only for those that stay.
func (s *Store) SelectTrendRows(ctx context.Context, p storage.TrendRowsParams) (out storage.TrendRows, err error) {
	facts := `br.error IS NULL AND json_extract(br.change_annotations, '$.exclude_from_history') IS DISTINCT FROM 'true'::JSON
AND br.history_fingerprint IN (SELECT unnest($1::VARCHAR[]))`
	runTag := "''"
	if p.RunTag != "" {
		path := literal(jsonPath(p.RunTag))
		runTag = `json_extract_string(br.run_tags,` + path + `)`
		facts += ` AND json_type(br.run_tags,` + path + `) IN ('VARCHAR','BOOLEAN','UBIGINT','BIGINT','HUGEINT','DOUBLE')`
	}
	out.Rows = []storage.HistoryRow{}
	err = s.read(ctx, queryScope{Fingerprints: p.Fingerprints}, func(ctx context.Context, q queryer) error {
		rows, err := referencedRows(ctx, q, `SELECT DISTINCT br.commit_id FROM benchmark_result br
WHERE br.commit_id IS NOT NULL AND `+facts, []any{p.Fingerprints}, "commit")
		if err != nil {
			return err
		}
		commits, err := collectRows(ctx, q, `SELECT c.id FROM `+rows[0]+` c
WHERE c.sha=c.fork_point_sha AND c."timestamp" IS NOT NULL
AND ($1::TIMESTAMP IS NULL OR c."timestamp">=$1) AND ($2::TIMESTAMP IS NULL OR c."timestamp"<=$2)
ORDER BY c."timestamp" DESC,c.sha DESC LIMIT $3`, []any{p.Since, p.Until, p.Commits + 1}, scanString)
		if err != nil || len(commits) == 0 {
			return err
		}
		if len(commits) > p.Commits {
			out.OlderCommits, commits = true, commits[:p.Commits]
		}
		series, err := collectRows(ctx, q, `SELECT DISTINCT br.history_fingerprint FROM benchmark_result br
WHERE br.commit_id IN (SELECT unnest($2::VARCHAR[])) AND `+facts+` ORDER BY br.history_fingerprint LIMIT $3`,
			[]any{p.Fingerprints, commits, p.Series}, scanString)
		if err != nil {
			return err
		}
		out.Rows, err = collectRows(ctx, q, `SELECT br.id,br.history_fingerprint,br.unit,br.data,c.sha,string_split(c.message,chr(10))[1],c."timestamp",br."timestamp",`+runTag+`
FROM benchmark_result br JOIN `+postgresRows("commit", commits)+` c ON c.id=br.commit_id
WHERE `+facts+` ORDER BY br.history_fingerprint,c."timestamp",br.id`, []any{series},
			func(row rowScanner) (out storage.HistoryRow, err error) {
				err = row.Scan(&out.ID, &out.HistoryFingerprint, &out.Unit, denseFloats{&out.Data},
					&out.CommitSha, &out.CommitMessage, &out.CommitTimestamp, &out.Timestamp, &out.RunTag)
				return
			})
		return err
	})
	return
}

// jsonPath names one key of an object, whatever characters it has.
func jsonPath(key string) string {
	return `$."` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(key) + `"`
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
	source := metered(ctx, rows)
	for rows.Next() {
		if err := source.Scan(targets...); err != nil {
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

// dimensionTables are the tables whose rows a result names by ID.
var dimensionTables = []string{"case", "context", "info", "hardware", "commit"}

// referencedQuery completes a query over the results that facts selects. In
// template, @results stands for those results, and @case, @context, @info,
// @hardware, and @commit for only the rows of these tables that they reference.
// template is fixed text: a value in it could look like one of these names.
func referencedQuery(ctx context.Context, q queryer, template, facts string, args ...any) (string, error) {
	var tables, columns []string
	for _, table := range dimensionTables {
		if strings.Contains(template, "@"+table) {
			tables, columns = append(tables, table), append(columns, table+"_id")
		}
	}
	rows, err := referencedRows(ctx, q, `SELECT DISTINCT `+strings.Join(columns, ",")+` FROM (`+facts+`)`, args, tables...)
	if err != nil {
		return "", err
	}
	replace := []string{"@results", "(" + facts + ")"}
	for i, table := range tables {
		replace = append(replace, "@"+table, rows[i])
	}
	return strings.NewReplacer(replace...).Replace(template), nil
}

// readReferenced is readRows for a template that referencedQuery completes.
// facts and template take the same args.
func readReferenced[T any](ctx context.Context, s *Store, scope queryScope, facts, template string, args []any, scan func(rowScanner) (T, error)) (out []T, err error) {
	err = s.read(ctx, scope, func(ctx context.Context, q queryer) error {
		query, err := referencedQuery(ctx, q, template, facts, args...)
		if err != nil {
			return err
		}
		out, err = collectRows(ctx, q, query, args, scan)
		return err
	})
	return
}

// only returns the single row of a lookup by ID, or storage.ErrNotFound.
func only[T any](rows []T, err error) (T, error) {
	if err == nil && len(rows) == 0 {
		err = storage.ErrNotFound
	}
	if err != nil {
		var none T
		return none, err
	}
	return rows[0], nil
}

// postgresRows reads the table's rows with the given IDs inside PostgreSQL,
// where the primary key index serves the lookup.
func postgresRows(table string, ids []string) string {
	slices.Sort(ids)
	ids = slices.Compact(ids)
	return `postgres_query('pg',` + literal(`SELECT * FROM public."`+table+`" WHERE id IN (`+literalList(ids)+`)`) + `)`
}

// literalList returns the values for an IN list, which cannot be empty in SQL.
func literalList(values []string) string {
	if len(values) == 0 {
		return "NULL"
	}
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = literal(value)
	}
	return strings.Join(quoted, ",")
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
		query, err := referencedQuery(ctx, snapshot, `SELECT br.id,br.history_fingerprint,br."timestamp",br.unit,br.mean,
br.data,br.run_tags,inf.tags,br.change_annotations,br.optional_benchmark_info,hw.hash,hw.name,
c.sha,c.repository,c.message,c."timestamp",br.benchmark_id,br.case_id,cs.name,cs.tags,
ctx.tags,hw.id,hw.type,br.commit_repo_url FROM @results br
JOIN @info inf ON inf.id=br.info_id JOIN @hardware hw ON hw.id=br.hardware_id
JOIN @commit c ON c.id=br.commit_id
JOIN @case cs ON cs.id=br.case_id JOIN @context ctx ON ctx.id=br.context_id
WHERE `+historyMembership+`
ORDER BY hw.name,br.history_fingerprint,c."timestamp",br.id`,
			`SELECT * FROM benchmark_result WHERE error IS NULL AND commit_id IS NOT NULL AND benchmark_id=$1`, benchmarkID)
		if err != nil {
			return err
		}
		out, err = collectRows(ctx, snapshot, query, []any{benchmarkID}, scanBenchmarkHistory)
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

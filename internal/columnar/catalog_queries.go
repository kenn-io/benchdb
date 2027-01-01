package columnar

import (
	"context"
	"fmt"
	"strings"

	"go.kenn.io/benchdb/internal/storage"
)

const affectedSeriesSQL = `SELECT history_fingerprint FROM pg.public.result_mutation
UNION SELECT c.history_fingerprint FROM archive_series_catalog c
JOIN archive_stale_series s ON s.archive_path=c.archive_path`

const seriesGroupColumns = `history_fingerprint,case_id,context_id,hardware_id,commit_repo_url,
latest_result_id,commit_timestamp,first_commit_timestamp,point_count`

// seriesGroupsSQL summarizes the facts of source that match filter. It
// joins only the commits those facts reference.
func seriesGroupsSQL(ctx context.Context, q queryer, source, filter string) (string, error) {
	commits, err := referencedRows(ctx, q, `SELECT DISTINCT br.commit_id FROM (`+source+`) br WHERE `+filter, nil, "commit")
	if err != nil {
		return "", err
	}
	return `SELECT br.history_fingerprint,br.case_id,br.context_id,br.hardware_id,br.commit_repo_url,
arg_max(br.id,(c."timestamp",br.id)) AS latest_result_id,max(c."timestamp") AS commit_timestamp,
min(c."timestamp") AS first_commit_timestamp,count(*) AS point_count
FROM (` + source + `) br JOIN ` + commits[0] + ` c ON c.id=br.commit_id WHERE ` + historyMembership + ` AND ` + filter + `
GROUP BY br.history_fingerprint,br.case_id,br.context_id,br.hardware_id,br.commit_repo_url`, nil
}

func (s *Store) catalogSeriesPage(ctx context.Context, p storage.SeriesListParams) (out []storage.SeriesPageRow, err error) {
	out = []storage.SeriesPageRow{}
	err = s.pinned(ctx, func(ctx context.Context, snapshot *ReadSnapshot) error {
		// Summaries describe unaffected series. Mutated or stale series are
		// recomputed from their own facts; hot rows read no archive file.
		if err := snapshot.seriesSummaries(ctx); err != nil {
			return err
		}
		if err := snapshot.staleSeries(ctx); err != nil {
			return err
		}
		affected, err := collectRows(ctx, snapshot, `SELECT DISTINCT history_fingerprint FROM (`+affectedSeriesSQL+`)`, nil, scanString)
		if err != nil {
			return err
		}
		hot, err := s.engine.logicalSource(nil, true)
		if err != nil {
			return err
		}
		hotGroups, err := seriesGroupsSQL(ctx, snapshot, hot, "true")
		if err != nil {
			return err
		}
		groups := `SELECT ` + seriesGroupColumns + ` FROM archive_series_catalog
WHERE history_fingerprint NOT IN (` + affectedSeriesSQL + `) UNION ALL ` + hotGroups
		cold, err := snapshot.archivedFacts(ctx, queryScope{Fingerprints: affected})
		if err != nil {
			return err
		}
		if cold != "" {
			coldGroups, err := seriesGroupsSQL(ctx, snapshot, cold, `br.history_fingerprint IN (`+affectedSeriesSQL+`)`)
			if err != nil {
				return err
			}
			groups += ` UNION ALL ` + coldGroups
		}
		type selectedSeries struct {
			fingerprint, id string
			count           int64
		}
		name, tags := storage.SearchPatterns(p.Q)
		page, err := collectRows(ctx, snapshot, `WITH groups AS MATERIALIZED (`+groups+`), latest AS (
SELECT m.history_fingerprint,arg_max(m.latest_result_id,(m.commit_timestamp,m.latest_result_id)) AS id,
max(m.commit_timestamp) AS commit_timestamp
FROM groups m JOIN "case" cs ON cs.id=m.case_id JOIN hardware hw ON hw.id=m.hardware_id
WHERE m.point_count>0
AND ($1::VARCHAR IS NULL OR cs.name ILIKE $1 ESCAPE '!' OR replace(cs.tags::VARCHAR, '\\', chr(1)) ILIKE $7 ESCAPE '!')
AND ($2::VARCHAR IS NULL OR hw.name=$2) AND ($3::VARCHAR IS NULL OR m.commit_repo_url=$3)
GROUP BY m.history_fingerprint), page AS (
SELECT * FROM latest m WHERE $4::TIMESTAMP IS NULL OR (m.commit_timestamp,m.history_fingerprint)<($4::TIMESTAMP,$5::VARCHAR)
ORDER BY m.commit_timestamp DESC,m.history_fingerprint DESC LIMIT $6)
SELECT p.history_fingerprint,p.id,sum(g.point_count)::BIGINT FROM page p JOIN groups g ON g.history_fingerprint=p.history_fingerprint
GROUP BY p.history_fingerprint,p.id,p.commit_timestamp ORDER BY p.commit_timestamp DESC,p.history_fingerprint DESC`,
			[]any{name, p.Hardware, p.Repository, p.CursorTs, p.CursorFp, p.PageSize, tags}, func(row rowScanner) (out selectedSeries, err error) {
				err = row.Scan(&out.fingerprint, &out.id, &out.count)
				return
			})
		if err != nil || len(page) == 0 {
			return err
		}
		latestIDs := make([]string, len(page))
		ids := make([]string, len(page))
		values := make([]string, len(page))
		for i, item := range page {
			latestIDs[i] = item.id
			ids[i] = literal(item.id)
			values[i] = fmt.Sprintf("(%s,%s,%d::BIGINT)", literal(item.fingerprint), literal(item.id), item.count)
		}
		// Only the page's latest results carry measurements into the answer.
		if err := snapshot.selectFacts(ctx, queryScope{ResultIDs: latestIDs}); err != nil {
			return err
		}
		latest := `SELECT * FROM benchmark_result WHERE id IN (` + strings.Join(ids, ",") + `)`
		rows, err := referencedRows(ctx, snapshot, `SELECT commit_id,case_id,context_id,hardware_id FROM (`+latest+`)`, nil,
			"commit", "case", "context", "hardware")
		if err != nil {
			return err
		}
		out, err = collectRows(ctx, snapshot, `SELECT p.history_fingerprint,p.id,br."timestamp",c.sha,c."timestamp",br.commit_repo_url,
br.unit,br.data,p.point_count,cs.name,cs.tags,ctx.tags,hw.id,hw.name,hw.type,hw.hash
FROM (VALUES `+strings.Join(values, ",")+`) p(history_fingerprint,id,point_count)
JOIN (`+latest+`) br ON br.id=p.id
JOIN `+rows[0]+` c ON c.id=br.commit_id JOIN `+rows[1]+` cs ON cs.id=br.case_id
JOIN `+rows[2]+` ctx ON ctx.id=br.context_id JOIN `+rows[3]+` hw ON hw.id=br.hardware_id
ORDER BY c."timestamp" DESC,p.history_fingerprint DESC`, nil, scanSeriesPage)
		return err
	})
	return
}

func scanSeriesPage(row rowScanner) (out storage.SeriesPageRow, err error) {
	err = row.Scan(&out.HistoryFingerprint, &out.LatestResultID, &out.LatestResultTimestamp,
		&out.LatestCommitSha, &out.LatestCommitTimestamp, &out.CommitRepoUrl, &out.LatestUnit,
		denseFloats{&out.LatestData}, &out.PointCount, &out.CaseName, &out.CaseTags, &out.ContextTags,
		&out.HardwareID, &out.HardwareName, &out.HardwareType, &out.HardwareHash)
	return
}

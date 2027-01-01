package columnar

import (
	"context"
	"fmt"
	"slices"
	"time"

	"go.kenn.io/benchdb/internal/storage"
)

const ciRunColumns = `br.run_id,br.run_tags,br.run_reason,br.commit_repo_url,
c.id,c.sha,c.repository,c.parent,c.fork_point_sha,c."timestamp",c.message`

func scanCIRun(row rowScanner) (out storage.CIReportRunRow, err error) {
	err = row.Scan(&out.RunID, &out.RunTags, &out.RunReason, &out.CommitRepoURL, &out.CommitID,
		&out.CommitSha, &out.CommitRepository, &out.CommitParent, &out.CommitForkPointSha, &out.CommitTimestamp,
		&out.CommitMessage)
	return
}

// SelectCIReportRunsByCommits resolves the commits in PostgreSQL, then reads
// the files whose commit membership includes them.
func (s *Store) SelectCIReportRunsByCommits(ctx context.Context, repository string, shas []string) (out []storage.CIReportRunRow, err error) {
	err = s.pinned(ctx, func(ctx context.Context, snapshot *ReadSnapshot) error {
		query := `SELECT id FROM "commit" WHERE repository=` + literal(repository) + ` AND sha IN (` + literalList(shas) + `)`
		commits, err := collectRows(ctx, snapshot, `SELECT * FROM postgres_query('pg',`+literal(query)+`)`, nil, scanString)
		if err != nil {
			return err
		}
		if err := snapshot.selectFacts(ctx, queryScope{CommitIDs: commits}); err != nil {
			return err
		}
		out, err = collectRows(ctx, snapshot, `SELECT DISTINCT `+ciRunColumns+`
FROM benchmark_result br JOIN `+postgresRows("commit", commits)+` c ON c.id=br.commit_id
ORDER BY br.run_id,c.id`, nil, scanCIRun)
		return err
	})
	return
}

func (s *Store) SelectCIReportRunsByIDs(ctx context.Context, runIDs []string) ([]storage.CIReportRunRow, error) {
	return readReferenced(ctx, s, queryScope{RunIDs: runIDs}, `SELECT * FROM benchmark_result WHERE run_id IN (SELECT unnest($1::VARCHAR[]))`,
		`SELECT DISTINCT `+ciRunColumns+`
FROM @results br LEFT JOIN @commit c ON c.id=br.commit_id ORDER BY br.run_id`, []any{runIDs}, scanCIRun)
}

const ciCommitColumns = `id,sha,repository,parent,fork_point_sha,"timestamp",message`

func scanCICommit(row rowScanner) (out storage.CIReportCommitRow, err error) {
	err = row.Scan(&out.CommitID, &out.CommitSha, &out.Repository, &out.Parent, &out.ForkPointSha, &out.Timestamp, &out.Message)
	return
}

// Finalization must select baseline metadata from the same snapshot as facts.
// postgres_query keeps these indexed lookups in PostgreSQL, including recursion.
// Metadata reads select no facts, and outside finalization they use
// PostgreSQL without an analytical reader. There they skip the read budget: a
// report reads at most 20 commits per run, and the schema caps a message at 250
// characters.
func (s *Store) GetCIReportCommit(ctx context.Context, repository, sha string) (storage.CIReportCommitRow, error) {
	if s.snapshot == nil {
		return s.Store.GetCIReportCommit(ctx, repository, sha)
	}
	query := `SELECT ` + ciCommitColumns + ` FROM "commit" WHERE repository=` + literal(repository) + ` AND sha=` + literal(sha)
	return scanOne(ctx, s.snapshot, `SELECT * FROM postgres_query('pg',`+literal(query)+`)`, nil, scanCICommit)
}

func (s *Store) SelectLatestDefaultCommit(ctx context.Context, repository string) (storage.CIReportCommitRow, error) {
	if s.snapshot == nil {
		return s.Store.SelectLatestDefaultCommit(ctx, repository)
	}
	query := `SELECT ` + ciCommitColumns + ` FROM "commit" WHERE repository=` + literal(repository) + `
AND sha=fork_point_sha AND "timestamp" IS NOT NULL ORDER BY "timestamp" DESC,sha DESC LIMIT 1`
	return scanOne(ctx, s.snapshot, `SELECT * FROM postgres_query('pg',`+literal(query)+`)`, nil, scanCICommit)
}

func (s *Store) SelectCIReportBaselineAncestry(ctx context.Context, repository, sha string, limit int32) ([]storage.CIReportCommitRow, error) {
	if s.snapshot == nil {
		return s.Store.SelectCIReportBaselineAncestry(ctx, repository, sha, limit)
	}
	query := fmt.Sprintf(`WITH RECURSIVE ancestry AS (
SELECT id,sha,repository,parent,fork_point_sha,"timestamp",message,1 AS depth
FROM "commit" WHERE repository=%s AND sha=%s AND %d>0
UNION ALL
SELECT c.id,c.sha,c.repository,c.parent,c.fork_point_sha,c."timestamp",c.message,a.depth+1
FROM ancestry a JOIN "commit" c ON c.repository=a.repository AND c.sha=a.parent
WHERE a.depth<%d)
SELECT `+ciCommitColumns+` FROM ancestry ORDER BY depth`, literal(repository), literal(sha), limit, limit)
	return collectRows(ctx, s.snapshot, `SELECT * FROM postgres_query('pg',`+literal(query)+`)`, nil, scanCICommit)
}

func (s *Store) SelectCIReportDefaultBranchAncestryByTimestamp(
	ctx context.Context, repository string, beforeTimestamp time.Time, beforeSHA string, limit int32,
) ([]storage.CIReportCommitRow, error) {
	if s.snapshot == nil {
		return s.Store.SelectCIReportDefaultBranchAncestryByTimestamp(ctx, repository, beforeTimestamp, beforeSHA, limit)
	}
	ts := beforeTimestamp.UTC().Format("2006-01-02 15:04:05.999999")
	query := fmt.Sprintf(`SELECT `+ciCommitColumns+` FROM "commit" WHERE repository=%s
AND "timestamp" IS NOT NULL AND sha=fork_point_sha
AND ("timestamp",sha)<(TIMESTAMP %s,%s)
ORDER BY "timestamp" DESC,sha DESC LIMIT %d`,
		literal(repository), literal(ts), literal(beforeSHA), limit)
	return collectRows(ctx, s.snapshot, `SELECT * FROM postgres_query('pg',`+literal(query)+`)`, nil, scanCICommit)
}

func ciRunKeys(runs []storage.CIReportRunKey) ([]string, []string) {
	ids, commits := make([]string, len(runs)), make([]string, len(runs))
	for i, run := range runs {
		ids[i], commits[i] = run.RunID, run.CommitID
	}
	return ids, commits
}

func (s *Store) CountCIReportRows(ctx context.Context, runs []storage.CIReportRunKey) (int64, error) {
	ids, commits := ciRunKeys(runs)
	return readOne(ctx, s, queryScope{RunIDs: ids}, `WITH selected AS (
SELECT unnest($1::VARCHAR[]) AS run_id,unnest($2::VARCHAR[]) AS commit_id)
SELECT count(*) FROM benchmark_result br JOIN selected s ON s.run_id=br.run_id AND s.commit_id=br.commit_id`, []any{ids, commits}, scanCount)
}

func (s *Store) SelectCIReportCandidateRows(ctx context.Context, runs []storage.CIReportRunKey) ([]storage.CIReportCandidateRow, error) {
	ids, commits := ciRunKeys(runs)
	return readRows(ctx, s, queryScope{RunIDs: ids}, `WITH selected AS (
SELECT unnest($1::VARCHAR[]) AS run_id,unnest($2::VARCHAR[]) AS commit_id)
SELECT br.run_id,br.commit_id,br.history_fingerprint,max(br."timestamp"),
max(CASE WHEN br.error IS NULL THEN br."timestamp" END)
FROM benchmark_result br JOIN selected s ON s.run_id=br.run_id AND s.commit_id=br.commit_id
GROUP BY br.run_id,br.commit_id,br.history_fingerprint
ORDER BY br.run_id,br.commit_id,br.history_fingerprint`, []any{ids, commits}, func(row rowScanner) (out storage.CIReportCandidateRow, err error) {
		err = row.Scan(&out.RunID, &out.CommitID, &out.HistoryFingerprint, &out.ResultTimestamp, &out.UsableTimestamp)
		return
	})
}

func (s *Store) SelectCIReportRows(ctx context.Context, runs, baselineRuns []storage.CIReportRunKey) ([]storage.CIReportResultRow, error) {
	ids, commits := ciRunKeys(runs)
	baselineIDs, baselineCommits := ciRunKeys(baselineRuns)
	// Carry only selected runs' payloads into the dimension joins. Joining
	// selected IDs back to the archive lets remote cardinality estimates turn
	// a small report into a payload hash build over every archived result.
	const facts = `SELECT * FROM benchmark_result WHERE (run_id,commit_id) IN (
SELECT (unnest($1::VARCHAR[]),unnest($2::VARCHAR[])) UNION ALL SELECT (unnest($3::VARCHAR[]),unnest($4::VARCHAR[])))`
	return readReferenced(ctx, s, queryScope{RunIDs: append(slices.Clone(ids), baselineIDs...)}, facts, `WITH contenders AS (
SELECT unnest($1::VARCHAR[]) AS run_id,unnest($2::VARCHAR[]) AS commit_id),
baselines AS (SELECT unnest($3::VARCHAR[]) AS run_id,unnest($4::VARCHAR[]) AS commit_id),
contender_results AS MATERIALIZED (
SELECT br.id,br.run_id,br."timestamp",br.history_fingerprint,br.case_id,br.context_id,br.info_id,
br.hardware_id,br.commit_id,br.unit,br.data,br.error,br.change_annotations,br.optional_benchmark_info
FROM benchmark_result br JOIN contenders s ON s.run_id=br.run_id AND s.commit_id=br.commit_id),
baseline_members AS (
SELECT br.id,br.run_id,br."timestamp",br.history_fingerprint,br.case_id,br.context_id,br.info_id,
br.hardware_id,br.commit_id,br.unit,br.data,br.error,br.change_annotations,br.optional_benchmark_info
FROM benchmark_result br JOIN baselines s ON s.run_id=br.run_id AND s.commit_id=br.commit_id
WHERE br.history_fingerprint IN (SELECT history_fingerprint FROM contender_results)),
baseline_results AS (
SELECT member.* FROM (
SELECT arg_max(baseline_members,(error IS NULL,"timestamp",id)) AS member
FROM baseline_members GROUP BY run_id,commit_id,history_fingerprint)),
selected AS MATERIALIZED (SELECT *,0 AS side_order FROM contender_results UNION ALL SELECT *,1 AS side_order FROM baseline_results)
SELECT br.id,br.run_id,br."timestamp",br.history_fingerprint,cs.name,cs.tags,ctx.tags,inf.tags,
hw.id,hw.type,hw.name,hw.hash,c.id,c.sha,c.repository,c.parent,c.fork_point_sha,c."timestamp",
br.unit,br.data,br.error,br.change_annotations,br.optional_benchmark_info
FROM selected br
JOIN @case cs ON cs.id=br.case_id JOIN @context ctx ON ctx.id=br.context_id
JOIN @info inf ON inf.id=br.info_id JOIN @hardware hw ON hw.id=br.hardware_id
LEFT JOIN @commit c ON c.id=br.commit_id
ORDER BY br.side_order,br.run_id,br.history_fingerprint,br."timestamp",br.id`,
		[]any{ids, commits, baselineIDs, baselineCommits}, func(row rowScanner) (out storage.CIReportResultRow, err error) {
			err = row.Scan(&out.ResultID, &out.RunID, &out.ResultTimestamp, &out.HistoryFingerprint,
				&out.CaseName, &out.CaseTags, &out.ContextTags, &out.InfoTags, &out.HardwareID, &out.HardwareType,
				&out.HardwareName, &out.HardwareHash, &out.CommitID, &out.CommitSha, &out.CommitRepository,
				&out.CommitParent, &out.CommitForkPointSha, &out.CommitTimestamp, &out.Unit,
				nullableFloats{&out.Data}, &out.Error, &out.ChangeAnnotations, &out.OptionalBenchmarkInfo)
			return
		})
}

// SelectRepositoryVerdictRuns discovers the repository's archived runs since
// the cutoff from the run summaries, then reads only those runs' facts. With
// historySince, it keeps only runs whose verdict read history committed at or
// after it, could not bound its baseline search, or is missing.
func (s *Store) SelectRepositoryVerdictRuns(ctx context.Context, repository string, since time.Time, historySince *time.Time) (out []string, err error) {
	err = s.pinned(ctx, func(ctx context.Context, snapshot *ReadSnapshot) error {
		if err := snapshot.runSummaries(ctx); err != nil {
			return err
		}
		runs, err := collectRows(ctx, snapshot, `SELECT DISTINCT run_id FROM archive_run_catalog
WHERE commit_repo_url=$1 AND last_result_at>=$2`, []any{repository, since}, scanString)
		if err != nil {
			return err
		}
		if err := snapshot.selectFacts(ctx, queryScope{RunIDs: runs}); err != nil {
			return err
		}
		query, err := referencedQuery(ctx, snapshot, `SELECT DISTINCT br.run_id FROM @results br LEFT JOIN @commit c ON c.id=br.commit_id
WHERE (c.id IS NULL OR c.sha IS DISTINCT FROM c.fork_point_sha)`,
			`SELECT * FROM benchmark_result WHERE commit_repo_url=$1 AND "timestamp">=$2`, repository, since)
		if err != nil {
			return err
		}
		if historySince != nil {
			unaffected := `SELECT run_id FROM run_verdict WHERE repository=` + literal(repository) + `
AND baseline_commit_ids IS NOT NULL
AND (history_until>=` + literal(historySince.UTC().Format("2006-01-02 15:04:05.999999")) + `::timestamp) IS NOT TRUE`
			query += ` AND br.run_id NOT IN (SELECT run_id FROM postgres_query('pg',` + literal(unaffected) + `))`
		}
		out, err = collectRows(ctx, snapshot, query, []any{repository, since}, scanString)
		return err
	})
	return
}

func (s *Store) SelectRunVerdictSubjects(ctx context.Context, runID string) ([]storage.RunVerdictSubject, error) {
	// The newest result of each repository comes first, so only its commit is read.
	return readReferenced(ctx, s, queryScope{RunIDs: []string{runID}}, `SELECT * FROM benchmark_result WHERE run_id=$1
QUALIFY row_number() OVER (PARTITION BY commit_repo_url ORDER BY "timestamp" DESC,id DESC)=1`,
		`SELECT br.commit_repo_url,c.sha,coalesce(c.sha=c.fork_point_sha,false),br."timestamp",br.id
FROM @results br LEFT JOIN @commit c ON c.id=br.commit_id ORDER BY br.commit_repo_url`, []any{runID}, func(row rowScanner) (out storage.RunVerdictSubject, err error) {
			err = row.Scan(&out.Repository, &out.CommitSHA, &out.DefaultBranch, &out.LastResultAt, &out.LastResultID)
			return
		})
}

func (s *Store) SelectCommitVerdictSubjects(ctx context.Context, commitID string) ([]storage.CommitVerdictSubject, error) {
	return readRows(ctx, s, queryScope{CommitIDs: []string{commitID}}, `SELECT DISTINCT run_id,benchmark_id,commit_repo_url FROM benchmark_result WHERE commit_id=$1`, []any{commitID}, func(row rowScanner) (out storage.CommitVerdictSubject, err error) {
		err = row.Scan(&out.RunID, &out.BenchmarkID, &out.Repository)
		return
	})
}

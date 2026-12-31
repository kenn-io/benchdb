-- name: SelectHistoryForFingerprint :many
-- History membership, ported from history.py:get_history_for_fingerprint.
-- Membership requires non-errored results on the default branch
-- (sha == fork_point_sha), joined to a commit (the INNER JOIN drops results with
-- no commit), and joined to a commit with a non-null timestamp. Also selects
-- change_annotations, from which the service derives begins_distribution_change
-- for the rolling-statistics (zscorestats) computation in internal/stats.
--
-- This query and SelectHistoryForFingerprintsAsOf share one membership
-- definition; both require a non-null commit timestamp because the series is
-- time-ordered by it (a null would sort as the zero time and corrupt the
-- rolling-statistics window).
-- Results annotated exclude_from_history=true remain available for direct
-- comparisons but do not participate in history or its statistical distribution.
SELECT
  br.id,
  br.history_fingerprint,
  br."timestamp",
  br.unit,
  br.mean,
  br.data,
  br.run_tags,
  inf.tags AS info_tags,
  br.change_annotations,
  br.optional_benchmark_info,
  hw.hash AS hardware_hash,
  c.sha AS commit_sha,
  c.repository AS commit_repository,
  c.message AS commit_message,
  c."timestamp" AS commit_timestamp
FROM benchmark_result_local br
JOIN info inf ON inf.id = br.info_id
JOIN hardware hw ON hw.id = br.hardware_id
JOIN commit c ON c.id = br.commit_id
WHERE br.error IS NULL
  AND (br.change_annotations->'exclude_from_history') IS DISTINCT FROM 'true'::jsonb
  AND br.history_fingerprint = $1
  AND c.sha = c.fork_point_sha
  AND c."timestamp" IS NOT NULL
ORDER BY c."timestamp", br.id;

-- name: SelectHistoryForBenchmark :many
-- All directly comparable fingerprint segments for one logical benchmark.
-- Rolling statistics remain fingerprint-local in the service; this query only
-- brings those segments together for fleet presentation.
SELECT
  br.id,
  br.benchmark_id,
  br.history_fingerprint,
  br."timestamp",
  br.unit,
  br.mean,
  br.data,
  br.run_tags,
  i.tags AS info_tags,
  br.change_annotations,
  br.optional_benchmark_info,
  br.case_id,
  cs.name AS case_name,
  cs.tags AS case_tags,
  ctx.tags AS context_tags,
  hw.id AS hardware_id,
  hw.type AS hardware_type,
  hw.name AS hardware_name,
  hw.hash AS hardware_hash,
  br.commit_repo_url,
  c.sha AS commit_sha,
  c.repository AS commit_repository,
  c.message AS commit_message,
  c."timestamp" AS commit_timestamp
FROM benchmark_result_local br
JOIN "case" cs ON cs.id = br.case_id
JOIN context ctx ON ctx.id = br.context_id
JOIN info i ON i.id = br.info_id
JOIN hardware hw ON hw.id = br.hardware_id
JOIN commit c ON c.id = br.commit_id
WHERE br.benchmark_id = sqlc.arg('benchmark_id')
  AND br.error IS NULL
  AND (br.change_annotations->'exclude_from_history') IS DISTINCT FROM 'true'::jsonb
  AND c.sha = c.fork_point_sha
  AND c."timestamp" IS NOT NULL
ORDER BY hw.name, br.history_fingerprint, c."timestamp", br.id;

-- name: SelectHistoryForFingerprintsAsOf :many
-- The baseline-distribution windows for compare and CI reports: the same
-- default-branch membership as SelectHistoryForFingerprint for each requested
-- fingerprint, restricted to commits at or before a cutoff timestamp. The
-- timestamp cutoff approximates git ancestry (Phase-2; true ancestry is Phase
-- 4). Columns match SelectHistoryForFingerprint so both map to
-- storage.HistoryRow.
--
-- Postgres cannot estimate sha = fork_point_sha and, left alone, walks every
-- default-branch commit in every repository before the cutoff. The query starts
-- from the fingerprints' own results and looks each commit up by primary key;
-- OFFSET 0 keeps the planner from flattening the lookup back into a join.
SELECT
  br.id,
  br.history_fingerprint,
  br."timestamp",
  br.unit,
  br.mean,
  br.data,
  br.run_tags,
  inf.tags AS info_tags,
  br.change_annotations,
  br.optional_benchmark_info,
  hw.hash AS hardware_hash,
  c.sha AS commit_sha,
  c.repository AS commit_repository,
  c.message AS commit_message,
  c."timestamp" AS commit_timestamp
FROM benchmark_result_local br
JOIN info inf ON inf.id = br.info_id
JOIN hardware hw ON hw.id = br.hardware_id
JOIN LATERAL (
  SELECT dc.sha, dc.repository, dc.message, dc."timestamp"
  FROM commit dc
  WHERE dc.id = br.commit_id
    AND dc.sha = dc.fork_point_sha
    AND dc."timestamp" IS NOT NULL
    AND dc."timestamp" <= sqlc.arg('as_of')
  OFFSET 0
) c ON true
WHERE br.history_fingerprint = ANY(sqlc.arg('history_fingerprints')::text[])
  AND br.error IS NULL
  AND (br.change_annotations->'exclude_from_history') IS DISTINCT FROM 'true'::jsonb
ORDER BY br.history_fingerprint, c."timestamp", br.id;

-- name: SelectTrendSeries :many
-- The series with a history member on the machines, or on any without a list,
-- within the time bounds. It reads no measurements.
SELECT DISTINCT br.history_fingerprint, hw.name AS hardware_name, hw.hash AS hardware_hash, cs.name AS case_name, cs.tags AS case_tags, ctx.tags AS context_tags
FROM benchmark_result_local br
JOIN hardware hw ON hw.id = br.hardware_id
JOIN "case" cs ON cs.id = br.case_id
JOIN context ctx ON ctx.id = br.context_id
JOIN commit c ON c.id = br.commit_id
WHERE br.commit_repo_url = sqlc.arg('repository')
  AND (sqlc.narg('machines')::text[] IS NULL OR hw.name = ANY(sqlc.narg('machines')::text[]))
  AND br.error IS NULL
  AND (br.change_annotations->'exclude_from_history') IS DISTINCT FROM 'true'::jsonb
  AND c.sha = c.fork_point_sha
  AND c."timestamp" IS NOT NULL
  AND (sqlc.narg('since')::timestamp IS NULL OR c."timestamp" >= sqlc.narg('since'))
  AND (sqlc.narg('until')::timestamp IS NULL OR c."timestamp" <= sqlc.narg('until'))
ORDER BY br.history_fingerprint;

-- name: SelectTrendRows :many
-- The history members of the requested fingerprints at their newest commits,
-- for one shared commit axis. Membership matches SelectHistoryForFingerprintsAsOf.
-- The commits are ranked on ids alone, so measurements are read only for the
-- commits and the series that stay. older_commits tells whether the range has
-- more commits.
WITH members AS (
  SELECT br.id, br.history_fingerprint, c.sha, c.message, c."timestamp" AS commit_timestamp
  FROM benchmark_result_local br
  JOIN LATERAL (
    SELECT dc.sha, split_part(dc.message, E'\n', 1) AS message, dc."timestamp"
    FROM commit dc
    WHERE dc.id = br.commit_id
      AND dc.sha = dc.fork_point_sha
      AND dc."timestamp" IS NOT NULL
      AND (sqlc.narg('since')::timestamp IS NULL OR dc."timestamp" >= sqlc.narg('since'))
      AND (sqlc.narg('until')::timestamp IS NULL OR dc."timestamp" <= sqlc.narg('until'))
    OFFSET 0
  ) c ON true
  WHERE br.history_fingerprint = ANY(sqlc.arg('history_fingerprints')::text[])
    AND br.error IS NULL
    AND (br.change_annotations->'exclude_from_history') IS DISTINCT FROM 'true'::jsonb
    AND (sqlc.arg('run_tag')::text = '' OR jsonb_typeof(br.run_tags->sqlc.arg('run_tag')::text) IN ('string', 'number', 'boolean'))
), ranked AS (
  SELECT id, history_fingerprint, sha, message, commit_timestamp,
    dense_rank() OVER (ORDER BY commit_timestamp DESC, sha COLLATE "C" DESC) AS newest
  FROM members
), kept AS (
  SELECT DISTINCT history_fingerprint
  FROM ranked
  WHERE newest <= sqlc.arg('commits')::bigint
  ORDER BY history_fingerprint
  LIMIT sqlc.arg('series')::bigint
)
SELECT
  br.id,
  br.history_fingerprint,
  br.unit,
  br.data,
  r.sha AS commit_sha,
  r.message AS commit_message,
  r.commit_timestamp,
  br."timestamp",
  (CASE WHEN sqlc.arg('run_tag')::text = '' THEN '' ELSE COALESCE(br.run_tags->>sqlc.arg('run_tag')::text, '') END)::text AS run_tag,
  EXISTS (SELECT 1 FROM ranked o WHERE o.newest > sqlc.arg('commits')::bigint) AS older_commits
FROM ranked r
JOIN benchmark_result_local br ON br.id = r.id
WHERE r.newest <= sqlc.arg('commits')::bigint
  AND r.history_fingerprint IN (SELECT history_fingerprint FROM kept)
ORDER BY br.history_fingerprint, r.commit_timestamp, br.id;

-- name: SelectTrackHistory :many
-- Discovery and points use the same membership, including the live commit
-- date. The empty-unit branch projects only distinct unit names.
WITH eligible AS NOT MATERIALIZED (
  SELECT br.id, br.run_id, br.hardware_id, br.history_fingerprint, br.context_id, br.unit, br.data,
         c."timestamp" AS commit_time
  FROM benchmark_result_local br
  JOIN hardware hw ON hw.id = br.hardware_id
  JOIN commit c ON c.id = br.commit_id
  WHERE br.benchmark_id = sqlc.arg('benchmark_id') AND hw.name = sqlc.arg('machine')
    AND (sqlc.narg('repository')::text IS NULL OR br.commit_repo_url = sqlc.narg('repository'))
    AND br.error IS NULL AND br.unit IS NOT NULL
    AND (br.change_annotations->'exclude_from_history') IS DISTINCT FROM 'true'::jsonb
    AND c.sha = c.fork_point_sha
    AND c."timestamp" BETWEEN sqlc.arg('since')::timestamp AND sqlc.arg('until')::timestamp
), page AS (
  SELECT * FROM eligible
  WHERE sqlc.arg('selected_unit')::text <> '' AND unit = sqlc.arg('selected_unit')
    AND (sqlc.narg('before_time')::timestamp IS NULL OR
      (commit_time, id) < (sqlc.narg('before_time'), sqlc.arg('before_id')::text))
  ORDER BY commit_time DESC, id DESC LIMIT sqlc.arg('take')
)
SELECT p.id, p.run_id, p.hardware_id, p.history_fingerprint, p.commit_time, p.unit, p.data, ctx.tags
FROM page p JOIN context ctx ON ctx.id = p.context_id
UNION ALL
SELECT DISTINCT '', '', '', '', NULL::timestamp, unit, NULL::numeric[], NULL::jsonb
FROM eligible WHERE sqlc.arg('selected_unit')::text = ''
ORDER BY commit_time DESC, id DESC, unit;

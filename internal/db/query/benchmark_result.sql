-- name: InsertBenchmarkResult :one
INSERT INTO benchmark_result (
  id, case_id, context_id, info_id, hardware_id,
  run_id, run_tags, run_reason, commit_id, commit_repo_url, history_fingerprint,
  "timestamp", unit, time_unit, batch_id, iterations, error,
  data, times, mean, min, max, median, q1, q3, stdev, iqr,
  validation, optional_benchmark_info, change_annotations,
  submission_key, submission_payload_sha256
)
VALUES (
  $1, $2, $3, $4, $5,
  $6, $7, $8, $9, $10, $11,
  $12, $13, $14, $15, $16, $17,
  $18, $19, $20, $21, $22, $23, $24, $25, $26, $27,
  $28, $29, $30, $31, $32
)
RETURNING id;

-- name: CountBenchmarkResults :one
SELECT coalesce(sum(result_count), 0)::bigint FROM run_membership;

-- name: GetBenchmarkResultByID :one
SELECT
  id, case_id, context_id, info_id, hardware_id,
  run_id, run_tags, run_reason, commit_id, commit_repo_url, history_fingerprint,
  "timestamp", unit, time_unit, batch_id, iterations, error,
  data, times, mean, min, max, median, q1, q3, stdev, iqr,
  validation, optional_benchmark_info, change_annotations,
  submission_key, submission_payload_sha256
FROM benchmark_result_local
WHERE id = $1;

-- name: GetBenchmarkResultBySubmissionKey :one
SELECT result_id AS id, run_id, history_fingerprint, payload_sha256
FROM result_submission
WHERE submission_key = $1;

-- name: GetBenchmarkResultDetail :one
-- The persisted result joined to its related entities, for the result-detail
-- read endpoint. Case/context/info/hardware are NOT NULL FKs (INNER JOIN); the
-- commit is optional (LEFT JOIN), so its columns are null for a commitless result.
SELECT
  br.id, br.run_id, br.run_tags, br.run_reason, br.batch_id,
  br."timestamp", br.commit_repo_url, br.history_fingerprint,
  br.unit, br.time_unit, br.iterations, br.error, br.data, br.times,
  br.mean, br.min, br.max, br.median, br.q1, br.q3, br.stdev, br.iqr,
  br.validation, br.optional_benchmark_info, br.change_annotations,
  cs.id AS case_id,
  cs.name AS case_name,
  cs.tags AS case_tags,
  ctx.tags AS context_tags,
  inf.tags AS info_tags,
  hw.id AS hardware_id,
  hw.type AS hardware_type,
  hw.name AS hardware_name,
  hw.hash AS hardware_hash,
  c.id AS commit_id,
  c.sha AS commit_sha,
  c.repository AS commit_repository,
  c.message AS commit_message,
  c."timestamp" AS commit_timestamp,
  coalesce(c.sha = c.fork_point_sha, false)::boolean AS commit_is_default_branch
FROM benchmark_result_local br
JOIN "case" cs ON cs.id = br.case_id
JOIN context ctx ON ctx.id = br.context_id
JOIN info inf ON inf.id = br.info_id
JOIN hardware hw ON hw.id = br.hardware_id
LEFT JOIN commit c ON c.id = br.commit_id
WHERE br.id = $1;

-- name: SelectBenchmarkResults :many
-- Minimal list/search: optional run_id/batch_id/run_reason/timestamp filters, cursor
-- pagination by UUIDv7 id (DESC, newest first), capped by page_size. The cursor
-- is the previous page's smallest id; id < cursor walks to older rows.
-- Note: the benchmark_result id/run_reason indexes are partial (predicated on a
-- timestamp lower bound from the frozen schema), so an unfiltered ORDER BY id DESC
-- falls back to a full scan; a timestamp filter lets the planner use them.
SELECT
  br.id,
  br.run_id,
  br.run_reason,
  br.run_tags,
  br.batch_id,
  br."timestamp",
  br.unit,
  br.data,
  br.error,
  br.history_fingerprint,
  br.commit_repo_url,
  cs.name AS case_name,
  cs.tags AS case_tags,
  c.sha AS commit_sha,
  c.repository AS commit_repository,
  c.message AS commit_message,
  c.author_name AS commit_author_name,
  c.author_login AS commit_author_login,
  c.author_avatar AS commit_author_avatar,
  c."timestamp" AS commit_timestamp,
  coalesce(c.sha = c.fork_point_sha, false)::boolean AS commit_is_default_branch
FROM benchmark_result_local br
JOIN "case" cs ON cs.id = br.case_id
LEFT JOIN commit c ON c.id = br.commit_id
WHERE (sqlc.narg('run_id')::text IS NULL OR br.run_id = sqlc.narg('run_id'))
  AND (sqlc.narg('batch_id')::text IS NULL OR br.batch_id = sqlc.narg('batch_id'))
  AND (sqlc.narg('run_reason')::text IS NULL OR br.run_reason = sqlc.narg('run_reason'))
  AND (sqlc.narg('earliest')::timestamp IS NULL OR br."timestamp" >= sqlc.narg('earliest'))
  AND (sqlc.narg('latest')::timestamp IS NULL OR br."timestamp" <= sqlc.narg('latest'))
  AND (sqlc.narg('cursor')::text IS NULL OR br.id < sqlc.narg('cursor'))
ORDER BY br.id DESC
LIMIT sqlc.arg('page_size');

-- name: SelectRecentRunCandidates :many
-- Separate global and repository scans expose their respective timestamp indexes.
-- The cursor skips a complete (timestamp, run_id, commit_repo_url) group,
-- including repetitions split across batches: they all belong to the entry
-- already seen by the caller.
SELECT run_id, commit_repo_url, "timestamp" FROM (
  (SELECT run_id, commit_repo_url, "timestamp"
   FROM benchmark_result_local
   WHERE sqlc.narg('repository')::text IS NULL
     AND ("timestamp", run_id, commit_repo_url) < (
       coalesce(sqlc.narg('cursor_timestamp')::timestamp, 'infinity'::timestamp),
       coalesce(sqlc.narg('cursor_run_id')::text, ''),
       coalesce(sqlc.narg('cursor_repository')::text, '')
     )
   ORDER BY "timestamp" DESC, run_id DESC, commit_repo_url DESC
   LIMIT sqlc.arg('batch_size'))
  UNION ALL
  (SELECT run_id, commit_repo_url, "timestamp"
   FROM benchmark_result_local
   WHERE sqlc.narg('repository')::text IS NOT NULL
     AND commit_repo_url = sqlc.narg('repository')::text
     AND ("timestamp", run_id, commit_repo_url) < (
       coalesce(sqlc.narg('cursor_timestamp')::timestamp, 'infinity'::timestamp),
       coalesce(sqlc.narg('cursor_run_id')::text, ''),
       coalesce(sqlc.narg('cursor_repository')::text, '')
     )
   ORDER BY "timestamp" DESC, run_id DESC, commit_repo_url DESC
   LIMIT sqlc.arg('batch_size'))
) candidates
ORDER BY "timestamp" DESC, run_id DESC, commit_repo_url DESC;

-- name: SelectRecentRuns :many
-- Search all history before pagination so older commits remain discoverable.
-- Group by (run_id, commit_repo_url) so a run that submits results for more
-- than one repository shows each repository and its verdict independently.
-- Aggregate result counts only for the selected pairs. The attention filter
-- pages over stored verdicts instead of the result table.
WITH matching_commits AS MATERIALIZED (
  SELECT c.id FROM commit c
  WHERE sqlc.arg('search')::text <> ''
    AND (rtrim(c.repository, '/') || '/commit/' || c.sha) ILIKE
      '%' || replace(replace(replace(sqlc.arg('search')::text, '!', '!!'), '%', '!%'), '_', '!_') || '%' ESCAPE '!'
),
matching_runs AS MATERIALIZED (
  SELECT DISTINCT br.run_id, br.commit_repo_url
  FROM benchmark_result_local br
  WHERE br.commit_id IN (SELECT id FROM matching_commits)
    AND (sqlc.narg('repository')::text IS NULL OR br.commit_repo_url = sqlc.narg('repository')::text)
),
-- Search and attention filters select (run_id, repository) pairs before
-- aggregating their results. For a ref, calculate recency per matching pair
-- through its run_id index.
candidate_runs AS (
  SELECT v.run_id, v.repository AS commit_repo_url, v.last_result_at
  FROM run_verdict v
  WHERE sqlc.arg('needs_attention')::boolean
    AND v.needs_attention
    AND (sqlc.narg('repository')::text IS NULL OR v.repository = sqlc.narg('repository')::text)
    AND (sqlc.arg('search')::text = '' OR EXISTS (
      SELECT 1 FROM matching_runs mr
      WHERE mr.run_id = v.run_id AND mr.commit_repo_url = v.repository
    ))
  UNION ALL
  SELECT mr.run_id, mr.commit_repo_url, latest.last_result_at
  FROM matching_runs mr
  CROSS JOIN LATERAL (
    SELECT max(br."timestamp") AS last_result_at
    FROM benchmark_result_local br
    WHERE br.run_id = mr.run_id
      AND br.commit_repo_url = mr.commit_repo_url
  ) latest
  WHERE sqlc.arg('search')::text <> ''
    AND NOT sqlc.arg('needs_attention')::boolean
),
selected_runs AS MATERIALIZED (
  SELECT r.run_id, p.commit_repo_url
  FROM unnest(sqlc.arg('recent_run_ids')::text[]) WITH ORDINALITY AS r(run_id, ord)
  JOIN unnest(sqlc.arg('recent_repositories')::text[]) WITH ORDINALITY AS p(commit_repo_url, ord)
    ON p.ord = r.ord
  WHERE sqlc.arg('search')::text = '' AND NOT sqlc.arg('needs_attention')::boolean
  UNION ALL
  (SELECT cr.run_id, cr.commit_repo_url
  FROM candidate_runs cr
  ORDER BY cr.last_result_at DESC, cr.run_id DESC, cr.commit_repo_url DESC
  LIMIT sqlc.arg('page_size')
  OFFSET sqlc.arg('offset_count'))
),
run_agg AS MATERIALIZED (
  SELECT
    br.run_id,
    br.commit_repo_url,
    min(br."timestamp")::timestamp AS first_result_at,
    max(br."timestamp")::timestamp AS last_result_at,
    count(*) AS result_count,
    count(*) FILTER (WHERE br.error IS NOT NULL) AS error_count,
    count(DISTINCT br.history_fingerprint) AS series_count,
    count(DISTINCT br.batch_id) FILTER (WHERE br.batch_id IS NOT NULL) AS batch_count,
    array_agg(DISTINCT h.name ORDER BY h.name)::text[] AS machine_names
  FROM selected_runs sr
  -- Keep each lookup on run_id. Flattening this subquery can scan the whole
  -- repository or intersect its large index again for every selected run.
  CROSS JOIN LATERAL (
    SELECT run_id, "timestamp", error, history_fingerprint, batch_id, hardware_id, commit_repo_url
    FROM benchmark_result_local
    WHERE run_id = sr.run_id
    OFFSET 0
  ) br
  JOIN hardware h ON h.id = br.hardware_id
  WHERE br.commit_repo_url = sr.commit_repo_url
  GROUP BY br.run_id, br.commit_repo_url
)
SELECT
  a.run_id,
  a.first_result_at,
  a.last_result_at,
  a.result_count,
  a.error_count,
  a.series_count,
  a.batch_count,
  a.machine_names,
  latest.id AS latest_result_id,
  latest.run_reason,
  latest.run_tags,
  latest_batch.batch_id AS latest_batch_id,
  latest.commit_repo_url,
  c.sha AS commit_sha,
  c.repository AS commit_repository,
  c.message AS commit_message,
  c.author_name AS commit_author_name,
  c.author_login AS commit_author_login,
  c.author_avatar AS commit_author_avatar,
  c."timestamp" AS commit_timestamp,
  coalesce(c.sha = c.fork_point_sha, false)::boolean AS commit_is_default_branch
FROM run_agg a
JOIN LATERAL (
  SELECT br.id, br.run_reason, br.run_tags, br.commit_repo_url, br.commit_id, br."timestamp"
  FROM (
    SELECT id, run_reason, run_tags, commit_repo_url, commit_id, "timestamp"
    FROM benchmark_result_local
    WHERE run_id = a.run_id
    OFFSET 0
  ) br
  WHERE br.commit_repo_url = a.commit_repo_url
  ORDER BY br."timestamp" DESC, br.id DESC
  LIMIT 1
) latest ON true
-- The latest result can have no batch while earlier ones do.
LEFT JOIN LATERAL (
  SELECT br.batch_id
  FROM (
    SELECT id, batch_id, commit_repo_url, "timestamp"
    FROM benchmark_result_local
    WHERE run_id = a.run_id
    OFFSET 0
  ) br
  WHERE br.batch_id IS NOT NULL
    AND br.commit_repo_url = a.commit_repo_url
  ORDER BY br."timestamp" DESC, br.id DESC
  LIMIT 1
) latest_batch ON true
LEFT JOIN commit c ON c.id = latest.commit_id
ORDER BY a.last_result_at DESC, a.run_id DESC, a.commit_repo_url DESC;

-- name: SelectCIReportRunsByCommits :many
SELECT
  br.run_id,
  br.run_tags,
  br.run_reason,
  br.commit_repo_url,
  c.id AS commit_id,
  c.sha AS commit_sha,
  c.repository AS commit_repository,
  c.parent AS commit_parent,
  c.fork_point_sha AS commit_fork_point_sha,
  c."timestamp" AS commit_timestamp,
  c.message AS commit_message
FROM benchmark_result_local br
JOIN commit c ON c.id = br.commit_id
WHERE c.repository = sqlc.arg('repository')::text
  AND c.sha = ANY(sqlc.arg('shas')::text[])
GROUP BY
  br.run_id,
  br.run_tags,
  br.run_reason,
  br.commit_repo_url,
  c.id,
  c.sha,
  c.repository,
  c.parent,
  c.fork_point_sha,
  c."timestamp",
  c.message
ORDER BY br.run_id, c.id;

-- name: SelectCIReportRunsByIDs :many
SELECT
  br.run_id,
  br.run_tags,
  br.run_reason,
  br.commit_repo_url,
  c.id AS commit_id,
  c.sha AS commit_sha,
  c.repository AS commit_repository,
  c.parent AS commit_parent,
  c.fork_point_sha AS commit_fork_point_sha,
  c."timestamp" AS commit_timestamp,
  c.message AS commit_message
FROM benchmark_result_local br
LEFT JOIN commit c ON c.id = br.commit_id
WHERE br.run_id = ANY(sqlc.arg('run_ids')::text[])
GROUP BY
  br.run_id,
  br.run_tags,
  br.run_reason,
  br.commit_repo_url,
  c.id,
  c.sha,
  c.repository,
  c.parent,
  c.fork_point_sha,
  c."timestamp",
  c.message
ORDER BY br.run_id;

-- name: GetCIReportCommit :one
SELECT
  id AS commit_id,
  sha AS commit_sha,
  repository,
  parent,
  fork_point_sha,
  "timestamp",
  message
FROM commit
WHERE repository = sqlc.arg('repository')::text
  AND sha = sqlc.arg('sha')::text;

-- name: SelectLatestDefaultCommit :one
SELECT
  id AS commit_id,
  sha AS commit_sha,
  repository,
  parent,
  fork_point_sha,
  "timestamp",
  message
FROM commit
WHERE repository = sqlc.arg('repository')::text
  AND sha = fork_point_sha
  AND "timestamp" IS NOT NULL
ORDER BY "timestamp" DESC, sha DESC
LIMIT 1;

-- name: SelectCIReportBaselineAncestry :many
WITH RECURSIVE ancestry AS (
  SELECT
    id,
    sha,
    repository,
    parent,
    fork_point_sha,
    "timestamp",
    message,
    1::integer AS depth
  FROM commit
  WHERE repository = sqlc.arg('repository')::text
    AND sha = sqlc.arg('sha')::text
    AND sqlc.arg('ancestor_limit')::integer > 0

  UNION ALL

  SELECT
    c.id,
    c.sha,
    c.repository,
    c.parent,
    c.fork_point_sha,
    c."timestamp",
    c.message,
    ancestry.depth + 1 AS depth
  FROM ancestry
  JOIN commit c
    ON c.repository = ancestry.repository
   AND c.sha = ancestry.parent
  WHERE ancestry.depth < sqlc.arg('ancestor_limit')::integer
)
SELECT
  id AS commit_id,
  sha AS commit_sha,
  repository,
  parent,
  fork_point_sha,
  "timestamp",
  message
FROM ancestry
ORDER BY depth;

-- name: SelectCIReportDefaultBranchAncestryByTimestamp :many
-- Returns up to ancestor_limit default-branch commits strictly ordered before
-- (before_timestamp, before_sha) using commit_repository_timestamp_index.
-- Used when evaluating commits recorded without GitHub credentials (where
-- commit.parent is empty) so parent and latest_default baselines follow
-- timestamp order without synthesizing Git parents.
SELECT
  id AS commit_id,
  sha AS commit_sha,
  repository,
  parent,
  fork_point_sha,
  "timestamp",
  message
FROM commit
WHERE repository = sqlc.arg('repository')::text
  AND "timestamp" IS NOT NULL
  AND sha = fork_point_sha
  AND ("timestamp", sha) < (sqlc.arg('before_timestamp'), sqlc.arg('before_sha')::text)
ORDER BY "timestamp" DESC, sha DESC
LIMIT sqlc.arg('ancestor_limit')::integer;

-- name: CountCIReportRows :one
WITH selected_runs AS (
  SELECT runs.run_id, commits.commit_id
  FROM unnest(sqlc.arg('run_ids')::text[]) WITH ORDINALITY AS runs(run_id, ord)
  JOIN unnest(sqlc.arg('commit_ids')::text[]) WITH ORDINALITY AS commits(commit_id, ord) USING (ord)
)
SELECT count(*)
FROM benchmark_result_local br
JOIN selected_runs selected
  ON selected.run_id = br.run_id
 AND selected.commit_id = br.commit_id;

-- name: SelectCIReportCandidateRows :many
WITH selected_runs AS (
  SELECT runs.run_id, commits.commit_id
  FROM unnest(sqlc.arg('run_ids')::text[]) WITH ORDINALITY AS runs(run_id, ord)
  JOIN unnest(sqlc.arg('commit_ids')::text[]) WITH ORDINALITY AS commits(commit_id, ord) USING (ord)
)
SELECT
  selected.run_id::text AS run_id,
  selected.commit_id::text AS commit_id,
  br.history_fingerprint,
  max(br."timestamp")::timestamp AS result_timestamp,
  bool_or(br.error IS NULL)::boolean AS has_usable,
  coalesce(max(br."timestamp") FILTER (WHERE br.error IS NULL), max(br."timestamp"))::timestamp AS usable_timestamp
FROM benchmark_result_local br
JOIN selected_runs selected
  ON selected.run_id = br.run_id
 AND selected.commit_id = br.commit_id
GROUP BY selected.run_id, selected.commit_id, br.history_fingerprint
ORDER BY selected.run_id, selected.commit_id, br.history_fingerprint;

-- name: SelectCIReportRows :many
WITH contender_runs AS MATERIALIZED (
  SELECT runs.run_id, commits.commit_id
  FROM unnest(sqlc.arg('contender_run_ids')::text[]) WITH ORDINALITY AS runs(run_id, ord)
  JOIN unnest(sqlc.arg('contender_commit_ids')::text[]) WITH ORDINALITY AS commits(commit_id, ord) USING (ord)
),
baseline_runs AS MATERIALIZED (
  SELECT runs.run_id, commits.commit_id
  FROM unnest(sqlc.arg('baseline_run_ids')::text[]) WITH ORDINALITY AS runs(run_id, ord)
  JOIN unnest(sqlc.arg('baseline_commit_ids')::text[]) WITH ORDINALITY AS commits(commit_id, ord) USING (ord)
),
contender_ids AS MATERIALIZED (
  SELECT
    br.id AS result_id,
    0 AS side_order
  FROM benchmark_result_local br
  JOIN contender_runs selected
    ON selected.run_id = br.run_id
   AND selected.commit_id = br.commit_id
),
contender_fingerprints AS MATERIALIZED (
  SELECT DISTINCT br.history_fingerprint
  FROM benchmark_result_local br
  JOIN contender_runs selected
    ON selected.run_id = br.run_id
   AND selected.commit_id = br.commit_id
),
baseline_ids AS MATERIALIZED (
  SELECT DISTINCT ON (br.run_id, br.commit_id, br.history_fingerprint)
    br.id AS result_id,
    1 AS side_order
  FROM benchmark_result_local br
  JOIN baseline_runs selected
    ON selected.run_id = br.run_id
   AND selected.commit_id = br.commit_id
  JOIN contender_fingerprints cf
    ON cf.history_fingerprint = br.history_fingerprint
  ORDER BY
    br.run_id,
    br.commit_id,
    br.history_fingerprint,
    (br.error IS NOT NULL) ASC,
    br."timestamp" DESC,
    br.id DESC
),
selected_ids AS (
  SELECT result_id, side_order FROM contender_ids
  UNION ALL
  SELECT result_id, side_order FROM baseline_ids
)
SELECT
  br.id AS result_id,
  br.run_id,
  br."timestamp" AS result_timestamp,
  br.history_fingerprint,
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
  c.parent AS commit_parent,
  c.fork_point_sha AS commit_fork_point_sha,
  c."timestamp" AS commit_timestamp,
  br.unit,
  br.data,
  br.error,
  br.change_annotations,
  br.optional_benchmark_info
FROM selected_ids selected
JOIN benchmark_result_local br ON br.id = selected.result_id
JOIN "case" cs ON cs.id = br.case_id
JOIN context ctx ON ctx.id = br.context_id
JOIN info inf ON inf.id = br.info_id
JOIN hardware hw ON hw.id = br.hardware_id
LEFT JOIN commit c ON c.id = br.commit_id
ORDER BY selected.side_order, br.run_id, br.history_fingerprint, br."timestamp", br.id;

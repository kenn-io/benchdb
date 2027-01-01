-- name: GetCommitByShaRepo :one
SELECT id FROM commit WHERE sha = $1 AND repository = $2;

-- name: GetCommitStateByShaRepo :one
SELECT id, sha, parent, branch, timestamp, fork_point_sha
FROM commit
WHERE sha = $1 AND repository = $2;

-- name: HasRunCommitResult :one
SELECT EXISTS (
  SELECT 1 FROM benchmark_result_local
  WHERE run_id = $1 AND commit_id = $2
)::boolean;

-- name: UpsertDefaultBranchCommit :one
INSERT INTO commit (
  id, sha, parent, repository, message, author_name,
  author_login, author_avatar, timestamp, branch, fork_point_sha
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (sha, repository) DO UPDATE
SET parent = COALESCE(NULLIF(commit.parent, ''), EXCLUDED.parent),
    message = CASE WHEN commit.timestamp IS NULL OR commit.message = '' THEN EXCLUDED.message ELSE commit.message END,
    author_name = CASE WHEN commit.timestamp IS NULL OR commit.author_name = '' THEN EXCLUDED.author_name ELSE commit.author_name END,
    author_login = COALESCE(commit.author_login, EXCLUDED.author_login),
    author_avatar = COALESCE(commit.author_avatar, EXCLUDED.author_avatar),
    timestamp = COALESCE(commit.timestamp, EXCLUDED.timestamp),
    branch = EXCLUDED.branch,
    fork_point_sha = EXCLUDED.fork_point_sha
WHERE commit.sha IS DISTINCT FROM commit.fork_point_sha
   OR commit.timestamp IS NULL
RETURNING id;

-- name: SelectFullCommitSHAs :many
-- The range lets the unique index serve the lookup; "g" sorts after every
-- hexadecimal digit. Two rows are enough to tell that the prefix is ambiguous.
SELECT sha FROM commit
WHERE sha >= sqlc.arg('prefix')::text AND sha < sqlc.arg('prefix')::text || 'g'
  AND starts_with(sha, sqlc.arg('prefix')::text)
  AND length(sha) >= 40
  AND repository = sqlc.arg('repository')
LIMIT 2;

-- name: InsertCommit :one
INSERT INTO commit (
  id, sha, parent, repository, message, author_name,
  author_login, author_avatar, timestamp, branch, fork_point_sha
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (sha, repository) DO NOTHING
RETURNING id;

-- name: GetFirstMissingAncestor :one
-- Follows default-branch parents from a commit and returns the first one that
-- is not stored as a default-branch commit, which may be the commit itself. No
-- row means that the chain reaches a default-branch commit without a parent,
-- or that depth_limit default-branch commits in a row are stored.
WITH RECURSIVE chain AS (
  SELECT sqlc.arg('sha')::text AS sha, 1::integer AS depth

  UNION ALL

  SELECT c.parent, chain.depth + 1
  FROM chain
  JOIN commit c ON c.repository = sqlc.arg('repository')::text AND c.sha = chain.sha
  WHERE c.sha = c.fork_point_sha AND c.timestamp IS NOT NULL
    AND c.parent <> '' AND chain.depth < sqlc.arg('depth_limit')::integer
)
SELECT chain.sha FROM chain
WHERE NOT EXISTS (
  SELECT 1 FROM commit c
  WHERE c.repository = sqlc.arg('repository')::text
    AND c.sha = chain.sha
    AND c.sha = c.fork_point_sha
    AND c.timestamp IS NOT NULL
)
LIMIT 1;

-- name: CountCommitsBetween :many
-- Follows the parents of each later commit to its earlier one and counts the
-- steps: the commits after the earlier one, up to and including the later one.
-- A pair has no row if a commit on the way is not stored, if the earlier one is
-- not an ancestor, or if more than depth_limit commits lie between them.
-- The empty text leaves only the index on sha. Right after a large import, the
-- planner would else scan the whole repository for each commit.
WITH RECURSIVE pair AS (
  SELECT earlier.sha AS earlier, later.sha AS later
  FROM unnest(sqlc.arg('earlier')::text[]) WITH ORDINALITY AS earlier(sha, ord)
  JOIN unnest(sqlc.arg('later')::text[]) WITH ORDINALITY AS later(sha, ord) USING (ord)
), chain AS (
  SELECT pair.earlier, pair.later, pair.later AS sha, 0::integer AS depth
  FROM pair

  UNION ALL

  SELECT chain.earlier, chain.later, c.parent, chain.depth + 1
  FROM chain
  JOIN commit c ON c.sha = chain.sha AND c.repository || '' = sqlc.arg('repository')::text
  WHERE chain.sha <> chain.earlier AND c.parent <> '' AND chain.depth < sqlc.arg('depth_limit')::integer
)
SELECT chain.earlier::text AS earlier, chain.later::text AS later, chain.depth::integer AS commits
FROM chain
WHERE chain.sha = chain.earlier;

-- name: SelectRepositories :many
-- Repositories that still have benchmark results in hot storage, the backlog,
-- or the archive. run_membership counts every live result and drops a run's
-- row when its last result is deleted, so no fact file is read. Order: the
-- latest commit timestamp recorded for the repository, newest first, then
-- repository name. Run membership does not record commits, so commits that
-- have no results still count toward the repository's activity. Repositories
-- without a timestamped commit, including those whose results carry no
-- commit, sort last by name. There are few repositories and many runs, so
-- this steps from each repository to the next one in the index.
WITH RECURSIVE listed AS (
  (SELECT m.repository FROM run_membership m WHERE m.repository <> '' ORDER BY m.repository LIMIT 1)
  UNION ALL
  SELECT (SELECT m.repository FROM run_membership m WHERE m.repository > l.repository ORDER BY m.repository LIMIT 1)
  FROM listed l
  WHERE l.repository IS NOT NULL
)
SELECT l.repository::text AS repository
FROM listed l
LEFT JOIN LATERAL (
  SELECT c."timestamp" AS last_activity
  FROM commit c
  WHERE c.repository = l.repository AND c."timestamp" IS NOT NULL
  ORDER BY c."timestamp" DESC
  LIMIT 1
) c ON true
WHERE l.repository IS NOT NULL
ORDER BY c.last_activity DESC NULLS LAST, l.repository ASC;

-- name: SelectUnknownCommitRepairCandidates :many
SELECT id, sha, repository
FROM commit
WHERE timestamp IS NULL
  AND fork_point_sha IS NULL
  AND sha <> ''
  AND repository <> ''
  AND (sqlc.narg('repository')::text IS NULL OR repository = sqlc.narg('repository')::text)
  AND (
    sqlc.narg('after_repository')::text IS NULL
    OR (repository, sha) > (sqlc.narg('after_repository')::text, sqlc.narg('after_sha')::text)
  )
ORDER BY repository ASC, sha ASC
LIMIT sqlc.arg('limit_plus_one')::integer;

-- name: UpdateUnknownCommit :execrows
UPDATE commit
SET parent = sqlc.arg('parent'),
    message = sqlc.arg('message'),
    author_name = sqlc.arg('author_name'),
    author_login = sqlc.arg('author_login'),
    author_avatar = sqlc.arg('author_avatar'),
    timestamp = sqlc.arg('timestamp'),
    branch = sqlc.arg('branch'),
    fork_point_sha = sqlc.arg('fork_point_sha')
WHERE id = sqlc.arg('id')
  AND timestamp IS NULL
  AND fork_point_sha IS NULL;

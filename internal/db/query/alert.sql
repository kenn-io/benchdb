-- name: InsertAlertRule :one
INSERT INTO alert_rule (
  id, user_id, name, repository, baseline, threshold, threshold_z,
  run_reason, enabled, state, created_at, updated_at, confirm_runs
)
VALUES (
  $1, $2, $3, $4, $5, $6, $7,
  $8, $9, 'inactive', $10, $10, sqlc.arg('confirm_runs')
)
RETURNING *;

-- name: GetAlertRule :one
SELECT * FROM alert_rule WHERE id = $1;

-- name: ListAlertRulesByUser :many
SELECT * FROM alert_rule
WHERE user_id = $1
ORDER BY created_at DESC, id DESC;

-- name: ListEnabledAlertRules :many
SELECT * FROM alert_rule
WHERE enabled = true
ORDER BY created_at ASC, id ASC;

-- name: UpdateAlertRule :one
UPDATE alert_rule
SET
  name = $3,
  repository = $4,
  baseline = $5,
  threshold = $6,
  threshold_z = $7,
  run_reason = $8,
  enabled = $9,
  updated_at = $10,
  confirm_runs = sqlc.arg('confirm_runs'),
  regression_streaks = CASE WHEN sqlc.arg('reset_evaluation')::boolean THEN '{}'::jsonb ELSE regression_streaks END,
  state = CASE WHEN sqlc.arg('reset_evaluation')::boolean THEN 'inactive' ELSE state END,
  last_evaluated_at = CASE WHEN sqlc.arg('reset_evaluation')::boolean THEN NULL ELSE last_evaluated_at END,
  report_start_at = CASE WHEN sqlc.arg('reset_evaluation')::boolean THEN NULL ELSE report_start_at END
WHERE id = $1 AND user_id = $2
RETURNING *;

-- name: DeleteAlertRule :execrows
DELETE FROM alert_rule WHERE id = $1 AND user_id = $2;

-- name: UpdateAlertRuleEvaluation :one
UPDATE alert_rule
SET state = $2, last_evaluated_at = $3, updated_at = $3
WHERE id = $1
RETURNING *;

-- name: TouchAlertRuleEvaluation :one
-- With a lease token, only that lease's holder can write.
UPDATE alert_rule
SET
  last_evaluated_at = sqlc.arg('evaluated_at'),
  updated_at = sqlc.arg('evaluated_at'),
  regression_streaks = coalesce(sqlc.narg('regression_streaks')::jsonb, regression_streaks)
WHERE alert_rule.id = sqlc.arg('id')
  AND (sqlc.narg('lease_token')::text IS NULL OR alert_rule.evaluation_lease_token = sqlc.narg('lease_token')::text)
  AND alert_rule.confirm_runs = sqlc.arg('confirm_runs')
  AND alert_rule.state = sqlc.arg('state')
  AND alert_rule.enabled = true
  AND alert_rule.repository = sqlc.arg('repository')
  AND alert_rule.baseline = sqlc.arg('baseline')
  AND alert_rule.threshold = sqlc.arg('threshold')
  AND alert_rule.threshold_z = sqlc.arg('threshold_z')
  AND alert_rule.run_reason IS NOT DISTINCT FROM sqlc.narg('run_reason')
RETURNING *;

-- name: InsertAlertEvent :one
INSERT INTO alert_event (
  id, rule_id, repository, kind, status, status_reason, run_id, commit_sha,
  report_url, summary, created_at
)
SELECT
  sqlc.arg('id'), r.id, r.repository, sqlc.arg('kind'), sqlc.arg('status'),
  sqlc.arg('status_reason'), sqlc.narg('run_id'), sqlc.narg('commit_sha'),
  sqlc.arg('report_url'), sqlc.arg('summary'), sqlc.arg('created_at')
FROM alert_rule r
WHERE r.id = sqlc.arg('rule_id')
RETURNING *;

-- name: TransitionAlertRule :one
WITH updated_rule AS (
  UPDATE alert_rule
  SET
    state = sqlc.arg('to_state'),
    last_evaluated_at = sqlc.arg('evaluated_at'),
    updated_at = sqlc.arg('evaluated_at'),
    regression_streaks = sqlc.arg('regression_streaks')::jsonb
  WHERE alert_rule.id = sqlc.arg('id')
    AND (sqlc.narg('lease_token')::text IS NULL OR alert_rule.evaluation_lease_token = sqlc.narg('lease_token')::text)
    AND alert_rule.confirm_runs = sqlc.arg('confirm_runs')
    AND state = sqlc.arg('from_state')
    AND alert_rule.enabled = true
    AND alert_rule.repository = sqlc.arg('repository')
    AND alert_rule.baseline = sqlc.arg('baseline')
    AND alert_rule.threshold = sqlc.arg('threshold')
    AND alert_rule.threshold_z = sqlc.arg('threshold_z')
    AND alert_rule.run_reason IS NOT DISTINCT FROM sqlc.narg('run_reason')
  RETURNING *
),
inserted_event AS (
  INSERT INTO alert_event (
    id, rule_id, repository, kind, status, status_reason, run_id, commit_sha,
    report_url, summary, created_at
  )
  SELECT
    sqlc.arg('event_id'), updated_rule.id, updated_rule.repository,
    sqlc.arg('kind'), sqlc.arg('status'), sqlc.arg('status_reason'),
    sqlc.narg('run_id'), sqlc.narg('commit_sha'), sqlc.arg('report_url'),
    sqlc.arg('summary'), sqlc.arg('evaluated_at')
  FROM updated_rule
  RETURNING *
)
SELECT
  updated_rule.id AS rule_id,
  updated_rule.user_id AS rule_user_id,
  updated_rule.name AS rule_name,
  updated_rule.repository AS rule_repository,
  updated_rule.baseline AS rule_baseline,
  updated_rule.threshold AS rule_threshold,
  updated_rule.threshold_z AS rule_threshold_z,
  updated_rule.run_reason AS rule_run_reason,
  updated_rule.enabled AS rule_enabled,
  updated_rule.state AS rule_state,
  updated_rule.created_at AS rule_created_at,
  updated_rule.updated_at AS rule_updated_at,
  updated_rule.last_evaluated_at AS rule_last_evaluated_at,
  updated_rule.report_start_at AS rule_report_start_at,
  updated_rule.confirm_runs AS rule_confirm_runs,
  updated_rule.regression_streaks AS rule_regression_streaks,
  inserted_event.id AS event_id,
  inserted_event.rule_id AS event_rule_id,
  inserted_event.kind AS event_kind,
  inserted_event.status AS event_status,
  inserted_event.status_reason AS event_status_reason,
  inserted_event.run_id AS event_run_id,
  inserted_event.commit_sha AS event_commit_sha,
  inserted_event.repository AS event_repository,
  inserted_event.report_url AS event_report_url,
  inserted_event.summary AS event_summary,
  inserted_event.created_at AS event_created_at
FROM updated_rule
CROSS JOIN inserted_event;

-- name: ListAlertEventsByRule :many
SELECT * FROM alert_event
WHERE rule_id = $1
ORDER BY created_at DESC, id DESC
LIMIT $2;

-- name: StartAlertRule :one
-- Starts a rule at the finalize time of its newest finalized run, before it
-- scores anything, so history is not replayed and a failed first score is
-- retried rather than passed over by a newer run. It considers the same runs as
-- SelectAlertRunsToScore. A rule with no such run stays unstarted.
UPDATE alert_rule r
SET report_start_at = (
  SELECT max(cr.evaluated_at)
  FROM ci_run_report cr
  WHERE cr.evaluation = 1 AND cr.report->>'repository' = r.repository
    AND cr.report->>'commit_sha' IS NOT NULL
    AND (r.run_reason IS NULL OR EXISTS (
      SELECT 1 FROM jsonb_array_elements(cr.report->'runs') AS run
      WHERE run->>'run_reason' = r.run_reason
    ))
    AND (r.run_reason IS NOT NULL OR r.baseline = 'fork_point' OR NOT EXISTS (
      SELECT 1 FROM commit c
      WHERE c.repository = r.repository AND c.sha = cr.report->>'commit_sha'
        AND c."timestamp" IS NOT NULL AND c.fork_point_sha IS DISTINCT FROM c.sha
    ))
)
WHERE r.id = $1 AND r.report_start_at IS NULL
RETURNING *;

-- name: SelectAlertRunsToScore :many
-- Finalized runs a rule has not scored, finalized at or after its start. Runs
-- never attempted come first, oldest first, then runs retried while their
-- commit metadata is missing, so retries cannot crowd out newer runs. A run
-- counts when any of its saved runs has the rule's run reason. The ledger, not a timestamp cursor, decides what is left, so a
-- report that becomes visible late is still recorded. It is late when a run
-- ordered after it, by finalize time and then run ID, was already scored, so
-- its outcome is out of date. Without a run reason, a rule whose baseline follows
-- the default branch leaves out runs whose commit is known to be elsewhere. They
-- are not recorded, so they cannot make a run on the default branch late.
SELECT
  cr.run_id,
  (cr.report->>'commit_sha')::text AS commit_sha,
  cr.evaluated_at,
  coalesce((cr.evaluated_at, cr.run_id COLLATE "C") < (
    SELECT s.finalized_at, s.run_id COLLATE "C" FROM alert_scored_run s
    WHERE s.rule_id = r.id
    ORDER BY s.finalized_at DESC, s.run_id COLLATE "C" DESC
    LIMIT 1
  ), false)::boolean AS late
FROM alert_rule r
JOIN ci_run_report cr ON cr.evaluation = 1 AND cr.report->>'repository' = r.repository
LEFT JOIN alert_pending_run p ON p.rule_id = r.id AND p.run_id = cr.run_id
WHERE r.id = sqlc.arg('rule_id')
  AND r.report_start_at IS NOT NULL
  AND cr.evaluated_at >= r.report_start_at
  AND cr.report->>'commit_sha' IS NOT NULL
  AND (r.run_reason IS NULL OR EXISTS (
    SELECT 1 FROM jsonb_array_elements(cr.report->'runs') AS run
    WHERE run->>'run_reason' = r.run_reason
  ))
  AND (r.run_reason IS NOT NULL OR r.baseline = 'fork_point' OR NOT EXISTS (
    SELECT 1 FROM commit c
    WHERE c.repository = r.repository AND c.sha = cr.report->>'commit_sha'
      AND c."timestamp" IS NOT NULL AND c.fork_point_sha IS DISTINCT FROM c.sha
  ))
  AND NOT EXISTS (
    SELECT 1 FROM alert_scored_run s WHERE s.rule_id = r.id AND s.run_id = cr.run_id
  )
ORDER BY (p.run_id IS NOT NULL), cr.evaluated_at, cr.run_id COLLATE "C"
LIMIT sqlc.arg('row_limit')::int;

-- name: LockAlertRuleForPending :one
-- Locks a rule for its lease holder while it still evaluates the same way.
-- A reset updates the same row before it clears pending marks, so the lock
-- orders a pending write against it.
SELECT id FROM alert_rule
WHERE id = sqlc.arg('id')
  AND evaluation_lease_token = sqlc.arg('lease_token')
  AND enabled = true
  AND repository = sqlc.arg('repository')
  AND baseline = sqlc.arg('baseline')
  AND threshold = sqlc.arg('threshold')
  AND threshold_z = sqlc.arg('threshold_z')
  AND run_reason IS NOT DISTINCT FROM sqlc.narg('run_reason')
  AND confirm_runs = sqlc.arg('confirm_runs')
FOR UPDATE;

-- name: MarkAlertRunPending :exec
INSERT INTO alert_pending_run (rule_id, run_id, attempted_at)
VALUES ($1, $2, $3)
ON CONFLICT (rule_id, run_id) DO UPDATE SET attempted_at = excluded.attempted_at;

-- name: DeleteAlertPendingRun :exec
DELETE FROM alert_pending_run WHERE rule_id = $1 AND run_id = $2;

-- name: DeleteAlertPendingRuns :exec
DELETE FROM alert_pending_run WHERE rule_id = $1;

-- name: InsertAlertScoredRun :exec
INSERT INTO alert_scored_run (rule_id, run_id, finalized_at, scored_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (rule_id, run_id) DO NOTHING;

-- name: ClaimAlertRule :one
-- Takes a rule's evaluation lease, identified by a token, unless another
-- evaluator holds an unexpired one, and returns the rule as it is now.
UPDATE alert_rule
SET evaluation_lease_until = sqlc.arg('lease_until'), evaluation_lease_token = sqlc.arg('lease_token')
WHERE id = sqlc.arg('id')
  AND (evaluation_lease_until IS NULL OR evaluation_lease_until < sqlc.arg('now'))
RETURNING *;

-- name: ExtendAlertRuleLease :execrows
-- Renews a lease its holder still owns and has not let expire.
UPDATE alert_rule
SET evaluation_lease_until = sqlc.arg('lease_until')
WHERE id = sqlc.arg('id')
  AND evaluation_lease_token = sqlc.arg('lease_token')
  AND evaluation_lease_until >= sqlc.arg('now');

-- name: ReleaseAlertRule :exec
-- Ends a lease only for its holder, so a holder that lost it cannot end its
-- successor's.
UPDATE alert_rule
SET evaluation_lease_until = NULL, evaluation_lease_token = NULL
WHERE id = $1 AND evaluation_lease_token = $2;

-- name: DeleteAlertScoredRuns :exec
DELETE FROM alert_scored_run WHERE rule_id = $1;

-- name: GetAlertDeliveryProgress :one
-- How far a target has queued, and the newest event. max(seq) reads one index
-- entry however many events are stored.
SELECT
  coalesce((
    SELECT c.last_seq FROM alert_delivery_cursor c
    WHERE c.channel = sqlc.arg('channel') AND c.target = sqlc.arg('target')
  ), 0)::bigint AS last_seq,
  coalesce((SELECT max(e.seq) FROM alert_event e), 0)::bigint AS newest_seq;

-- name: LockAlertEventWrites :exec
-- Waits for transactions that are writing events and holds off new ones. An
-- insert takes its table lock before it draws a seq, so once this lock is held
-- every seq drawn so far is committed or will never appear.
LOCK TABLE alert_event IN SHARE MODE;

-- name: SelectAlertEventsWithoutDelivery :many
SELECT e.id, e.seq FROM alert_event e
WHERE e.seq > sqlc.arg('after_seq')
  AND NOT EXISTS (
    SELECT 1
    FROM alert_delivery d
    WHERE d.event_id = e.id
      AND d.channel = sqlc.arg('channel')
      AND d.target = sqlc.arg('target')
  )
  AND (sqlc.arg('channel') NOT IN ('github-check', 'github-comment') OR e.repository = sqlc.arg('target'))
ORDER BY e.seq
LIMIT sqlc.arg('limit')::int;

-- name: InsertAlertDeliveries :execrows
INSERT INTO alert_delivery (
  id, event_id, channel, target, status, attempt_count, created_at, updated_at
)
SELECT
  ids.id, events.event_id, sqlc.arg('channel'), sqlc.arg('target'),
  'pending', 0, sqlc.arg('created_at'), sqlc.arg('created_at')
FROM unnest(sqlc.arg('ids')::text[]) WITH ORDINALITY AS ids(id, ord)
JOIN unnest(sqlc.arg('event_ids')::text[]) WITH ORDINALITY AS events(event_id, ord) USING (ord)
ORDER BY ord
ON CONFLICT (event_id, channel, target) DO NOTHING;

-- name: AdvanceAlertDeliveryCursor :exec
-- Never moves back, so an overlapping run with a smaller limit cannot undo
-- another's progress.
INSERT INTO alert_delivery_cursor AS c (channel, target, last_seq)
VALUES (sqlc.arg('channel'), sqlc.arg('target'), sqlc.arg('last_seq'))
ON CONFLICT (channel, target) DO UPDATE SET last_seq = excluded.last_seq
WHERE c.last_seq < excluded.last_seq;

-- name: ClaimPendingAlertDeliveries :many
-- Atomically claim due deliveries so overlapping deliver runs never select the
-- same row. FOR UPDATE SKIP LOCKED takes the eligible rows under a row lock and
-- skips any a concurrent run already holds; the UPDATE leases each claimed row
-- by pushing next_attempt_at to lease_until, so it is hidden from other runs
-- (and re-eligible after the lease if the sender crashes before recording an
-- outcome). attempt_count is incremented here, at claim time, so completion is
-- recorded without bumping it again.
WITH eligible AS (
  SELECT d.id
  FROM alert_delivery d
  WHERE d.channel = sqlc.arg('channel')
    AND d.target = sqlc.arg('target')
    AND d.status <> 'delivered'
    AND (d.next_attempt_at IS NULL OR d.next_attempt_at <= sqlc.arg('now'))
  ORDER BY d.created_at ASC, d.id ASC
  LIMIT sqlc.arg('limit')::int
  FOR UPDATE SKIP LOCKED
),
claimed AS (
  UPDATE alert_delivery d
  SET
    attempt_count = d.attempt_count + 1,
    last_attempt_at = sqlc.arg('now'),
    next_attempt_at = sqlc.arg('lease_until'),
    updated_at = sqlc.arg('now')
  FROM eligible
  WHERE d.id = eligible.id
  RETURNING
    d.id, d.event_id, d.channel, d.target, d.status, d.attempt_count,
    d.last_attempt_at, d.next_attempt_at, d.delivered_at, d.last_error,
    d.created_at, d.updated_at
)
SELECT
  claimed.id AS delivery_id,
  claimed.event_id AS delivery_event_id,
  claimed.channel AS delivery_channel,
  claimed.target AS delivery_target,
  claimed.status AS delivery_status,
  claimed.attempt_count AS delivery_attempt_count,
  claimed.last_attempt_at AS delivery_last_attempt_at,
  claimed.next_attempt_at AS delivery_next_attempt_at,
  claimed.delivered_at AS delivery_delivered_at,
  claimed.last_error AS delivery_last_error,
  claimed.created_at AS delivery_created_at,
  claimed.updated_at AS delivery_updated_at,
  e.id AS event_id,
  e.rule_id AS event_rule_id,
  e.kind AS event_kind,
  e.status AS event_status,
  e.status_reason AS event_status_reason,
  e.run_id AS event_run_id,
  e.commit_sha AS event_commit_sha,
  e.repository AS event_repository,
  e.report_url AS event_report_url,
  e.summary AS event_summary,
  e.created_at AS event_created_at
FROM claimed
JOIN alert_event e ON e.id = claimed.event_id
ORDER BY claimed.created_at ASC, claimed.id ASC;

-- name: MarkAlertDeliveryDelivered :one
UPDATE alert_delivery
SET
  status = 'delivered',
  last_attempt_at = sqlc.arg('attempted_at'),
  next_attempt_at = NULL,
  delivered_at = sqlc.arg('attempted_at'),
  last_error = NULL,
  updated_at = sqlc.arg('attempted_at')
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: MarkAlertDeliveryFailed :one
UPDATE alert_delivery
SET
  status = 'failed',
  last_attempt_at = sqlc.arg('attempted_at'),
  next_attempt_at = sqlc.arg('next_attempt_at'),
  last_error = sqlc.arg('last_error'),
  updated_at = sqlc.arg('attempted_at')
WHERE id = sqlc.arg('id')
  AND status <> 'delivered'
RETURNING *;

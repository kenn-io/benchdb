-- Merged-main runs with an unknown or incomplete base-sha now report
-- action_required instead of falling back to the fork point. Re-queue stored
-- run verdicts so the Runs page refreshes verdicts produced under the old rule.
INSERT INTO verdict_queue (kind, key)
SELECT DISTINCT 'run', run_id
FROM run_verdict
ORDER BY 2
ON CONFLICT (kind, key) DO UPDATE SET enqueued_at = clock_timestamp();

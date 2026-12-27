-- CI reports now fall back per benchmark past failed baseline results and
-- treat not_comparable rows as action_required. Re-queue every stored run
-- verdict so the Runs page stops showing verdicts produced by the old rule.
INSERT INTO verdict_queue (kind, key)
SELECT DISTINCT 'run', run_id
FROM run_verdict
ORDER BY 2
ON CONFLICT (kind, key) DO UPDATE SET enqueued_at = clock_timestamp();

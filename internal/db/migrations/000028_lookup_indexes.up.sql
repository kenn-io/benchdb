-- Choosing the runs that an alert rule scores read every saved report in full,
-- for every rule on every pass, only to compare its repository, commit, and run
-- reasons. The database now keeps these beside the report. PostgreSQL rewrites
-- the table once to fill them in, which took 6 seconds for 20,000 reports.
ALTER TABLE ci_run_report
    ADD COLUMN repository text GENERATED ALWAYS AS (report->>'repository') STORED,
    ADD COLUMN commit_sha text GENERATED ALWAYS AS (report->>'commit_sha') STORED,
    ADD COLUMN run_reasons jsonb GENERATED ALWAYS AS (jsonb_path_query_array(report, '$.runs[*].run_reason')) STORED;
CREATE INDEX ci_run_report_repository_index ON ci_run_report (repository, evaluated_at) WHERE evaluation = 1;

-- Claiming deliveries read the target's delivered ones too. The old index could
-- not leave them out, and no other query used it.
DROP INDEX alert_delivery_channel_status_next_attempt_index;
CREATE INDEX alert_delivery_undelivered_index ON alert_delivery (channel, target, created_at, id) WHERE status <> 'delivered';

-- The newest commit of a repository, and the list of repositories, read every
-- commit and every run.
CREATE INDEX commit_repository_timestamp_index ON commit (repository, "timestamp" DESC, sha DESC) WHERE "timestamp" IS NOT NULL;
CREATE INDEX run_membership_repository_index ON run_membership (repository);

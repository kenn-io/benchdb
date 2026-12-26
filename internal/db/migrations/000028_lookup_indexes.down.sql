DROP INDEX run_membership_repository_index;
DROP INDEX commit_repository_timestamp_index;
DROP INDEX alert_delivery_undelivered_index;
CREATE INDEX alert_delivery_channel_status_next_attempt_index ON alert_delivery (channel, status, next_attempt_at, created_at, id);
DROP INDEX ci_run_report_repository_index;
ALTER TABLE ci_run_report
    DROP COLUMN run_reasons,
    DROP COLUMN commit_sha,
    DROP COLUMN repository;

-- Queueing alert deliveries compared every stored event with every delivery,
-- so a run with nothing to queue read both tables in full. Each target now
-- remembers how far it has queued, and reads only the events after that.
--
-- The database assigns seq while a writer holds its lock on alert_event. Event
-- IDs and created_at come from the writer, so neither says what is new.
-- Existing events are numbered in the order they used to be queued.
ALTER TABLE alert_event ADD COLUMN seq bigint;

UPDATE alert_event e
SET seq = ordered.seq
FROM (
  SELECT id, row_number() OVER (ORDER BY created_at, id) AS seq
  FROM alert_event
) ordered
WHERE e.id = ordered.id;

ALTER TABLE alert_event ALTER COLUMN seq SET NOT NULL;
ALTER TABLE alert_event ALTER COLUMN seq ADD GENERATED ALWAYS AS IDENTITY;
SELECT setval(pg_get_serial_sequence('alert_event', 'seq'), max(seq)) FROM alert_event;
ALTER TABLE alert_event ADD CONSTRAINT alert_event_seq_key UNIQUE (seq);

-- Every event at or before last_seq is queued for the target or does not apply
-- to it. A target with no row starts at the first event, so its first run also
-- finds events that earlier versions left unqueued.
CREATE TABLE alert_delivery_cursor (
  channel text NOT NULL,
  target text NOT NULL,
  last_seq bigint NOT NULL,
  PRIMARY KEY (channel, target)
);

-- A dashboard is a page of related benchmarks that people define in a YAML file
-- and apply to the server. The definition is the file's content.
CREATE TABLE dashboard (
    name text PRIMARY KEY,
    definition jsonb NOT NULL,
    updated_at timestamptz NOT NULL
);

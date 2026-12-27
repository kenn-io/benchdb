-- name: ListDashboards :many
SELECT name, definition, updated_at FROM dashboard ORDER BY name COLLATE "C";

-- name: GetDashboard :one
SELECT name, definition, updated_at FROM dashboard WHERE name = $1;

-- name: PutDashboard :one
-- Applying an unchanged file keeps the time of the last change.
INSERT INTO dashboard AS d (name, definition, updated_at) VALUES ($1, $2, $3)
ON CONFLICT (name) DO UPDATE SET
  definition = excluded.definition,
  updated_at = CASE WHEN d.definition = excluded.definition THEN d.updated_at ELSE excluded.updated_at END
RETURNING name, definition, updated_at;

-- name: DeleteDashboard :execrows
DELETE FROM dashboard WHERE name = $1;

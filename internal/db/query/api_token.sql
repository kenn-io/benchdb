-- The caller passes the session version it saw when it checked the person's
-- access. No row comes back when the account was disabled or signed out since
-- then. The share lock makes this wait for a DisableUser that is still running,
-- and makes a later DisableUser wait for this row, so it can revoke the token.
-- name: InsertAPIToken :one
WITH enabled_user AS (
    SELECT "user".id FROM "user"
    WHERE "user".id = sqlc.arg('user_id') AND disabled_at IS NULL
      AND session_version = sqlc.arg('session_version')
    FOR SHARE
)
INSERT INTO api_token (id, user_id, name, token_hash, token_prefix, created_at)
SELECT sqlc.arg('id')::text, enabled_user.id, sqlc.arg('name')::text, sqlc.arg('token_hash')::text,
    sqlc.arg('token_prefix')::text, sqlc.arg('created_at')::timestamp
FROM enabled_user
RETURNING id;

-- name: GetAPITokenByHash :one
SELECT * FROM api_token WHERE token_hash = $1;

-- One statement, so the token and its account are read at the same moment.
-- name: GetAPITokenAndUserByHash :one
SELECT sqlc.embed(api_token), "user".email, "user".name AS user_name,
    "user".disabled_at, "user".session_version, "user".oidc_issuer, "user".oidc_subject
FROM api_token
JOIN "user" ON "user".id = api_token.user_id
WHERE api_token.token_hash = $1;

-- name: TouchAPITokenLastUsed :exec
UPDATE api_token SET last_used_at = $2 WHERE id = $1;

-- name: RevokeAPIToken :execrows
UPDATE api_token SET revoked_at = $2 WHERE id = $1;

-- name: RevokeAllUserAPITokens :execrows
UPDATE api_token SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL;

-- name: ListAPITokensByUser :many
SELECT * FROM api_token WHERE user_id = $1 ORDER BY created_at DESC;

-- name: GetAPITokenByID :one
SELECT * FROM api_token WHERE id = $1;

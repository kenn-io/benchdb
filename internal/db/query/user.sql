-- name: GetUserByEmail :one
SELECT id FROM "user" WHERE email = $1;

-- name: GetUserRowByEmail :one
SELECT id, email, name, disabled_at, sessions_valid_after, oidc_issuer, oidc_subject
FROM "user"
WHERE email = $1;

-- name: InsertUser :one
INSERT INTO "user" (id, email, name, password)
VALUES ($1, $2, $3, $4)
ON CONFLICT (email) DO NOTHING
RETURNING id;

-- name: GetUserByID :one
SELECT id, email, name, disabled_at, sessions_valid_after, oidc_issuer, oidc_subject
FROM "user"
WHERE id = $1;

-- name: GetUserByOIDCIdentity :one
SELECT id, email, name, disabled_at, sessions_valid_after, oidc_issuer, oidc_subject
FROM "user"
WHERE oidc_issuer = $1 AND oidc_subject = $2;

-- name: ClaimUnboundUserForOIDC :one
UPDATE "user"
SET oidc_issuer = $2, oidc_subject = $3, name = $4
WHERE email = $1
  AND oidc_issuer IS NULL
  AND oidc_subject IS NULL
  AND disabled_at IS NULL
RETURNING id, email, name, disabled_at, sessions_valid_after, oidc_issuer, oidc_subject;

-- name: InsertOIDCUser :one
INSERT INTO "user" (id, email, name, password, oidc_issuer, oidc_subject)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT DO NOTHING
RETURNING id, email, name, disabled_at, sessions_valid_after, oidc_issuer, oidc_subject;

-- name: UpdateUserSessionsValidAfter :exec
UPDATE "user"
SET sessions_valid_after = GREATEST(COALESCE(sessions_valid_after, sqlc.arg('valid_after')::timestamp), sqlc.arg('valid_after')::timestamp)
WHERE id = sqlc.arg('id');

-- name: DisableUser :one
UPDATE "user"
SET disabled_at = COALESCE(disabled_at, sqlc.arg('now')::timestamp),
    sessions_valid_after = GREATEST(COALESCE(sessions_valid_after, sqlc.arg('now')::timestamp), sqlc.arg('now')::timestamp)
WHERE id = sqlc.arg('id')
RETURNING id, email, name, disabled_at, sessions_valid_after, oidc_issuer, oidc_subject;

-- name: EnableUser :one
UPDATE "user"
SET disabled_at = NULL
WHERE id = $1
RETURNING id, email, name, disabled_at, sessions_valid_after, oidc_issuer, oidc_subject;

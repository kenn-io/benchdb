-- name: GetUserByEmail :one
SELECT id FROM "user" WHERE lower(email COLLATE "C") = lower(sqlc.arg('email')::text COLLATE "C");

-- name: GetUserRowByEmail :one
SELECT id, email, name, disabled_at, session_version, oidc_issuer, oidc_subject
FROM "user"
WHERE lower(email COLLATE "C") = lower(sqlc.arg('email')::text COLLATE "C");

-- name: InsertUser :one
INSERT INTO "user" (id, email, name, password)
VALUES ($1, $2, $3, $4)
ON CONFLICT DO NOTHING
RETURNING id;

-- name: GetUserByID :one
SELECT id, email, name, disabled_at, session_version, oidc_issuer, oidc_subject
FROM "user"
WHERE id = $1;

-- name: GetUserByOIDCIdentity :one
SELECT id, email, name, disabled_at, session_version, oidc_issuer, oidc_subject
FROM "user"
WHERE oidc_issuer = $1 AND oidc_subject = $2;

-- name: ClaimUnboundUserForOIDC :one
UPDATE "user"
SET oidc_issuer = sqlc.narg('oidc_issuer'),
    oidc_subject = sqlc.narg('oidc_subject'),
    name = sqlc.arg('name')
WHERE lower(email COLLATE "C") = lower(sqlc.arg('email')::text COLLATE "C")
  AND oidc_issuer IS NULL
  AND oidc_subject IS NULL
  AND disabled_at IS NULL
RETURNING id, email, name, disabled_at, session_version, oidc_issuer, oidc_subject;

-- name: InsertOIDCUser :one
INSERT INTO "user" (id, email, name, password, oidc_issuer, oidc_subject)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT DO NOTHING
RETURNING id, email, name, disabled_at, session_version, oidc_issuer, oidc_subject;

-- name: RevokeUserSessions :exec
UPDATE "user"
SET session_version = session_version + 1
WHERE id = $1;

-- name: DisableUser :one
UPDATE "user"
SET disabled_at = COALESCE(disabled_at, sqlc.arg('now')::timestamp),
    session_version = session_version + 1
WHERE id = sqlc.arg('id')
RETURNING id, email, name, disabled_at, session_version, oidc_issuer, oidc_subject;

-- name: EnableUser :one
UPDATE "user"
SET disabled_at = NULL
WHERE id = $1
RETURNING id, email, name, disabled_at, session_version, oidc_issuer, oidc_subject;

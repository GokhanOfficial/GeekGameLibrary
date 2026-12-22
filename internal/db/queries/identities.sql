-- name: GetUserByKratosID :one
SELECT * FROM users WHERE kratos_id = sqlc.arg(kratos_id);

-- Users of the former OIDC sign-in that no Kratos identity has claimed yet.
-- Two rows are enough to notice an ambiguous match.
-- name: ListUnlinkedUsersByLegacySubject :many
SELECT DISTINCT u.id
FROM users u
JOIN user_oidc_identities oi ON oi.user_id = u.id
WHERE oi.subject = ? AND u.kratos_id IS NULL
LIMIT 2;

-- name: ListUnlinkedUsersByLegacyEmail :many
SELECT DISTINCT u.id
FROM users u
JOIN user_oidc_identities oi ON oi.user_id = u.id
WHERE oi.email != '' AND LOWER(oi.email) = LOWER(sqlc.arg(email)) AND u.kratos_id IS NULL
LIMIT 2;

-- One-time: a linked user is never re-pointed at another identity here.
-- name: LinkUserToKratos :execrows
UPDATE users SET kratos_id = ? WHERE id = ? AND kratos_id IS NULL;

-- Operator command only (ggl link-user).
-- name: SetUserKratosID :execrows
UPDATE users SET kratos_id = ? WHERE id = ?;

-- name: CreateSession :one
INSERT INTO sessions (token_hash, user_id, created_at, expires_at, last_seen_at, user_agent)
VALUES (?, ?, ?, ?, ?, ?)
RETURNING id;

-- Session plus the user fields every authenticated request needs.
-- name: GetSessionByTokenHash :one
SELECT s.id, s.user_id, s.expires_at, s.last_seen_at, u.role, u.disabled_at
FROM sessions s
JOIN users u ON u.id = s.user_id
WHERE s.token_hash = ?;

-- name: TouchSession :exec
UPDATE sessions SET last_seen_at = ?, expires_at = ? WHERE id = ?;

-- name: DeleteSession :exec
DELETE FROM sessions WHERE id = ?;

-- name: DeleteUserSession :execrows
DELETE FROM sessions WHERE id = ? AND user_id = ?;

-- name: DeleteUserSessions :exec
DELETE FROM sessions WHERE user_id = ?;

-- name: DeleteUserSessionsExcept :exec
DELETE FROM sessions WHERE user_id = ? AND id != ?;

-- name: ListUserSessions :many
SELECT id, created_at, expires_at, last_seen_at, user_agent
FROM sessions
WHERE user_id = ? AND expires_at > ?
ORDER BY last_seen_at DESC, id DESC;

-- name: DeleteExpiredSessions :execrows
DELETE FROM sessions WHERE expires_at <= ?;

-- name: PruneUserSessions :exec
DELETE FROM sessions WHERE id IN (
    SELECT s.id FROM sessions AS s
    WHERE s.user_id = ? AND s.expires_at > ?
    ORDER BY s.created_at DESC, s.id DESC
    LIMIT -1 OFFSET 20
);

-- name: CreateInvite :one
INSERT INTO invites (token_hash, kind, group_id, created_by, max_uses, expires_at, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
RETURNING id;

-- name: GetInviteByTokenHash :one
-- The creator's current authority comes along, so use-time checks run against
-- the same snapshot as the consuming transaction: creator_role and
-- creator_disabled_at are NULL when the creator was deleted, and
-- creator_group_role is NULL when the creator is not (or no longer) a member.
SELECT i.id, i.kind, i.group_id, i.created_by, i.max_uses, i.use_count, i.expires_at, i.revoked_at,
       g.name AS group_name,
       u.role AS creator_role, u.disabled_at AS creator_disabled_at,
       gm.role AS creator_group_role
FROM invites i
LEFT JOIN groups g ON g.id = i.group_id
LEFT JOIN users u ON u.id = i.created_by
LEFT JOIN group_members gm ON gm.group_id = i.group_id AND gm.user_id = i.created_by
WHERE i.token_hash = ?;

-- Atomic single-use accounting: zero rows affected means the invite is used
-- up, revoked or expired (or raced by another consumer).
-- name: ConsumeInvite :execrows
UPDATE invites SET use_count = use_count + 1
WHERE id = ? AND use_count < max_uses AND revoked_at IS NULL AND expires_at > ?;

-- Gives back a use that did not lead to an account.
-- name: RefundInvite :exec
UPDATE invites SET use_count = use_count - 1 WHERE id = ? AND use_count > 0;

-- name: ListGroupInvites :many
SELECT i.id, i.max_uses, i.use_count, i.expires_at, i.revoked_at, i.created_at,
       u.display_name AS creator_name
FROM invites i
LEFT JOIN users u ON u.id = i.created_by
WHERE i.group_id = ?
ORDER BY i.created_at DESC, i.id DESC;

-- Admin listing. kind is 'instance', 'group' or '' for every invite.
-- name: ListInvites :many
SELECT i.id, i.kind, i.group_id, i.max_uses, i.use_count, i.expires_at, i.revoked_at, i.created_at,
       u.display_name AS creator_name, g.name AS group_name
FROM invites i
LEFT JOIN users u ON u.id = i.created_by
LEFT JOIN groups g ON g.id = i.group_id
WHERE (CAST(sqlc.arg(kind) AS TEXT) = '' OR i.kind = sqlc.arg(kind))
ORDER BY i.created_at DESC, i.id DESC;

-- name: RevokeGroupInvite :execrows
UPDATE invites SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ? AND group_id = ?;

-- Admin: any invite, either kind.
-- name: RevokeInvite :execrows
UPDATE invites SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?;

-- name: RevokeUserInvites :execrows
UPDATE invites SET revoked_at = COALESCE(revoked_at, ?) WHERE created_by = ?;

-- An admin who loses the role loses the instance invites made with it.
-- name: RevokeUserInstanceInvites :execrows
UPDATE invites SET revoked_at = COALESCE(revoked_at, sqlc.arg(revoked_at))
WHERE created_by = sqlc.arg(created_by) AND kind = 'instance';

-- name: RevokeAllGroupInvites :execrows
UPDATE invites SET revoked_at = COALESCE(revoked_at, ?) WHERE group_id = ?;

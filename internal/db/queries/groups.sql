-- name: CreateGroup :one
INSERT INTO groups (name, created_by, created_at) VALUES (?, ?, ?)
RETURNING id;

-- name: GetGroup :one
SELECT * FROM groups WHERE id = ?;

-- name: RenameGroup :exec
UPDATE groups SET name = ? WHERE id = ?;

-- name: DeleteGroup :exec
DELETE FROM groups WHERE id = ?;

-- A user's groups in join order, with their role and the member count.
-- name: ListUserGroups :many
SELECT g.id, g.name, g.created_at, gm.role, gm.joined_at,
       (SELECT COUNT(*) FROM group_members m WHERE m.group_id = g.id) AS member_count
FROM group_members gm
JOIN groups g ON g.id = gm.group_id
WHERE gm.user_id = ?
ORDER BY gm.joined_at, g.id;

-- name: GetMembership :one
SELECT role, joined_at FROM group_members WHERE group_id = ? AND user_id = ?;

-- Owner first, then by seniority.
-- name: ListGroupMembers :many
SELECT gm.user_id, gm.role, gm.joined_at, u.display_name, u.avatar_hue
FROM group_members gm
JOIN users u ON u.id = gm.user_id
WHERE gm.group_id = ?
ORDER BY (gm.role = 'owner') DESC, gm.joined_at, gm.user_id;

-- name: CountGroupMembers :one
SELECT COUNT(*) FROM group_members WHERE group_id = ?;

-- name: AddGroupMember :exec
INSERT INTO group_members (group_id, user_id, role, joined_at) VALUES (?, ?, ?, ?);

-- name: RemoveGroupMember :execrows
DELETE FROM group_members WHERE group_id = ? AND user_id = ?;

-- name: SetMemberRole :execrows
UPDATE group_members SET role = ? WHERE group_id = ? AND user_id = ?;

-- name: ListOwnedGroupIDs :many
SELECT group_id FROM group_members WHERE user_id = ? AND role = 'owner' ORDER BY group_id;

-- The longest-standing member other than the given user; enabled users first.
-- name: PickSuccessor :one
SELECT gm.user_id
FROM group_members gm
JOIN users u ON u.id = gm.user_id
WHERE gm.group_id = sqlc.arg(group_id) AND gm.user_id != sqlc.arg(user_id)
ORDER BY (u.disabled_at IS NOT NULL), gm.joined_at, gm.user_id
LIMIT 1;

-- First joined group becomes the default (D4).
-- name: SetDefaultGroupIfNull :exec
UPDATE users SET default_group_id = sqlc.arg(group_id)
WHERE id = sqlc.arg(user_id) AND default_group_id IS NULL;

-- After the user's membership row is gone: when it was their default group,
-- fall back to their earliest-joined remaining group, or NULL.
-- name: ReassignDefaultAfterLeave :exec
UPDATE users SET default_group_id = (
    SELECT gm.group_id FROM group_members gm
    WHERE gm.user_id = users.id
    ORDER BY gm.joined_at, gm.group_id
    LIMIT 1
)
WHERE id = sqlc.arg(user_id) AND default_group_id = sqlc.arg(group_id);

-- Before a group row is deleted: everyone whose default it is moves to their
-- earliest-joined other group, or NULL.
-- name: ReassignDefaultForDeletedGroup :exec
UPDATE users SET default_group_id = (
    SELECT gm.group_id FROM group_members gm
    WHERE gm.user_id = users.id AND gm.group_id != sqlc.arg(group_id)
    ORDER BY gm.joined_at, gm.group_id
    LIMIT 1
)
WHERE default_group_id = sqlc.arg(group_id);

-- name: SetUserDefaultGroup :exec
UPDATE users SET default_group_id = ? WHERE id = ?;

-- name: CreateGroupJoinRequest :exec
INSERT OR IGNORE INTO group_join_requests (group_id, target_user_id, invited_by, created_at)
SELECT sqlc.arg(group_id), sqlc.arg(target_user_id), sqlc.arg(invited_by), sqlc.arg(created_at)
WHERE (SELECT count(*) FROM group_join_requests WHERE target_user_id = sqlc.arg(target_user_id)) < 20;

-- Incoming join requests for a target user whose inviter is still an enabled
-- owner of the group.
-- name: ListIncomingGroupJoinRequests :many
SELECT r.id, r.group_id, g.name AS group_name,
       r.invited_by, u.display_name AS inviter_display_name, u.avatar_hue AS inviter_avatar_hue,
       r.created_at
FROM group_join_requests r
JOIN groups g ON g.id = r.group_id
JOIN users u ON u.id = r.invited_by
JOIN group_members gm ON gm.group_id = r.group_id AND gm.user_id = r.invited_by
WHERE r.target_user_id = ?
  AND u.disabled_at IS NULL
  AND gm.role = 'owner'
ORDER BY r.created_at DESC, r.id DESC;

-- Loads one join request with current group, target and inviter authority so
-- accept-time checks run against the same transaction snapshot.
-- name: GetGroupJoinRequest :one
SELECT r.id, r.group_id, r.target_user_id, r.invited_by, r.created_at,
       g.name AS group_name, g.created_at AS group_created_at,
       tu.disabled_at AS target_disabled_at,
       iu.disabled_at AS inviter_disabled_at,
       gm.role AS inviter_group_role
FROM group_join_requests r
JOIN groups g ON g.id = r.group_id
JOIN users tu ON tu.id = r.target_user_id
LEFT JOIN users iu ON iu.id = r.invited_by
LEFT JOIN group_members gm ON gm.group_id = r.group_id AND gm.user_id = r.invited_by
WHERE r.id = ?;

-- name: DeleteGroupJoinRequestByID :execrows
DELETE FROM group_join_requests WHERE id = ?;

-- name: DeleteGroupJoinRequestForTarget :execrows
DELETE FROM group_join_requests WHERE id = ? AND target_user_id = ?;

-- name: DeleteGroupJoinRequestByGroupAndTarget :exec
DELETE FROM group_join_requests WHERE group_id = ? AND target_user_id = ?;

-- name: DeleteGroupJoinRequestsByGroup :exec
DELETE FROM group_join_requests WHERE group_id = ?;

-- name: DeleteGroupJoinRequestsByUser :exec
DELETE FROM group_join_requests WHERE invited_by = sqlc.arg(user_id) OR target_user_id = sqlc.arg(user_id);

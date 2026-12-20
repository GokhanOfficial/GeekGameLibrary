-- Library reads. Visibility rules live here and nowhere else: only
-- ownerships that are not missing count, products must be matched to a game,
-- and group scopes exclude disabled members. Group rows carry a `hidden`
-- flag instead of dropping hidden rows so the caller can still tell a viewer
-- that they own a game they hid.

-- name: LibPersonalRows :many
SELECT p.game_id, a.user_id, p.store, o.account_id, o.first_seen_at,
       o.playtime_minutes, o.last_played_at, CAST(0 AS INTEGER) AS hidden
FROM store_accounts a
JOIN ownerships o ON o.account_id = a.id AND o.missing_since IS NULL
JOIN store_products p ON p.id = o.product_id AND p.game_id IS NOT NULL
WHERE a.user_id = ?;

-- name: LibGroupRows :many
SELECT p.game_id, a.user_id, p.store, o.account_id, o.first_seen_at,
       o.playtime_minutes, o.last_played_at,
       CAST(h.user_id IS NOT NULL AS INTEGER) AS hidden
FROM group_members gm
JOIN users u ON u.id = gm.user_id AND u.disabled_at IS NULL
JOIN store_accounts a ON a.user_id = gm.user_id
JOIN ownerships o ON o.account_id = a.id AND o.missing_since IS NULL
JOIN store_products p ON p.id = o.product_id AND p.game_id IS NOT NULL
LEFT JOIN hidden_games h ON h.user_id = gm.user_id AND h.game_id = p.game_id
WHERE gm.group_id = ?;

-- name: LibPersonalOwnershipByGames :many
SELECT p.game_id, a.user_id, CAST(0 AS INTEGER) AS hidden
FROM store_products p
JOIN ownerships o ON o.product_id = p.id AND o.missing_since IS NULL
JOIN store_accounts a ON a.id = o.account_id
WHERE a.user_id = ? AND p.game_id IN (sqlc.slice('game_ids'));

-- name: LibGroupOwnershipByGames :many
SELECT p.game_id, a.user_id, CAST(h.user_id IS NOT NULL AS INTEGER) AS hidden
FROM store_products p
JOIN ownerships o ON o.product_id = p.id AND o.missing_since IS NULL
JOIN store_accounts a ON a.id = o.account_id
JOIN group_members gm ON gm.user_id = a.user_id
JOIN users u ON u.id = gm.user_id AND u.disabled_at IS NULL
LEFT JOIN hidden_games h ON h.user_id = a.user_id AND h.game_id = p.game_id
WHERE gm.group_id = ? AND p.game_id IN (sqlc.slice('game_ids'));

-- The visible IDs already came from the scope's ownership rows.
-- name: LibGameIndex :many
SELECT id, sort_title,
       CAST(CASE WHEN sqlc.arg(needle) != '' THEN title ELSE '' END AS TEXT) AS title,
       CAST(CASE WHEN sqlc.arg(needle) != '' THEN genres ELSE '' END AS TEXT) AS genres,
       igdb_id, igdb_rating_count, igdb_critic_count, igdb_hypes, igdb_age_ratings_count
FROM games WHERE id IN (sqlc.slice('ids'));

-- name: LibGamesByIDs :many
SELECT * FROM games WHERE id IN (sqlc.slice('ids'));

-- name: LibGroupName :one
SELECT g.id, g.name
FROM groups g
JOIN group_members gm ON gm.group_id = g.id
WHERE g.id = ? AND gm.user_id = ?;

-- name: LibGroupMembers :many
SELECT u.id, u.display_name, u.avatar_hue
FROM group_members gm
JOIN users u ON u.id = gm.user_id AND u.disabled_at IS NULL
WHERE gm.group_id = ?
ORDER BY gm.joined_at, u.id;

-- name: LibUserBrief :one
SELECT id, display_name, avatar_hue FROM users WHERE id = ?;

-- name: LibMyGroups :many
SELECT g.id, g.name
FROM group_members gm
JOIN groups g ON g.id = gm.group_id
WHERE gm.user_id = ?
ORDER BY gm.joined_at, g.id;

-- name: LibMembersOfMyGroups :many
SELECT gm.group_id, u.id AS user_id, u.display_name, u.avatar_hue
FROM group_members me
JOIN group_members gm ON gm.group_id = me.group_id
JOIN users u ON u.id = gm.user_id AND u.disabled_at IS NULL
WHERE me.user_id = ?
ORDER BY gm.group_id, gm.joined_at, u.id;

-- Share the visible rows across member and group counts.
-- name: LibGameCounts :many
WITH visible AS (
SELECT DISTINCT gm.group_id, a.user_id, p.game_id
FROM group_members me
JOIN group_members gm ON gm.group_id = me.group_id
JOIN users u ON u.id = gm.user_id AND u.disabled_at IS NULL
JOIN store_accounts a ON a.user_id = gm.user_id
JOIN ownerships o ON o.account_id = a.id AND o.missing_since IS NULL
JOIN store_products p ON p.id = o.product_id AND p.game_id IS NOT NULL
LEFT JOIN hidden_games h ON h.user_id = gm.user_id AND h.game_id = p.game_id
WHERE me.user_id = ? AND h.user_id IS NULL
)
SELECT group_id, user_id, COUNT(*) AS games, CAST(0 AS INTEGER) AS is_group
FROM visible GROUP BY group_id, user_id
UNION ALL
SELECT group_id, 0, COUNT(DISTINCT game_id), 1 FROM visible GROUP BY group_id;

-- name: LibPersonalGameCount :one
SELECT COUNT(DISTINCT p.game_id)
FROM store_accounts a
JOIN ownerships o ON o.account_id = a.id AND o.missing_since IS NULL
JOIN store_products p ON p.id = o.product_id AND p.game_id IS NOT NULL
WHERE a.user_id = ?;

-- Per-entry rows of one game for the detail view.
-- name: LibPersonalEntries :many
SELECT a.user_id, a.display_name AS account_name, p.store, p.launch_ref, p.store_url,
       o.playtime_minutes, o.last_played_at, CAST(0 AS INTEGER) AS hidden
FROM store_accounts a
JOIN ownerships o ON o.account_id = a.id AND o.missing_since IS NULL
JOIN store_products p ON p.id = o.product_id
WHERE a.user_id = ? AND p.game_id = ?
ORDER BY a.id, p.id;

-- name: LibGroupEntries :many
SELECT a.user_id, a.display_name AS account_name, p.store, p.launch_ref, p.store_url,
       o.playtime_minutes, o.last_played_at,
       CAST(h.user_id IS NOT NULL AS INTEGER) AS hidden
FROM group_members gm
JOIN users u ON u.id = gm.user_id AND u.disabled_at IS NULL
JOIN store_accounts a ON a.user_id = gm.user_id
JOIN ownerships o ON o.account_id = a.id AND o.missing_since IS NULL
JOIN store_products p ON p.id = o.product_id
LEFT JOIN hidden_games h ON h.user_id = gm.user_id AND h.game_id = p.game_id
WHERE gm.group_id = ? AND p.game_id = ?
ORDER BY a.id, p.id;

-- name: LibGetGame :one
SELECT * FROM games WHERE id = ?;

-- name: LibIsHidden :one
SELECT COUNT(*) FROM hidden_games WHERE user_id = ? AND game_id = ?;

-- Hiding requires owning the game (a non-missing ownership).
-- name: LibOwnsGame :one
SELECT COUNT(*)
FROM store_accounts a
JOIN ownerships o ON o.account_id = a.id AND o.missing_since IS NULL
JOIN store_products p ON p.id = o.product_id
WHERE a.user_id = ? AND p.game_id = ?;

-- name: LibHideGame :exec
INSERT OR IGNORE INTO hidden_games (user_id, game_id, created_at) VALUES (?, ?, ?);

-- name: LibUnhideGame :exec
DELETE FROM hidden_games WHERE user_id = ? AND game_id = ?;

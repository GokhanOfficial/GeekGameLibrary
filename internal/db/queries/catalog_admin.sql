-- Admin catalog: search canonical games with their products, merge and split.

-- Everything the admin search looks at, in display order. The match itself runs
-- in Go, because SQLite folds case for ASCII letters only.
-- name: AdminSearchIndex :many
SELECT g.id, g.title, CAST(COALESCE(group_concat(p.title, char(10)), '') AS TEXT) AS product_titles
FROM games g LEFT JOIN store_products p ON p.game_id = g.id
GROUP BY g.id
ORDER BY g.sort_title COLLATE NOCASE, g.id;

-- name: AdminGamesByID :many
SELECT * FROM games WHERE id IN (sqlc.slice('ids'));

-- name: AdminProductsOfGames :many
SELECT id, game_id, store, store_product_id, title, match_source, match_locked
FROM store_products
WHERE game_id IN (sqlc.slice('game_ids'))
ORDER BY game_id, id;

-- name: AdminMoveProducts :execrows
UPDATE store_products
SET game_id = ?, match_source = 'manual', match_locked = 1, matched_at = ?
WHERE game_id = ?;

-- name: AdminLockProduct :exec
UPDATE store_products
SET game_id = ?, match_source = 'manual', match_locked = 1, matched_at = ?
WHERE id = ?;

-- name: AdminInsertGame :one
INSERT INTO games (title, sort_title, normalized_title, cover_url, hero_url, created_at)
VALUES (?, ?, ?, ?, ?, ?)
RETURNING id;

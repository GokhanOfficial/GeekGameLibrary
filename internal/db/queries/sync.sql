-- Sync runs: due accounts, status transitions and the catalog/ownership upserts.

-- name: SyncListDue :many
SELECT id FROM store_accounts
WHERE next_sync_at <= ? AND status != 'needs_reauth'
ORDER BY next_sync_at
LIMIT ?;

-- Records a failed or non-applied run. Data rows are untouched.
-- name: SyncSetStatus :exec
UPDATE store_accounts
SET status = ?, status_code = ?, last_error = ?, last_sync_at = ?, next_sync_at = ?
WHERE id = ?;

-- Rate limiting changes nothing but the retry time.
-- name: SyncSetNext :exec
UPDATE store_accounts SET next_sync_at = ? WHERE id = ?;

-- name: SyncSetSuccess :exec
UPDATE store_accounts
SET status = 'ok', status_code = NULL, last_error = NULL, item_count = sqlc.arg(item_count),
    last_sync_at = sqlc.arg(at), last_success_at = sqlc.arg(at), next_sync_at = sqlc.arg(next_sync_at)
WHERE id = sqlc.arg(id);

-- name: SyncKnownGOGArtwork :many
SELECT p.store_product_id, p.cover_url, p.hero_url
FROM ownerships o JOIN store_products p ON p.id = o.product_id
WHERE o.account_id = ? AND p.store = 'gog'
  AND p.cover_url IS NOT NULL AND p.hero_url IS NOT NULL;

-- name: SyncListOwnedProductIDs :many
SELECT product_id FROM ownerships WHERE account_id = ? AND missing_since IS NULL;

-- name: SyncMarkMissing :exec
UPDATE ownerships SET missing_since = COALESCE(missing_since, ?)
WHERE account_id = ? AND product_id = ?;

-- name: SyncPurgeMissing :execrows
DELETE FROM ownerships
WHERE account_id = ? AND missing_since IS NOT NULL AND missing_since < ?;

-- Products nobody owns any more, then games without products.
-- name: SyncDeleteOrphanProducts :execrows
DELETE FROM store_products
WHERE NOT EXISTS (SELECT 1 FROM ownerships o WHERE o.product_id = store_products.id);

-- name: SyncDeleteOrphanGames :execrows
DELETE FROM games
WHERE NOT EXISTS (SELECT 1 FROM store_products p WHERE p.game_id = games.id);

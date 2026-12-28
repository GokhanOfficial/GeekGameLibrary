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

-- A listed product without catalog data is still owned. Returns no row when the
-- account does not own it yet.
-- name: SyncKeepOwned :one
UPDATE ownerships SET missing_since = NULL, last_seen_at = sqlc.arg(at)
WHERE account_id = sqlc.arg(account_id)
  AND product_id = (SELECT p.id FROM store_products p
                    WHERE p.store = sqlc.arg(store) AND p.store_product_id = sqlc.arg(store_product_id))
RETURNING product_id;

-- Artwork a sync brought for the account's products reaches games that were
-- created without it. Like MatchFillGameArtwork, a store hero only replaces a
-- missing one or the IGDB fallback (D28).
-- name: SyncFillGameArtwork :exec
UPDATE games
SET cover_url = COALESCE(NULLIF(cover_url, ''),
        (SELECT p.cover_url FROM store_products p
         WHERE p.game_id = games.id AND p.cover_url IS NOT NULL AND p.cover_url != ''
         ORDER BY CASE p.store WHEN 'steam' THEN 0 WHEN 'epic' THEN 1 WHEN 'gog' THEN 2 ELSE 3 END, p.id
         LIMIT 1)),
    hero_url = COALESCE(CASE WHEN hero_source != 'igdb' THEN NULLIF(hero_url, '') END,
        (SELECT p.hero_url FROM store_products p
         WHERE p.game_id = games.id AND p.hero_url IS NOT NULL AND p.hero_url != ''
         ORDER BY CASE p.store WHEN 'steam' THEN 0 WHEN 'epic' THEN 1 WHEN 'gog' THEN 2 ELSE 3 END, p.id
         LIMIT 1),
        hero_url),
    hero_source = CASE
        WHEN (hero_url IS NULL OR hero_url = '' OR hero_source = 'igdb')
             AND EXISTS (SELECT 1 FROM store_products p WHERE p.game_id = games.id AND p.hero_url IS NOT NULL AND p.hero_url != '')
        THEN 'store'
        ELSE hero_source
    END
WHERE (cover_url IS NULL OR cover_url = '' OR hero_url IS NULL OR hero_url = '' OR hero_source = 'igdb')
  AND games.id IN (SELECT p.game_id FROM ownerships o JOIN store_products p ON p.id = o.product_id
             WHERE o.account_id = sqlc.arg(account_id) AND o.missing_since IS NULL);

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

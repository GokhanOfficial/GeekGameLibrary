-- name: GiveawayMarkMissing :exec
UPDATE giveaways SET missing_since = sqlc.arg(now) WHERE source = sqlc.arg(source) AND missing_since IS NULL;

-- name: GiveawayMarkEnded :exec
UPDATE giveaways SET missing_since = sqlc.arg(now)
WHERE source = sqlc.arg(source) AND external_id = sqlc.arg(external_id) AND missing_since IS NULL;

-- The first row is the running or last offer that ends latest.
-- name: GiveawayRuns :many
SELECT external_id, published_at, expires_at, missing_since FROM giveaways
WHERE source = sqlc.arg(source)
ORDER BY missing_since IS NOT NULL, expires_at DESC;

-- name: GiveawayUpsert :one
INSERT INTO giveaways (source, external_id, title, shop_id, shop_name, shop_store, redeem_store, requires,
                       url, details_url, is_mature, published_at, expires_at, note, last_seen_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(source, external_id) DO UPDATE SET
    title = excluded.title, shop_id = excluded.shop_id, shop_name = excluded.shop_name,
    shop_store = excluded.shop_store, redeem_store = excluded.redeem_store, requires = excluded.requires,
    url = excluded.url, details_url = excluded.details_url, is_mature = excluded.is_mature,
    published_at = excluded.published_at, expires_at = excluded.expires_at, note = excluded.note,
    last_seen_at = excluded.last_seen_at, missing_since = NULL
RETURNING id;

-- name: GiveawayReplaceGames :exec
DELETE FROM giveaway_games WHERE giveaway_id = ?;

-- name: GiveawayInsertGame :exec
INSERT INTO giveaway_games (giveaway_id, position, itad_game_id, store_ids, title, game_type, drm_free, boxart_url, banner_url, game_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GiveawayPurge :exec
DELETE FROM giveaways WHERE source = sqlc.arg(source)
  AND (missing_since <= sqlc.arg(cutoff) OR expires_at <= sqlc.arg(cutoff));

-- name: GiveawaySetUpdatedAt :exec
INSERT INTO giveaway_sync (source, updated_at) VALUES (?, ?)
ON CONFLICT(source) DO UPDATE SET updated_at = excluded.updated_at, last_error = NULL;

-- name: GiveawaySetNextSwitch :exec
INSERT INTO giveaway_sync (source, next_switch_at, next_switch_offer) VALUES (?, ?, ?)
ON CONFLICT(source) DO UPDATE SET next_switch_at = excluded.next_switch_at, next_switch_offer = excluded.next_switch_offer;

-- name: GiveawayNextSwitch :one
SELECT next_switch_at, next_switch_offer FROM giveaway_sync WHERE source = ?;

-- name: GiveawaySetError :exec
INSERT INTO giveaway_sync (source, last_error) VALUES (?, ?)
ON CONFLICT(source) DO UPDATE SET last_error = excluded.last_error;

-- name: GiveawaySourceSync :many
SELECT * FROM giveaway_sync;

-- name: GiveawayList :many
SELECT * FROM giveaways
WHERE missing_since IS NULL
  AND published_at <= sqlc.arg(now) AND (expires_at IS NULL OR expires_at > sqlc.arg(now))
  AND is_mature <= sqlc.arg(include_mature)
ORDER BY expires_at IS NULL, expires_at, published_at DESC, id;

-- name: GiveawayListGames :many
SELECT * FROM giveaway_games WHERE giveaway_id IN (sqlc.slice('giveaway_ids'))
ORDER BY giveaway_id, position;

-- name: ITADGetLookup :one
SELECT shop_ids, checked_at FROM itad_games WHERE itad_id = ?;

-- name: ITADSetLookup :exec
INSERT INTO itad_games (itad_id, shop_ids, checked_at) VALUES (?, ?, ?)
ON CONFLICT(itad_id) DO UPDATE SET shop_ids = excluded.shop_ids, checked_at = excluded.checked_at;

-- name: ITADPurgeLookups :exec
DELETE FROM itad_games WHERE checked_at <= sqlc.arg(cutoff);

-- Each input is a [store, product ID] pair. Probe the composite unique index.
-- name: GiveawayGamesByProducts :many
SELECT p.store, p.store_product_id, p.game_id
FROM json_each(sqlc.arg(pairs)) AS pair
CROSS JOIN store_products p
WHERE p.store = json_extract(pair.value, '$[0]')
  AND p.store_product_id = json_extract(pair.value, '$[1]')
  AND p.game_id IS NOT NULL;

-- Include games without products for the unrestricted fallback.
-- name: GiveawayGamesByTitles :many
SELECT DISTINCT g.id, g.normalized_title, g.igdb_normalized_title,
       CAST(COALESCE(p.store, '') AS TEXT) AS store
FROM games g LEFT JOIN store_products p ON p.game_id = g.id
WHERE g.normalized_title IN (sqlc.slice('titles'))
   OR g.igdb_normalized_title IN (sqlc.slice('aliases'));

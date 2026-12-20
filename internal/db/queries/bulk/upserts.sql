-- Artwork and link fields keep their stored value when the new one is NULL.
-- name: SyncUpsertProduct :one
INSERT INTO store_products (store, store_product_id, title, cover_url, hero_url, launch_ref, store_url, raw, external_ids, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (store, store_product_id) DO UPDATE SET
    title      = excluded.title,
    cover_url  = COALESCE(excluded.cover_url, store_products.cover_url),
    hero_url   = COALESCE(excluded.hero_url, store_products.hero_url),
    launch_ref = COALESCE(excluded.launch_ref, store_products.launch_ref),
    store_url  = COALESCE(excluded.store_url, store_products.store_url),
    raw        = COALESCE(excluded.raw, store_products.raw),
    external_ids = COALESCE(excluded.external_ids, store_products.external_ids),
    -- New or changed external ids queue the product for another IGDB lookup.
    -- SET expressions see the row as it was before this update.
    igdb_checked_at = CASE
        WHEN excluded.external_ids IS NOT NULL AND excluded.external_ids IS NOT store_products.external_ids THEN NULL
        ELSE store_products.igdb_checked_at END,
    updated_at = excluded.updated_at
RETURNING id;

-- A returning item clears missing_since. Playtime keeps its last known value
-- when the store stops reporting it.
-- name: SyncUpsertOwnership :exec
INSERT INTO ownerships (account_id, product_id, playtime_minutes, last_played_at, first_seen_at, last_seen_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (account_id, product_id) DO UPDATE SET
    playtime_minutes = COALESCE(excluded.playtime_minutes, ownerships.playtime_minutes),
    last_played_at   = COALESCE(excluded.last_played_at, ownerships.last_played_at),
    last_seen_at     = excluded.last_seen_at,
    missing_since    = NULL;

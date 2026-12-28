-- Title matching of store products onto canonical games.

-- name: MatchListUnmatched :many
SELECT * FROM store_products
WHERE game_id IS NULL AND match_locked = 0
ORDER BY id
LIMIT ?;

-- Oldest game wins so the result is stable; IGDB-backed games come first, and
-- among the others a game without locked products (a manual decision) wins. When
-- several IGDB games are known under the title (a remake, say) none is chosen.
-- name: MatchFindGameByTitle :one
SELECT g.id FROM games g
WHERE g.normalized_title = sqlc.arg(title)
  AND (g.igdb_id IS NULL
       OR (SELECT COUNT(*) FROM games other
           WHERE other.igdb_id IS NOT NULL
             AND (other.normalized_title = sqlc.arg(title) OR other.igdb_normalized_title = sqlc.arg(title))) = 1)
ORDER BY g.igdb_id IS NULL,
         g.igdb_id IS NULL AND EXISTS (SELECT 1 FROM store_products p WHERE p.game_id = g.id AND p.match_locked = 1),
         g.id
LIMIT 1;

-- name: MatchInsertGame :one
INSERT INTO games (title, sort_title, normalized_title, cover_url, hero_url, created_at)
VALUES (?, ?, ?, ?, ?, ?)
RETURNING id;

-- Fill artwork a game does not have yet. Existing values stay, except that a
-- store hero replaces the IGDB fallback (D28).
-- name: MatchFillGameArtwork :exec
UPDATE games
SET cover_url = COALESCE(cover_url, sqlc.narg(cover_url)),
    hero_url  = COALESCE(CASE WHEN hero_source != 'igdb' THEN NULLIF(hero_url, '') END, sqlc.narg(hero_url), hero_url),
    hero_source = CASE WHEN (hero_url IS NULL OR hero_url = '' OR hero_source = 'igdb') AND sqlc.narg(hero_url) IS NOT NULL
                       THEN 'store' ELSE hero_source END
WHERE id = sqlc.arg(id);

-- A game that gains a Steam product can be looked up at SteamGridDB by AppID.
-- name: MatchClearGameBannerCheck :exec
UPDATE games SET sgdb_checked_at = NULL WHERE id = sqlc.arg(id) AND hero_source != 'steamgriddb';

-- The same for a game about to absorb the unlocked products of another.
-- name: MatchClearAbsorbingGameBannerCheck :exec
UPDATE games SET sgdb_checked_at = NULL
WHERE games.id = sqlc.arg(target_id) AND hero_source != 'steamgriddb'
  AND EXISTS (SELECT 1 FROM store_products p
              WHERE p.game_id = sqlc.arg(source_id) AND p.store = 'steam' AND p.match_locked = 0);

-- Locked products are never touched by automation.
-- name: MatchSetProduct :execrows
UPDATE store_products
SET game_id = ?, match_source = ?, matched_at = ?
WHERE id = ? AND match_locked = 0;

-- IGDB matching. Every write on a product carries match_locked = 0: locked
-- products are never touched by automation.

-- Products nobody has looked up at IGDB yet (the backfill queue).
-- name: MatchListIGDBPending :many
SELECT * FROM store_products
WHERE igdb_checked_at IS NULL AND match_locked = 0
ORDER BY id
LIMIT ?;

-- Products IGDB did not know when they were last checked.
-- name: MatchListIGDBStale :many
SELECT * FROM store_products
WHERE igdb_id IS NULL AND igdb_checked_at IS NOT NULL AND igdb_checked_at < ? AND match_locked = 0
ORDER BY igdb_checked_at, id
LIMIT ?;

-- name: MatchCountIGDBPending :one
SELECT COUNT(*) FROM store_products WHERE igdb_checked_at IS NULL AND match_locked = 0;

-- name: MatchGetProduct :one
SELECT * FROM store_products WHERE id = ?;

-- name: MatchMarkProductChecked :execrows
UPDATE store_products
SET igdb_id = sqlc.narg(igdb_id), igdb_checked_at = sqlc.arg(checked_at)
WHERE id = sqlc.arg(id) AND match_locked = 0;

-- name: MatchGetGame :one
SELECT * FROM games WHERE id = ?;

-- name: MatchGameByIGDB :one
SELECT * FROM games WHERE igdb_id = ?;

-- name: MatchSetGameIGDB :execrows
UPDATE games SET igdb_id = ? WHERE id = ? AND igdb_id IS NULL;

-- Other products of a game that IGDB resolved to a different game.
-- name: MatchSiblingConflicts :one
SELECT COUNT(*) FROM store_products
WHERE game_id = ? AND id != ? AND igdb_id IS NOT NULL AND igdb_id != ?;

-- name: MatchInsertIGDBGame :one
INSERT INTO games (title, sort_title, normalized_title, igdb_id, cover_url, hero_url, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
RETURNING id;

-- Games without an IGDB id that automation may absorb into the IGDB game
-- igdb_id: same title, no locked product, no product resolved elsewhere.
-- name: MatchListUnclaimedByTitle :many
SELECT g.id, g.cover_url, g.hero_url FROM games g
WHERE g.igdb_id IS NULL AND g.normalized_title = sqlc.arg(normalized_title)
  AND NOT EXISTS (SELECT 1 FROM store_products p
                  WHERE p.game_id = g.id AND (p.match_locked = 1 OR p.igdb_id != sqlc.arg(igdb_id)))
ORDER BY g.id;

-- Games without an IGDB id, locked product or IGDB-resolved product: the
-- candidates of duplicate reconciliation.
-- name: MatchHasDuplicateCandidates :one
SELECT CAST(EXISTS (
    SELECT 1 FROM games g
    WHERE g.igdb_id IS NULL AND g.normalized_title NOT LIKE '~%'
      AND NOT EXISTS (SELECT 1 FROM store_products p
                      WHERE p.game_id = g.id AND (p.match_locked = 1 OR p.igdb_id IS NOT NULL))
      AND (EXISTS (SELECT 1 FROM games other
                   WHERE other.normalized_title = g.normalized_title AND other.id != g.id)
        OR EXISTS (SELECT 1 FROM games other
                   WHERE other.igdb_normalized_title = g.normalized_title AND other.igdb_id IS NOT NULL))
) AS INTEGER);

-- name: MatchListUnclaimedGames :many
SELECT g.id, g.normalized_title, g.cover_url, g.hero_url FROM games g
WHERE g.igdb_id IS NULL
  AND NOT EXISTS (SELECT 1 FROM store_products p
                  WHERE p.game_id = g.id AND (p.match_locked = 1 OR p.igdb_id IS NOT NULL))
ORDER BY g.id;

-- name: MatchListIGDBGameTitles :many
SELECT id, normalized_title, igdb_normalized_title FROM games
WHERE igdb_id IS NOT NULL
ORDER BY id;

-- Other IGDB games known under a title: more than one makes a title ambiguous.
-- name: MatchCountOtherIGDBByTitle :one
SELECT COUNT(*) FROM games
WHERE igdb_id IS NOT NULL AND id != sqlc.arg(id)
  AND (normalized_title = sqlc.arg(title) OR igdb_normalized_title = sqlc.arg(title));

-- name: MatchMoveUnlockedProducts :exec
UPDATE store_products
SET game_id      = sqlc.arg(target_id),
    match_source = CASE WHEN igdb_id IS NULL THEN 'title' ELSE 'igdb' END,
    matched_at   = sqlc.arg(matched_at)
WHERE game_id = sqlc.arg(source_id) AND match_locked = 0;

-- IGDB games with enrichment that was never fetched.
-- name: MatchCountMetadataPending :one
SELECT COUNT(*) FROM games WHERE igdb_id IS NOT NULL AND (
    metadata_updated_at IS NULL OR igdb_normalized_title IS NULL OR igdb_rating_count IS NULL OR ttb_checked_at IS NULL
);

-- name: MatchGameProductCount :one
SELECT COUNT(*) FROM store_products WHERE game_id = ?;

-- Hidden-game rows follow their game when it is absorbed into another.
-- name: MatchCopyHidden :exec
INSERT OR IGNORE INTO hidden_games (user_id, game_id, created_at)
SELECT h.user_id, sqlc.arg(target_id), h.created_at FROM hidden_games h WHERE h.game_id = sqlc.arg(source_id);

-- The same for one product that leaves its game while others stay: only users
-- who own that product hide its new game.
-- name: MatchCopyProductOwnerHidden :exec
INSERT OR IGNORE INTO hidden_games (user_id, game_id, created_at)
SELECT h.user_id, sqlc.arg(target_id), h.created_at
FROM hidden_games h
WHERE h.game_id = sqlc.arg(source_id)
  AND EXISTS (SELECT 1 FROM ownerships o JOIN store_accounts a ON a.id = o.account_id
              WHERE o.product_id = sqlc.arg(product_id) AND a.user_id = h.user_id);

-- name: MatchDeleteGame :exec
DELETE FROM games WHERE id = ?;

-- IGDB-backed games due for metadata or completion-time updates. Those due for
-- metadata come first, so games waiting only for times cannot hold them back.
-- name: MatchListGamesNeedingMetadata :many
WITH candidates AS (
    SELECT id, igdb_id, metadata_updated_at, ttb_checked_at,
           CAST((metadata_updated_at IS NULL OR metadata_updated_at < sqlc.narg(cutoff)
                 OR igdb_normalized_title IS NULL OR igdb_rating_count IS NULL) AS INTEGER) AS metadata_due
    FROM games
    WHERE igdb_id IS NOT NULL
)
SELECT id, igdb_id, metadata_due FROM candidates
WHERE metadata_due OR ttb_checked_at IS NULL OR ttb_checked_at < sqlc.narg(cutoff)
ORDER BY metadata_due DESC, metadata_updated_at, id
LIMIT sqlc.arg(batch_limit);

-- name: MatchApplyTimeToBeat :exec
UPDATE games
SET ttb_hastily_s = sqlc.narg(hastily),
    ttb_normally_s = sqlc.narg(normally),
    ttb_completely_s = sqlc.narg(completely),
    ttb_count = sqlc.narg(submission_count),
    ttb_checked_at = sqlc.narg(checked_at)
WHERE id = sqlc.arg(id) AND igdb_id = sqlc.narg(igdb_id)
  AND (ttb_checked_at IS NULL OR ttb_checked_at <= sqlc.narg(checked_at));

-- An empty batch records a successful check and preserves any cached times.
-- name: MatchTouchTimeToBeat :exec
UPDATE games
SET ttb_count = COALESCE(ttb_count, 0),
    ttb_checked_at = sqlc.narg(checked_at)
WHERE id = sqlc.arg(id) AND igdb_id = sqlc.narg(igdb_id)
  AND (ttb_checked_at IS NULL OR ttb_checked_at <= sqlc.narg(checked_at));

-- IGDB values replace store summary/genres/release_date/cover, but never
-- overwrite an existing hero banner: hero priority is SteamGridDB > store >
-- IGDB landscape fallback (D15). A game that gains its first Steam AppID here is
-- looked up at SteamGridDB again, now by AppID.
-- name: MatchApplyIGDBMetadata :exec
UPDATE games
SET summary                = COALESCE(sqlc.narg(summary), summary),
    genres                 = sqlc.arg(genres),
    release_date           = COALESCE(sqlc.narg(release_date), release_date),
    cover_url              = COALESCE(sqlc.narg(cover_url), cover_url),
    hero_url               = CASE WHEN hero_url IS NULL OR hero_url = '' THEN sqlc.narg(hero_url) ELSE hero_url END,
    hero_source            = CASE WHEN (hero_url IS NULL OR hero_url = '') AND sqlc.narg(hero_url) IS NOT NULL THEN 'igdb' ELSE hero_source END,
    metadata_source        = 'igdb',
    metadata_updated_at    = sqlc.arg(at),
    igdb_normalized_title  = COALESCE(sqlc.narg(igdb_normalized_title), igdb_normalized_title, ''),
    igdb_rating_count      = sqlc.arg(igdb_rating_count),
    igdb_critic_count      = sqlc.arg(igdb_critic_count),
    igdb_hypes             = sqlc.arg(igdb_hypes),
    igdb_age_ratings_count = sqlc.arg(igdb_age_ratings_count),
    igdb_steam_app_id      = COALESCE(sqlc.narg(igdb_steam_app_id), igdb_steam_app_id),
    sgdb_checked_at        = CASE
        WHEN sqlc.narg(igdb_steam_app_id) IS NOT NULL AND games.igdb_steam_app_id IS NULL AND hero_source != 'steamgriddb'
             AND NOT EXISTS (SELECT 1 FROM store_products p WHERE p.game_id = games.id AND p.store = 'steam')
        THEN NULL
        ELSE sgdb_checked_at
    END
WHERE games.id = sqlc.arg(id) AND games.igdb_id IS NOT NULL;

-- A game IGDB no longer knows is retried later, not in a loop.
-- name: MatchTouchGameMetadata :exec
UPDATE games
SET metadata_updated_at   = ?,
    igdb_normalized_title = COALESCE(igdb_normalized_title, ''),
    igdb_rating_count     = COALESCE(igdb_rating_count, -1)
WHERE id = ?;

-- SteamGridDB banner queue: games never checked or due for a periodic refresh.
-- Includes the linked Steam product id, else the AppID IGDB lists, so
-- SteamGridDB can be queried directly by Steam AppID without a title search.
-- name: MatchListGamesNeedingBanners :many
SELECT g.id, g.title,
       CAST(COALESCE((SELECT sp.store_product_id FROM store_products sp
                      WHERE sp.game_id = g.id AND sp.store = 'steam'
                      ORDER BY sp.id LIMIT 1), g.igdb_steam_app_id, '') AS TEXT) AS steam_app_id
FROM games g
WHERE g.sgdb_checked_at IS NULL OR g.sgdb_checked_at < ?
ORDER BY g.sgdb_checked_at, g.id
LIMIT ?;

-- name: MatchCountBannersPending :one
SELECT COUNT(*) FROM games WHERE sgdb_checked_at IS NULL;

-- name: MatchApplySteamGridDBBanner :exec
UPDATE games
SET hero_url        = sqlc.arg(hero_url),
    hero_source     = 'steamgriddb',
    sgdb_checked_at = sqlc.arg(at)
WHERE id = sqlc.arg(id);

-- name: MatchTouchGameBanner :exec
UPDATE games SET sgdb_checked_at = ? WHERE id = ?;

-- Restore store hero banners on games currently holding an IGDB banner, and
-- clear sgdb_checked_at so the background job re-fetches from SteamGridDB.
-- name: MatchRestoreStoreHeroesFromIGDB :exec
UPDATE games
SET hero_url = COALESCE(
        (SELECT sp.hero_url FROM store_products sp
         WHERE sp.game_id = games.id AND sp.hero_url IS NOT NULL AND sp.hero_url != ''
         ORDER BY CASE sp.store WHEN 'steam' THEN 0 WHEN 'epic' THEN 1 WHEN 'gog' THEN 2 ELSE 3 END, sp.id
         LIMIT 1),
        hero_url
    ),
    hero_source = CASE
        WHEN EXISTS (SELECT 1 FROM store_products sp WHERE sp.game_id = games.id AND sp.hero_url IS NOT NULL AND sp.hero_url != '')
        THEN 'store'
        ELSE hero_source
    END
WHERE hero_source = 'igdb' OR hero_url LIKE 'https://images.igdb.com/%';

-- name: MatchResetAllBanners :execrows
UPDATE games SET sgdb_checked_at = NULL;

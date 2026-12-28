-- Expanded editions ("Final Cut", "Royal") now resolve to their base game
-- through external ids too, as they already did through titles. Look up the
-- Steam and GOG products matched before that once more.

-- +goose Up
UPDATE store_products SET igdb_checked_at = NULL
WHERE match_locked = 0 AND store IN ('steam', 'gog') AND igdb_id IS NOT NULL;

-- +goose Down
-- Nothing to undo: the products are only checked again.

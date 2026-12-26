-- The time the source's next offer is due. It stays in the past while the
-- server waits for a late offer, so a restart does not forget the wait.

-- +goose Up
ALTER TABLE giveaway_sync ADD COLUMN next_switch_at INTEGER;
UPDATE giveaway_sync SET next_switch_at = (
    SELECT MAX(expires_at) FROM giveaways WHERE source = 'epic' AND missing_since IS NULL
) WHERE source = 'epic';

-- +goose Down
ALTER TABLE giveaway_sync DROP COLUMN next_switch_at;

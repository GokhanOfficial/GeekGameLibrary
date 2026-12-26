-- When the source's next offer is due, and the ID of the offer announced for
-- that time (null when the time is only the end of the last running offer). The
-- time stays in the past while the server waits for a late offer, so neither a
-- restart nor a feed that drops the announcement ends the wait.

-- +goose Up
ALTER TABLE giveaway_sync ADD COLUMN next_switch_at INTEGER;
ALTER TABLE giveaway_sync ADD COLUMN next_switch_offer TEXT;
UPDATE giveaway_sync SET next_switch_at = (
    SELECT MAX(expires_at) FROM giveaways WHERE source = 'epic' AND missing_since IS NULL
) WHERE source = 'epic';

-- +goose Down
ALTER TABLE giveaway_sync DROP COLUMN next_switch_offer;
ALTER TABLE giveaway_sync DROP COLUMN next_switch_at;

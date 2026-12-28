-- The Steam AppID IGDB lists for a game, so a game owned only in other stores
-- can still be looked up at SteamGridDB by AppID. The next metadata refresh
-- fills it.

-- +goose Up
ALTER TABLE games ADD COLUMN igdb_steam_app_id TEXT; -- NULL: not fetched yet, or IGDB lists none or several

-- +goose Down
ALTER TABLE games DROP COLUMN igdb_steam_app_id;

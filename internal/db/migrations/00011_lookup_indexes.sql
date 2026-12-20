-- +goose Up
CREATE INDEX hidden_games_game_id ON hidden_games (game_id);
CREATE INDEX pending_auth_user_store ON pending_auth (user_id, store);

-- +goose Down
DROP INDEX pending_auth_user_store;
DROP INDEX hidden_games_game_id;

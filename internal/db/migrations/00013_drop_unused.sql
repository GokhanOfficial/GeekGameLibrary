-- Search runs in Go (D31), so nothing reads games_fts, and its triggers slowed
-- every game insert. No query uses the logo and raw columns or can use the
-- sort_title index, which has a different collation than the ORDER BY.

-- +goose Up
DROP TRIGGER games_fts_update;
DROP TRIGGER games_fts_delete;
DROP TRIGGER games_fts_insert;
DROP TABLE games_fts;
DROP INDEX games_sort_title;
ALTER TABLE games DROP COLUMN logo_url;
ALTER TABLE store_products DROP COLUMN raw;

-- +goose Down
ALTER TABLE store_products ADD COLUMN raw TEXT;
ALTER TABLE games ADD COLUMN logo_url TEXT;
CREATE INDEX games_sort_title ON games (sort_title);
CREATE VIRTUAL TABLE games_fts USING fts5 (
    title,
    content = 'games',
    content_rowid = 'id',
    tokenize = 'unicode61 remove_diacritics 2'
);
INSERT INTO games_fts (games_fts) VALUES ('rebuild');

-- +goose StatementBegin
CREATE TRIGGER games_fts_insert AFTER INSERT ON games BEGIN
    INSERT INTO games_fts (rowid, title) VALUES (new.id, new.title);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER games_fts_delete AFTER DELETE ON games BEGIN
    INSERT INTO games_fts (games_fts, rowid, title) VALUES ('delete', old.id, old.title);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER games_fts_update AFTER UPDATE OF title ON games BEGIN
    INSERT INTO games_fts (games_fts, rowid, title) VALUES ('delete', old.id, old.title);
    INSERT INTO games_fts (rowid, title) VALUES (new.id, new.title);
END;
-- +goose StatementEnd

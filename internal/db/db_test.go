// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/migrations"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
)

func openTemp(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestPragmas(t *testing.T) {
	conn := openTemp(t)
	// Hold several connections at once to prove the pragmas apply per connection.
	ctx := context.Background()
	var conns []*sql.Conn
	for range 3 {
		c, err := conn.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		defer c.Close()
	}
	want := map[string]string{
		"journal_mode": "wal",
		"busy_timeout": "5000",
		"foreign_keys": "1",
		"synchronous":  "1", // NORMAL
	}
	for _, c := range conns {
		for name, w := range want {
			var got string
			if err := c.QueryRowContext(ctx, "PRAGMA "+name).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != w {
				t.Errorf("PRAGMA %s = %q, want %q", name, got, w)
			}
		}
	}
}

func TestConnectionsAreBounded(t *testing.T) {
	conn := openTemp(t)
	ctx := t.Context()
	var held []*sql.Conn
	for range conn.Stats().MaxOpenConnections {
		c, err := conn.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	if n := len(held); n == 0 || n > 8 {
		t.Fatalf("up to %d connections, want 1 to 8", n)
	}
	for _, c := range held {
		_ = c.Close()
	}
	if s := conn.Stats(); s.Idle > 2 {
		t.Errorf("%d idle connections keep their page cache", s.Idle)
	}
}

func TestMigrateAndSettings(t *testing.T) {
	ctx := context.Background()
	conn := openTemp(t)
	n, err := Migrate(ctx, conn)
	if err != nil || n < 2 {
		t.Fatalf("Migrate = %d, %v; want >= 2, nil", n, err)
	}
	// Idempotent.
	if n, err := Migrate(ctx, conn); err != nil || n != 0 {
		t.Fatalf("second Migrate = %d, %v; want 0, nil", n, err)
	}

	q := sqlc.New(conn)
	if _, err := q.GetSetting(ctx, "missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetSetting missing: %v", err)
	}
	for _, v := range []string{"one", "two"} {
		if err := q.UpsertSetting(ctx, sqlc.UpsertSettingParams{Key: "k", Value: v, UpdatedAt: 1}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := q.GetSetting(ctx, "k")
	if err != nil || got != "two" {
		t.Fatalf("GetSetting = %q, %v", got, err)
	}
}

// TestCoreSchemaInvariants checks constraints the service layer relies on.
func TestCoreSchemaInvariants(t *testing.T) {
	ctx := context.Background()
	conn := openTemp(t)
	if _, err := Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mustExec(`INSERT INTO users (id, username, display_name, created_at) VALUES (1, 'Alice', 'Alice', 0), (2, 'bob', 'Bob', 0)`)
	if _, err := conn.ExecContext(ctx, `INSERT INTO users (username, display_name, created_at) VALUES ('alice', 'dup', 0)`); err == nil {
		t.Fatal("usernames must be unique case-insensitively")
	}
	mustExec(`INSERT INTO groups (id, name, created_by, created_at) VALUES (1, 'G', 1, 0)`)
	mustExec(`INSERT INTO group_members (group_id, user_id, role, joined_at) VALUES (1, 1, 'owner', 0)`)
	if _, err := conn.ExecContext(ctx, `INSERT INTO group_members (group_id, user_id, role, joined_at) VALUES (1, 2, 'owner', 0)`); err == nil {
		t.Fatal("a group must not have two owners")
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO invites (token_hash, kind, expires_at, created_at) VALUES (x'01', 'group', 0, 0)`); err == nil {
		t.Fatal("a group invite needs a group")
	}
}

func TestMigration00008UpDown(t *testing.T) {
	ctx := context.Background()
	conn := openTemp(t)
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.FS)
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	if _, err := provider.UpTo(ctx, 8); err != nil {
		t.Fatalf("up: %v", err)
	}

	// Default hide_obscure is 0 (opt-in) and rejects values outside {0, 1}.
	if _, err := conn.ExecContext(ctx, `INSERT INTO users (id, username, display_name, password_hash, password_changed_at, created_at) VALUES (1, 'alice', 'Alice', 'x', 0, 0)`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	var hideObscure int
	if err := conn.QueryRowContext(ctx, `SELECT hide_obscure FROM users WHERE id = 1`).Scan(&hideObscure); err != nil || hideObscure != 0 {
		t.Fatalf("hide_obscure = %d, %v; want 0, nil", hideObscure, err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE users SET hide_obscure = 2 WHERE id = 1`); err == nil {
		t.Fatal("hide_obscure must reject values outside 0/1")
	}
	// Recognition columns on games exist and default to NULL.
	if _, err := conn.ExecContext(ctx, `INSERT INTO games (id, title, sort_title, normalized_title, created_at) VALUES (1, 'Test', 'test', 'test', 0)`); err != nil {
		t.Fatalf("insert game: %v", err)
	}
	var rc, cc, hypes, ar sql.NullInt64
	if err := conn.QueryRowContext(ctx, `SELECT igdb_rating_count, igdb_critic_count, igdb_hypes, igdb_age_ratings_count FROM games WHERE id = 1`).Scan(&rc, &cc, &hypes, &ar); err != nil {
		t.Fatalf("select game recognition cols: %v", err)
	}
	if rc.Valid || cc.Valid || hypes.Valid || ar.Valid {
		t.Fatalf("expected NULL defaults, got %v %v %v %v", rc, cc, hypes, ar)
	}

	// Down reverses 00008 cleanly, and Up re-applies cleanly.
	if _, err := provider.Down(ctx); err != nil {
		t.Fatalf("down 00008: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `SELECT hide_obscure FROM users`); err == nil {
		t.Fatal("hide_obscure should be dropped after Down")
	}
	if _, err := conn.ExecContext(ctx, `SELECT igdb_rating_count FROM games`); err == nil {
		t.Fatal("igdb_rating_count should be dropped after Down")
	}
	if _, err := provider.UpTo(ctx, 8); err != nil {
		t.Fatalf("re-up 00008: %v", err)
	}
}

func TestMigration00010UpDown(t *testing.T) {
	ctx := context.Background()
	conn := openTemp(t)
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 8); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO games (id, title, sort_title, normalized_title, created_at) VALUES (1, 'Test', 'test', 'test', 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 10); err != nil {
		t.Fatal(err)
	}
	version, err := provider.GetDBVersion(ctx)
	if err != nil || version != 10 {
		t.Fatalf("version = %d, %v; want 10", version, err)
	}
	var times [5]sql.NullInt64
	const query = `SELECT ttb_hastily_s, ttb_normally_s, ttb_completely_s, ttb_count, ttb_checked_at FROM games WHERE id = 1`
	if err := conn.QueryRowContext(ctx, query).Scan(&times[0], &times[1], &times[2], &times[3], &times[4]); err != nil || times != [5]sql.NullInt64{} {
		t.Fatalf("time to beat defaults = %+v, %v; want all NULL", times, err)
	}
	if _, err := provider.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(ctx, query).Scan(&times[0], &times[1], &times[2], &times[3], &times[4]); err == nil {
		t.Fatal("time to beat columns still exist after Down")
	}
	if _, err := provider.UpTo(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(ctx, query).Scan(&times[0], &times[1], &times[2], &times[3], &times[4]); err != nil {
		t.Fatalf("game missing after reapplying 00010: %v", err)
	}
}

// The Kratos migration must keep every user and everything that hangs off
// them: linking to identities works from the old OIDC rows.
func TestMigration00012KeepsUserData(t *testing.T) {
	ctx := context.Background()
	conn := openTemp(t)
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 11); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO users (id, username, display_name, password_hash, role, password_changed_at, created_at, locale, theme, avatar_hue) VALUES
			(1, 'alice', 'Alice', '', 'admin', 0, 5, 'tr', 'dark', 77), (2, 'bob', 'Bob', 'local-hash', 'user', 9, 6, NULL, 'system', 3)`,
		`INSERT INTO user_oidc_identities (user_id, issuer, subject, email, created_at) VALUES (1, 'https://idp.example.com', 'legacy-1', 'alice@example.com', 1)`,
		`INSERT INTO sessions (token_hash, user_id, created_at, expires_at, last_seen_at) VALUES (x'01', 1, 0, 99, 0)`,
		`INSERT INTO groups (id, name, created_by, created_at) VALUES (1, 'G', 1, 0)`,
		`INSERT INTO group_members (group_id, user_id, role, joined_at) VALUES (1, 1, 'owner', 0), (1, 2, 'member', 0)`,
		`UPDATE users SET default_group_id = 1, invited_by = 1 WHERE id = 2`,
		`INSERT INTO store_accounts (id, user_id, store, external_id, display_name, next_sync_at, created_at) VALUES (1, 1, 'steam', 'x', 'X', 0, 0)`,
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	snapshot := func() string {
		t.Helper()
		var out string
		for _, q := range []string{
			`SELECT group_concat(id || username || display_name || role || created_at || coalesce(locale, '-') || theme || avatar_hue || coalesce(default_group_id, '-') || coalesce(invited_by, '-')) FROM users`,
			`SELECT group_concat(user_id || issuer || subject || email) FROM user_oidc_identities`,
			`SELECT group_concat(group_id || user_id || role) FROM group_members`,
			`SELECT group_concat(id || user_id || external_id) FROM store_accounts`,
		} {
			var part sql.NullString
			if err := conn.QueryRowContext(ctx, q).Scan(&part); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
			out += part.String + "\n"
		}
		return out
	}
	before := snapshot()
	if _, err := provider.UpTo(ctx, 12); err != nil {
		t.Fatal(err)
	}
	if after := snapshot(); after != before {
		t.Fatalf("data changed:\n%s\nwant\n%s", after, before)
	}
	var linked int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(kratos_id) FROM users`).Scan(&linked); err != nil || linked != 0 {
		t.Fatalf("linked users right after the migration = %d, %v", linked, err)
	}
	for _, q := range []string{`SELECT password_hash FROM users`, `SELECT 1 FROM sessions`, `SELECT 1 FROM oidc_flows`} {
		if _, err := conn.ExecContext(ctx, q); err == nil {
			t.Fatalf("%s still works", q)
		}
	}
	if _, err := conn.ExecContext(ctx, `UPDATE users SET kratos_id = 'same'`); err == nil {
		t.Fatal("two users can share an identity")
	}
	var violations int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&violations); err != nil || violations != 0 {
		t.Fatalf("foreign key violations = %d, %v", violations, err)
	}
	if _, err := provider.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if after := snapshot(); after != before {
		t.Fatalf("Down changed data:\n%s\nwant\n%s", after, before)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestMigration00013KeepsGamesAndProducts(t *testing.T) {
	ctx := t.Context()
	conn := openTemp(t)
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 12); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO games (id, title, sort_title, normalized_title, igdb_id, cover_url, logo_url, created_at) VALUES (1, 'Hades', 'hades', 'hades', 7, 'https://example.com/c.jpg', 'x', 5)`,
		`INSERT INTO store_products (id, store, store_product_id, title, game_id, match_locked, external_ids, raw, created_at, updated_at) VALUES (3, 'gog', '45', 'Hades', 1, 1, '{"gog":"45"}', '{}', 5, 6)`,
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string) {
		t.Helper()
		var game, product string
		if err := conn.QueryRowContext(ctx, `SELECT title || igdb_id || cover_url || created_at FROM games WHERE id = 1`).Scan(&game); err != nil || game != "Hades7https://example.com/c.jpg5" {
			t.Fatalf("%s: game %q, %v", when, game, err)
		}
		if err := conn.QueryRowContext(ctx, `SELECT store_product_id || game_id || match_locked || external_ids || updated_at FROM store_products WHERE id = 3`).Scan(&product); err != nil || product != `4511{"gog":"45"}6` {
			t.Fatalf("%s: product %q, %v", when, product, err)
		}
	}
	if _, err := provider.UpTo(ctx, 13); err != nil {
		t.Fatal(err)
	}
	check("up")
	var left int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE sql LIKE '%games_fts%' OR sql LIKE '%logo_url%' OR name = 'games_sort_title'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d unused objects left, %v", left, err)
	}
	if _, err := provider.DownTo(ctx, 12); err != nil {
		t.Fatal(err)
	}
	check("down")
	var id int64
	if err := conn.QueryRowContext(ctx, `SELECT rowid FROM games_fts WHERE games_fts MATCH 'hades'`).Scan(&id); err != nil || id != 1 {
		t.Fatalf("index not rebuilt: %d, %v", id, err)
	}
}

func TestMigration00014RequeuesIGDBMatches(t *testing.T) {
	ctx := t.Context()
	conn := openTemp(t)
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 13); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO store_products (store, store_product_id, title, igdb_id, igdb_checked_at, match_locked, created_at, updated_at) VALUES
		('steam', 'matched', 'A', 1, 9, 0, 1, 1), ('gog', 'matched', 'B', 2, 9, 0, 1, 1),
		('steam', 'locked', 'C', 3, 9, 1, 1, 1), ('gog', 'miss', 'D', NULL, 9, 0, 1, 1), ('epic', 'matched', 'E', 5, 9, 0, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	queued := func() string {
		t.Helper()
		var got string
		if err := conn.QueryRowContext(ctx, `SELECT COALESCE(group_concat(title, ''), '') FROM (SELECT title FROM store_products WHERE igdb_checked_at IS NULL ORDER BY title)`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if _, err := provider.UpTo(ctx, 14); err != nil {
		t.Fatal(err)
	}
	if got := queued(); got != "AB" {
		t.Fatalf("queued %q, want the unlocked Steam and GOG matches", got)
	}
	if _, err := provider.DownTo(ctx, 13); err != nil {
		t.Fatal(err)
	}
}

func TestMigration00015RoundTrip(t *testing.T) {
	ctx := t.Context()
	conn := openTemp(t)
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ version, columns int64 }{{14, 0}, {15, 1}, {14, 0}, {15, 1}} {
		if step.columns == 0 {
			_, err = provider.DownTo(ctx, step.version)
			if err == nil {
				_, err = provider.UpTo(ctx, step.version)
			}
		} else {
			_, err = provider.UpTo(ctx, step.version)
		}
		if err != nil {
			t.Fatal(err)
		}
		var n int64
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('games') WHERE name = 'igdb_steam_app_id'`).Scan(&n); err != nil || n != step.columns {
			t.Fatalf("version %d has %d columns, %v; want %d", step.version, n, err, step.columns)
		}
	}
}

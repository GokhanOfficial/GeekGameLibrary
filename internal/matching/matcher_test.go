// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/dbtest"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
)

func addProduct(t *testing.T, conn *sql.DB, store, pid, title, cover string, locked bool) int64 {
	t.Helper()
	l := 0
	if locked {
		l = 1
	}
	var c any
	if cover != "" {
		c = cover
	}
	res, err := conn.Exec(`INSERT INTO store_products (store, store_product_id, title, cover_url, match_locked, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 1, 1)`, store, pid, title, c, l)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func product(t *testing.T, conn *sql.DB, id int64) sqlc.StoreProduct {
	t.Helper()
	var p sqlc.StoreProduct
	err := conn.QueryRow(`SELECT id, store, store_product_id, title, game_id, match_source, match_locked, matched_at,
		cover_url, hero_url, launch_ref, store_url, created_at, updated_at FROM store_products WHERE id = ?`, id).
		Scan(&p.ID, &p.Store, &p.StoreProductID, &p.Title, &p.GameID, &p.MatchSource, &p.MatchLocked, &p.MatchedAt,
			&p.CoverUrl, &p.HeroUrl, &p.LaunchRef, &p.StoreUrl, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func gameCount(t *testing.T, conn *sql.DB) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM games`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMatchProductAttachesAndCreates(t *testing.T) {
	ctx := context.Background()
	conn := dbtest.Open(t)
	q := sqlc.New(conn)

	steam := addProduct(t, conn, "steam", "292030", "The Witcher 3: Wild Hunt", "https://cdn.example.com/steam.jpg", false)
	gog := addProduct(t, conn, "gog", "1495134320", "The Witcher® 3: Wild Hunt - Game of the Year Edition", "https://cdn.example.com/gog.jpg", false)
	other := addProduct(t, conn, "gog", "2", "Witcher 2", "", false)

	r1, err := matchProduct(ctx, q, product(t, conn, steam), time.Now())
	if err != nil || r1.Source != SourceNew {
		t.Fatalf("first match: %+v %v", r1, err)
	}
	r2, err := matchProduct(ctx, q, product(t, conn, gog), time.Now())
	if err != nil || r2.Source != SourceTitle || r2.GameID != r1.GameID {
		t.Fatalf("second match: %+v %v (want game %d via title)", r2, err, r1.GameID)
	}
	r3, err := matchProduct(ctx, q, product(t, conn, other), time.Now())
	if err != nil || r3.Source != SourceNew || r3.GameID == r1.GameID {
		t.Fatalf("sequel must not match: %+v %v", r3, err)
	}
	if n := gameCount(t, conn); n != 2 {
		t.Errorf("%d games, want 2", n)
	}
	var title, sortTitle, norm, cover string
	if err := conn.QueryRow(`SELECT title, sort_title, normalized_title, cover_url FROM games WHERE id = ?`, r1.GameID).
		Scan(&title, &sortTitle, &norm, &cover); err != nil {
		t.Fatal(err)
	}
	if title != "The Witcher 3: Wild Hunt" || sortTitle != "Witcher 3: Wild Hunt" || norm != "witcher 3 wild hunt" {
		t.Errorf("game row %q %q %q", title, sortTitle, norm)
	}
	if cover != "https://cdn.example.com/steam.jpg" {
		t.Errorf("existing artwork must not be replaced, got %q", cover)
	}
	if p := product(t, conn, gog); p.MatchSource.String != SourceTitle || !p.MatchedAt.Valid {
		t.Errorf("product row %+v", p)
	}
}

func TestMatchProductBackfillsMissingArtwork(t *testing.T) {
	ctx := context.Background()
	conn := dbtest.Open(t)
	q := sqlc.New(conn)
	a := addProduct(t, conn, "gog", "1", "Hades", "", false)
	b := addProduct(t, conn, "steam", "2", "Hades", "https://cdn.example.com/hades.jpg", false)
	r, _ := matchProduct(ctx, q, product(t, conn, a), time.Now())
	if _, err := matchProduct(ctx, q, product(t, conn, b), time.Now()); err != nil {
		t.Fatal(err)
	}
	var cover sql.NullString
	if err := conn.QueryRow(`SELECT cover_url FROM games WHERE id = ?`, r.GameID).Scan(&cover); err != nil {
		t.Fatal(err)
	}
	if cover.String != "https://cdn.example.com/hades.jpg" {
		t.Errorf("cover not backfilled: %+v", cover)
	}
}

func TestMatchProductNeverTouchesLockedProducts(t *testing.T) {
	ctx := context.Background()
	conn := dbtest.Open(t)
	q := sqlc.New(conn)
	id := addProduct(t, conn, "steam", "1", "Portal", "", true)
	res, err := matchProduct(ctx, q, product(t, conn, id), time.Now())
	if err != nil || !res.Skipped {
		t.Fatalf("locked product: %+v %v", res, err)
	}
	if p := product(t, conn, id); p.GameID.Valid {
		t.Error("locked product was matched")
	}
	if n := gameCount(t, conn); n != 0 {
		t.Errorf("locked product created %d games", n)
	}

	// A locked product that already has a (manual) game keeps it, even
	// though an exact title match exists elsewhere.
	manual := addProduct(t, conn, "steam", "2", "Portal 2", "", false)
	if _, err := matchProduct(ctx, q, product(t, conn, manual), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO games (title, sort_title, normalized_title, created_at) VALUES ('Custom', 'Custom', 'custom', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`UPDATE store_products SET match_locked = 1, game_id = (SELECT id FROM games WHERE title = 'Custom'), match_source = 'manual' WHERE id = ?`, manual); err != nil {
		t.Fatal(err)
	}
	before := product(t, conn, manual)
	res, err = matchProduct(ctx, q, before, time.Now())
	if err != nil || !res.Skipped || res.GameID != before.GameID.Int64 {
		t.Fatalf("manual product: %+v %v", res, err)
	}
	if after := product(t, conn, manual); after.GameID != before.GameID || after.MatchSource.String != "manual" {
		t.Errorf("manual match changed: %+v", after)
	}
}

func TestMatchUnmatchedBatches(t *testing.T) {
	ctx := context.Background()
	conn := dbtest.Open(t)
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	const n = batchSize*2 + 37
	for i := range n {
		// Every third product repeats an earlier title across stores.
		title := fmt.Sprintf("Game %d", i-i%3)
		if _, err := tx.Exec(`INSERT INTO store_products (store, store_product_id, title, created_at, updated_at) VALUES ('steam', ?, ?, 1, 1)`, fmt.Sprint(i), title); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got, err := MatchUnmatched(ctx, conn, func() time.Time { return time.Unix(1000, 0) })
	if err != nil || got != n {
		t.Fatalf("matched %d, err %v, want %d", got, err, n)
	}
	var unmatched int
	_ = conn.QueryRow(`SELECT COUNT(*) FROM store_products WHERE game_id IS NULL`).Scan(&unmatched)
	if unmatched != 0 {
		t.Errorf("%d products left unmatched", unmatched)
	}
	if games, want := gameCount(t, conn), (n+2)/3; games != want {
		t.Errorf("%d games, want %d (equal titles share one game across batches)", games, want)
	}
	if again, err := MatchUnmatched(ctx, conn, nil); err != nil || again != 0 {
		t.Errorf("second run matched %d (err %v), want 0", again, err)
	}
}

func TestSymbolOnlyTitlesStaySeparate(t *testing.T) {
	ctx := context.Background()
	conn := dbtest.Open(t)
	q := sqlc.New(conn)
	a := addProduct(t, conn, "steam", "1", "???", "", false)
	b := addProduct(t, conn, "steam", "2", "!!!", "", false)
	ra, _ := matchProduct(ctx, q, product(t, conn, a), time.Now())
	rb, _ := matchProduct(ctx, q, product(t, conn, b), time.Now())
	if ra.GameID == rb.GameID {
		t.Error("products with no comparable title must not merge")
	}
}

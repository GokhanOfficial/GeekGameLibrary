// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/dbtest"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/igdb"
)

type fakeSGDB struct {
	configured bool
	bySteam    map[string]string
	byTitle    map[string]string
	steamCalls int
	titleCalls int
}

func (f *fakeSGDB) Configured() bool { return f.configured }

func (f *fakeSGDB) BannersBySteamIDs(_ context.Context, appIDs []string) (map[string]string, error) {
	f.steamCalls++
	out := map[string]string{}
	for _, id := range appIDs {
		if u := f.bySteam[id]; u != "" {
			out[id] = u
		}
	}
	return out, nil
}

func (f *fakeSGDB) BannerByTitle(_ context.Context, title string) (string, error) {
	f.titleCalls++
	return f.byTitle[title], nil
}

func TestBannerPriorityAndReset(t *testing.T) {
	ctx := context.Background()
	conn := dbtest.Open(t)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// 1. Steam game with store header hero.
	pSteam := addProductWithArtwork(t, conn, "steam", "400", "Portal",
		`{"steam":"400"}`, "https://steam.example/cover.jpg", "https://steam.example/header.jpg")
	// 2. GOG-only game with store background hero.
	pGOG := addProductWithArtwork(t, conn, "gog", "1234", "Hades",
		`{"gog":"1234"}`, "https://gog.example/cover.jpg", "https://gog.example/bg.jpg")
	// 3. Store product with no hero at all (so IGDB fallback should fill it).
	pNoHero := addProductWithArtwork(t, conn, "epic", "ep-1", "No Hero Game",
		`{"epic_offer":"ep-1"}`, "", "")
	_ = pSteam
	_ = pGOG
	_ = pNoHero

	ig := newFake()
	ig.ids = map[igdb.ExternalRef]int64{
		{Source: igdb.SourceSteam, UID: "400"}: 71,
		{Source: igdb.SourceGOG, UID: "1234"}:  113112,
		{Source: igdb.SourceEpic, UID: "ep-1"}: 555,
	}
	ig.games = map[int64]igdb.Game{
		71:     {ID: 71, Name: "Portal", CoverImageID: "co1", ArtworkImageIDs: []string{"ar1"}},
		113112: {ID: 113112, Name: "Hades", CoverImageID: "co2", ArtworkImageIDs: []string{"ar2"}},
		555:    {ID: 555, Name: "No Hero Game", CoverImageID: "co3", ArtworkImageIDs: []string{"ar3"}},
	}
	sg := &fakeSGDB{
		configured: true,
		bySteam:    map[string]string{"400": "https://cdn2.steamgriddb.com/grid/portal.png"},
		byTitle:    map[string]string{"Hades": "https://cdn2.steamgriddb.com/grid/hades.png"},
	}

	svc := NewService(Options{
		DB:          conn,
		IGDB:        ig,
		SteamGridDB: sg,
		Now:         func() time.Time { return now },
	})

	if _, err := svc.MatchUnmatched(ctx); err != nil {
		t.Fatal(err)
	}
	// Run IGDB metadata refresh first (without SteamGridDB yet): store heroes must NOT be overwritten,
	// while the game with no hero gets IGDB's landscape artwork as fallback.
	if _, err := svc.RefreshMetadata(ctx); err != nil {
		t.Fatal(err)
	}

	checkHero := func(title, wantURL, wantSrc string) {
		t.Helper()
		var hero sql.NullString
		var src string
		if err := conn.QueryRowContext(ctx, `SELECT hero_url, hero_source FROM games WHERE title = ?`, title).Scan(&hero, &src); err != nil {
			t.Fatalf("query %q: %v", title, err)
		}
		if hero.String != wantURL || src != wantSrc {
			t.Errorf("%q: got (%q, %q), want (%q, %q)", title, hero.String, src, wantURL, wantSrc)
		}
	}

	checkHero("Portal", "https://steam.example/header.jpg", "store")
	checkHero("Hades", "https://gog.example/bg.jpg", "store")
	checkHero("No Hero Game", "https://images.igdb.com/igdb/image/upload/t_1080p/ar3.jpg", "igdb")

	// Now run SteamGridDB banner enrichment: Portal (by Steam AppID) and Hades (by title) upgrade to SteamGridDB,
	// while No Hero Game (absent on SteamGridDB) keeps its IGDB fallback.
	updated, err := svc.RefreshBanners(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if updated != 2 {
		t.Fatalf("updated = %d, want 2", updated)
	}
	checkHero("Portal", "https://cdn2.steamgriddb.com/grid/portal.png", "steamgriddb")
	checkHero("Hades", "https://cdn2.steamgriddb.com/grid/hades.png", "steamgriddb")
	checkHero("No Hero Game", "https://images.igdb.com/igdb/image/upload/t_1080p/ar3.jpg", "igdb")

	// Simulate a legacy database row where IGDB previously overwrote Portal's store hero.
	if _, err := conn.ExecContext(ctx,
		`UPDATE games SET hero_url = 'https://images.igdb.com/igdb/image/upload/t_1080p/ugly.jpg', hero_source = 'store' WHERE title = 'Portal'`,
	); err != nil {
		t.Fatal(err)
	}

	n, err := svc.ResetBanners(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("reset count = %d, want 3", n)
	}
	// Legacy IGDB hero on Portal was immediately restored to Steam's store header before SteamGridDB re-runs.
	checkHero("Portal", "https://steam.example/header.jpg", "store")
	pending, err := svc.PendingBanners(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pending != 3 {
		t.Fatalf("pending banners = %d, want 3", pending)
	}
}

func addProductWithArtwork(t *testing.T, conn *sql.DB, store, productID, title, extIDs, cover, hero string) int64 {
	t.Helper()
	res, err := conn.Exec(
		`INSERT INTO store_products (store, store_product_id, title, external_ids, cover_url, hero_url, created_at, updated_at)
		 VALUES (?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), 1, 1)`,
		store, productID, title, extIDs, cover, hero,
	)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	_ = sqlc.StoreProduct{}
	return id
}

type blockedSGDB struct {
	fakeSGDB
	entered, release chan struct{}
}

func (f *blockedSGDB) BannersBySteamIDs(ctx context.Context, ids []string) (map[string]string, error) {
	close(f.entered)
	select {
	case <-f.release:
		return map[string]string{"1": "https://example.com/stale.jpg"}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestBannerBatchAllowsAdminChanges(t *testing.T) {
	for _, op := range []string{"merge", "split", "reset"} {
		t.Run(op, func(t *testing.T) {
			h := newHarness(t)
			target, other := h.newGame("Alpha", 0, ""), h.newGame("Beta", 0, "")
			p := h.steam("1", "Alpha")
			h.place(p, target, "title")
			h.place(h.gog("2", "Beta"), other, "title")
			f := &blockedSGDB{fakeSGDB: fakeSGDB{configured: true}, entered: make(chan struct{}), release: make(chan struct{})}
			h.svc.sgdb = f
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := h.svc.RefreshBanners(ctx); done <- err }()
			select {
			case <-f.entered:
			case <-ctx.Done():
				t.Fatal("lookup did not start")
			}
			admin := make(chan error, 1)
			go func() {
				var err error
				switch op {
				case "merge":
					_, err = h.svc.Merge(ctx, target, []int64{other})
				case "split":
					_, err = h.svc.Split(ctx, p)
				case "reset":
					_, err = h.svc.ResetBanners(ctx)
				}
				admin <- err
			}()
			select {
			case err := <-admin:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(100 * time.Millisecond):
				t.Error("admin change blocked by lookup")
			}
			close(f.release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if n := h.count("SELECT count(*) FROM games WHERE sgdb_checked_at IS NOT NULL OR hero_source='sgdb'"); n != 0 {
				t.Fatal("stale banner batch applied")
			}
		})
	}
}

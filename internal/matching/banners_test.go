// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/dbtest"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/igdb"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/steamgriddb"
)

type fakeSGDB struct {
	configured bool
	bySteam    map[string]string
	byTitle    map[string]string
	steamCalls int
	titleCalls int
	// emptySteam and failedSteam are the AppIDs answered that way.
	emptySteam, failedSteam []string
}

func (f *fakeSGDB) Configured() bool { return f.configured }

func (f *fakeSGDB) BannersBySteamIDs(_ context.Context, appIDs []string) (steamgriddb.SteamBannerResult, error) {
	f.steamCalls++
	out := steamgriddb.SteamBannerResult{Found: map[string]string{}, KnownEmpty: map[string]bool{}, Failed: map[string]bool{}}
	for _, id := range appIDs {
		if u := f.bySteam[id]; u != "" {
			out.Found[id] = u
		}
		out.KnownEmpty[id] = slices.Contains(f.emptySteam, id)
		out.Failed[id] = slices.Contains(f.failedSteam, id)
	}
	return out, nil
}

func (f *fakeSGDB) BannerByTitle(_ context.Context, title string, _ func(string) string) (string, error) {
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

func (f *blockedSGDB) BannersBySteamIDs(ctx context.Context, ids []string) (steamgriddb.SteamBannerResult, error) {
	close(f.entered)
	select {
	case <-f.release:
		return steamgriddb.SteamBannerResult{Found: map[string]string{"1": "https://example.com/stale.jpg"}}, nil
	case <-ctx.Done():
		return steamgriddb.SteamBannerResult{}, ctx.Err()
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

func TestSteamBannerOutcomes(t *testing.T) {
	h, sg := bannerHarness(t, 0)
	for id, title := range map[string]string{"1": "Empty", "2": "Failed With Title", "3": "Failed", "4": "Unknown"} {
		h.steam(id, title)
	}
	sg.emptySteam, sg.failedSteam = []string{"1"}, []string{"2", "3"}
	for _, title := range []string{"Empty", "Failed With Title", "Unknown"} {
		sg.byTitle[title] = "https://cdn2.steamgriddb.com/grid/title.png"
	}
	if _, err := h.svc.MatchUnmatched(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, err := h.svc.RefreshBanners(t.Context()); n != 2 || err != nil {
		t.Fatalf("RefreshBanners = %d, %v; want 2, nil", n, err)
	}
	// SteamGridDB knows the game and has no grid: a title search could only
	// find another game's.
	if slices.Contains(sg.requested, "Empty") {
		t.Error("searched by title for a game known to have no grid")
	}
	checked := func(title string) int64 {
		return int64(h.count(`SELECT sgdb_checked_at FROM games WHERE title = ?`, title))
	}
	if got := checked("Empty"); got != h.now.Unix() {
		t.Errorf("empty game checked at %d, want now", got)
	}
	if got, want := checked("Failed"), h.now.Add(bannerRetry-MetadataMaxAge).Unix(); got != want {
		t.Errorf("failed game checked at %d, want %d (retry in 6 hours)", got, want)
	}
}

// D28: store artwork outranks the IGDB fallback, and a new Steam AppID is worth
// another SteamGridDB lookup.
func TestAttachedSteamProductUpgradesHeroAndRequeuesBanner(t *testing.T) {
	const store = "https://cdn.example.com/header.jpg"
	attach := map[string]func(h *harness) int64{
		"by IGDB id": func(h *harness) int64 {
			h.fake.ids[steamRef("1")] = 5
			return h.steam("1", "Example Quest")
		},
		"by title": func(h *harness) int64 { return h.steam("1", "Example Quest") },
		"absorbed": func(h *harness) int64 {
			p := h.steam("1", "Example Quest")
			other := h.game("Example Quest", 0)
			h.place(p, other, "new")
			h.exec(`UPDATE games SET hero_url = ? WHERE id = ?`, store, other)
			return p
		},
	}
	for name, add := range attach {
		for _, source := range []string{"igdb", "store", "steamgriddb"} {
			t.Run(name+"/"+source, func(t *testing.T) {
				h := newHarness(t)
				game := h.game("Example Quest", 5)
				h.exec(`UPDATE games SET hero_url = 'https://example.com/old.jpg', hero_source = ?, sgdb_checked_at = 1 WHERE id = ?`, source, game)
				p := add(h)
				h.exec(`UPDATE store_products SET hero_url = ? WHERE id = ?`, store, p)
				h.sync()
				h.reconcile()
				if g, _, _ := h.gameOf(p); g != game {
					t.Fatalf("product in game %d, want %d", g, game)
				}
				wantHero, wantSource, wantPending := "https://example.com/old.jpg", source, int64(1)
				if source == "igdb" {
					wantHero, wantSource = store, "store"
				}
				if source == "steamgriddb" {
					wantPending = 0
				}
				if h.count(`SELECT COUNT(*) FROM games WHERE id = ? AND hero_url = ? AND hero_source = ?`, game, wantHero, wantSource) != 1 {
					t.Errorf("hero is not %s from %s", wantHero, wantSource)
				}
				if n, err := h.svc.PendingBanners(t.Context()); n != wantPending || err != nil {
					t.Errorf("PendingBanners = %d, %v; want %d", n, err, wantPending)
				}
			})
		}
	}
}

func TestOtherStoresDoNotRequeueBanner(t *testing.T) {
	h := newHarness(t)
	game := h.game("Example Quest", 5)
	h.exec(`UPDATE games SET sgdb_checked_at = 1 WHERE id = ?`, game)
	h.epic("e", "Example Quest")
	h.sync()
	if n, _ := h.svc.PendingBanners(t.Context()); n != 0 {
		t.Fatalf("PendingBanners = %d, want 0", n)
	}
}

// steamDuringLookup attaches a Steam product while the banner lookup runs.
type steamDuringLookup struct {
	fakeSGDB
	attach func()
}

func (f *steamDuringLookup) BannerByTitle(context.Context, string, func(string) string) (string, error) {
	f.attach()
	return "", nil
}

func TestSteamProductAttachedDuringLookupStaysQueued(t *testing.T) {
	h := newHarness(t)
	h.epic("e", "Example Quest")
	h.sync()
	h.svc.sgdb = &steamDuringLookup{fakeSGDB: fakeSGDB{configured: true}, attach: func() {
		h.steam("1", "Example Quest")
		h.sync()
	}}
	if _, err := h.svc.RefreshBanners(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, _ := h.svc.PendingBanners(t.Context()); n != 1 {
		t.Fatalf("PendingBanners = %d, want 1: the lookup did not know the AppID", n)
	}
}

// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/apierr"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/imgproxy"
)

// newGame inserts a game directly.
func (h *harness) newGame(title string, igdbID int64, cover string) int64 {
	h.t.Helper()
	var ig, cv any
	if igdbID != 0 {
		ig = igdbID
	}
	if cover != "" {
		cv = cover
	}
	res, err := h.db.Exec(`INSERT INTO games (title, sort_title, normalized_title, igdb_id, cover_url, created_at) VALUES (?, ?, ?, ?, ?, 1)`,
		title, SortTitle(title), Normalize(title), ig, cv)
	if err != nil {
		h.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (h *harness) place(productID, gameID int64, source string) {
	h.t.Helper()
	if _, err := h.db.Exec(`UPDATE store_products SET game_id = ?, match_source = ? WHERE id = ?`, gameID, source, productID); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) locked(productID int64) bool {
	return h.count(`SELECT match_locked FROM store_products WHERE id = ?`, productID) == 1
}

func TestMergeMovesLocksAndDeletesSources(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	alice, bob := h.user("alice"), h.user("bob")

	target := h.newGame("Target Game", 100, "https://cdn.example.com/target.jpg")
	srcA := h.newGame("Source A", 200, "")
	srcB := h.newGame("Source B", 0, "")
	pt := h.product("steam", "1", "Target Game", "", false)
	pa := h.product("gog", "2", "Source A", "", false)
	pb1 := h.product("epic", "3", "Source B", "", false)
	pb2 := h.product("amazon", "4", "Source B Amazon", "", true)
	h.place(pt, target, "igdb")
	h.place(pa, srcA, "igdb")
	h.place(pb1, srcB, "title")
	h.place(pb2, srcB, "manual")
	if _, err := h.db.Exec(`UPDATE games SET summary = 'Keep me', metadata_source = 'igdb' WHERE id = ?`, target); err != nil {
		t.Fatal(err)
	}
	h.hide(alice, srcA)
	h.hide(bob, srcA)
	h.hide(alice, srcB)
	h.hide(alice, target) // duplicate of a moved row

	got, err := h.svc.Merge(ctx, target, []int64{srcA, srcB, srcA})
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != target || len(got.Products) != 4 || got.IGDBID == nil || *got.IGDBID != 100 {
		t.Fatalf("merged game = %+v", got)
	}
	for _, p := range []int64{pa, pb1, pb2} {
		g, src, _ := h.gameOf(p)
		if g != target || src != "manual" || !h.locked(p) {
			t.Fatalf("product %d: game=%d source=%q locked=%v", p, g, src, h.locked(p))
		}
	}
	if h.count(`SELECT COUNT(*) FROM games WHERE id IN (?, ?)`, srcA, srcB) != 0 || h.games() != 1 {
		t.Fatalf("source games must be gone (games=%d)", h.games())
	}
	var summary, source string
	if err := h.db.QueryRow(`SELECT summary, metadata_source FROM games WHERE id = ?`, target).Scan(&summary, &source); err != nil {
		t.Fatal(err)
	}
	if summary != "Keep me" || source != "igdb" || h.gameIGDB(target).Int64 != 100 {
		t.Fatalf("target metadata changed: %q %q %v", summary, source, h.gameIGDB(target))
	}
	if !h.hiddenBy(alice, target) || !h.hiddenBy(bob, target) || h.count(`SELECT COUNT(*) FROM hidden_games`) != 2 {
		t.Fatalf("hidden rows must follow the merge without duplicates: %d rows", h.count(`SELECT COUNT(*) FROM hidden_games`))
	}

	// Locked products survive a later automatic pass.
	h.fake.ids[steamRef("2")] = 999
	if _, err := h.svc.Backfill(ctx); err != nil {
		t.Fatal(err)
	}
	if g, _, _ := h.gameOf(pa); g != target {
		t.Fatal("a merged product was moved by the matcher")
	}
}

func TestMergeAdoptsSourceIGDBIDWhenTargetHasNone(t *testing.T) {
	h := newHarness(t)
	target := h.newGame("Plain", 0, "")
	src := h.newGame("Known", 321, "")
	h.place(h.product("steam", "1", "Known", "", false), src, "igdb")
	got, err := h.svc.Merge(context.Background(), target, []int64{src})
	if err != nil {
		t.Fatal(err)
	}
	if got.IGDBID == nil || *got.IGDBID != 321 {
		t.Fatalf("igdb id = %v, want the source's 321 adopted", got.IGDBID)
	}
}

func TestMergeValidation(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a := h.newGame("A", 0, "")
	b := h.newGame("B", 0, "")
	pa := h.product("steam", "1", "A", "", false)
	h.place(pa, a, "title")

	for name, tc := range map[string]struct {
		target  int64
		sources []int64
		code    string
	}{
		"empty sources":    {a, nil, CodeMergeInvalid},
		"into itself":      {a, []int64{a}, CodeMergeInvalid},
		"bad id":           {a, []int64{0}, CodeMergeInvalid},
		"too many sources": {a, manyIDs(MaxMergeSources + 1), CodeMergeInvalid},
		"unknown target":   {999, []int64{a}, "not_found"},
		"unknown source":   {a, []int64{b, 999}, "not_found"},
	} {
		_, err := h.svc.Merge(ctx, tc.target, tc.sources)
		if !apierr.Is(err, tc.code) {
			t.Errorf("%s: err = %v, want %s", name, err, tc.code)
		}
	}
	// A failed merge changes nothing (all or nothing).
	if h.games() != 2 || h.count(`SELECT COUNT(*) FROM games WHERE id = ?`, b) != 1 {
		t.Fatalf("a rejected merge deleted something: games=%d", h.games())
	}
	if g, _, _ := h.gameOf(pa); g != a || h.locked(pa) {
		t.Fatal("a rejected merge touched a product")
	}
}

func manyIDs(n int) []int64 {
	out := make([]int64, n)
	for i := range out {
		out[i] = int64(i + 1000)
	}
	return out
}

func TestSplitMovesProductToNewLockedGame(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	game := h.newGame("Shared", 77, "https://cdn.example.com/shared.jpg")
	keep := h.product("steam", "1", "Shared", "", false)
	split := h.product("gog", "2", "Shared (GOG Edition)", "", false)
	if _, err := h.db.Exec(`UPDATE store_products SET cover_url = 'https://cdn.example.com/gog-cover.jpg', hero_url = 'https://cdn.example.com/gog-hero.jpg' WHERE id = ?`, split); err != nil {
		t.Fatal(err)
	}
	h.place(keep, game, "igdb")
	h.place(split, game, "igdb")

	res, err := h.svc.Split(ctx, split)
	if err != nil {
		t.Fatal(err)
	}
	if res.Game.ID == game || res.Game.Title != "Shared (GOG Edition)" || res.Game.IGDBID != nil || len(res.Game.Products) != 1 {
		t.Fatalf("new game = %+v", res.Game)
	}
	if res.Previous == nil || res.Previous.ID != game || len(res.Previous.Products) != 1 || res.Previous.Products[0].ID != keep {
		t.Fatalf("previous game = %+v", res.Previous)
	}
	g, src, _ := h.gameOf(split)
	if g != res.Game.ID || src != "manual" || !h.locked(split) {
		t.Fatalf("split product: game=%d source=%q locked=%v", g, src, h.locked(split))
	}
	var cover, hero string
	if err := h.db.QueryRow(`SELECT cover_url, hero_url FROM games WHERE id = ?`, g).Scan(&cover, &hero); err != nil {
		t.Fatal(err)
	}
	if cover != "https://cdn.example.com/gog-cover.jpg" || hero != "https://cdn.example.com/gog-hero.jpg" {
		t.Fatalf("new game art = %q %q, want the product's", cover, hero)
	}
	if g2, src2, _ := h.gameOf(keep); g2 != game || src2 != "igdb" || h.locked(keep) {
		t.Fatalf("the other product must stay put: game=%d source=%q locked=%v", g2, src2, h.locked(keep))
	}

	// The matcher leaves the split product alone, even when IGDB says otherwise.
	h.fake.ids[gogRef("2")] = 77
	if _, err := h.db.Exec(`UPDATE store_products SET external_ids = '{"gog":"2"}', igdb_checked_at = NULL WHERE id = ?`, split); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Backfill(ctx); err != nil {
		t.Fatal(err)
	}
	if g3, _, _ := h.gameOf(split); g3 != res.Game.ID {
		t.Fatal("a split product was re-matched")
	}
}

func TestSplitOfAloneProductOnlyLocks(t *testing.T) {
	h := newHarness(t)
	game := h.newGame("Solo", 5, "")
	p := h.product("steam", "1", "Solo", "", false)
	h.place(p, game, "igdb")
	res, err := h.svc.Split(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if res.Game.ID != game || res.Previous != nil || h.games() != 1 {
		t.Fatalf("an only product must stay in its game: %+v (games=%d)", res, h.games())
	}
	if _, src, _ := h.gameOf(p); src != "manual" || !h.locked(p) {
		t.Fatalf("source=%q locked=%v", src, h.locked(p))
	}
	// Repeating is harmless; unknown ids are 404.
	if _, err := h.svc.Split(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Split(context.Background(), 12345); !apierr.Is(err, "not_found") {
		t.Fatalf("err = %v", err)
	}
}

func TestSplitOfUnmatchedProduct(t *testing.T) {
	h := newHarness(t)
	p := h.product("steam", "1", "Orphan", "", false)
	res, err := h.svc.Split(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if res.Game.Title != "Orphan" || res.Previous != nil {
		t.Fatalf("result = %+v", res)
	}
	if g, _, _ := h.gameOf(p); g != res.Game.ID || !h.locked(p) {
		t.Fatal("unmatched product was not placed and locked")
	}
}

func TestSearchGames(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	signer := imgproxy.NewSigner([]byte("0123456789abcdef0123456789abcdef"))
	h.svc.signer = signer
	zelda := h.newGame("The Legend of Zelda", 1, "https://images.igdb.com/igdb/image/upload/t_cover_big_2x/co1.jpg")
	mario := h.newGame("Super Mario", 0, "")
	h.newGame("100% Percent", 0, "")
	h.place(h.product("steam", "1", "Zelda: Breath", "", false), zelda, "igdb")
	h.place(h.product("gog", "2", "Mario Deluxe Edition", "", true), mario, "manual")
	h.place(h.product("epic", "3", "Wild Zelda Clone", "", false), mario, "title")

	search := func(q string) []AdminGame {
		t.Helper()
		out, err := h.svc.SearchGames(ctx, q, 0)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := search(""); len(got) != 3 || got[0].Title != "100% Percent" {
		t.Fatalf("all games = %d, first %q", len(got), got[0].Title)
	}
	got := search("zelda")
	if len(got) != 2 {
		t.Fatalf("zelda hits = %d, want the Zelda game and the game holding a Zelda-titled product", len(got))
	}
	var z AdminGame
	for _, g := range got {
		if g.ID == zelda {
			z = g
		}
	}
	if z.IGDBID == nil || *z.IGDBID != 1 || len(z.Products) != 1 || z.Products[0].Store != "steam" || z.Products[0].MatchSource == nil || *z.Products[0].MatchSource != "igdb" {
		t.Fatalf("zelda = %+v", z)
	}
	if z.CoverURL == nil || !strings.HasPrefix(*z.CoverURL, "/img/") {
		t.Fatalf("cover must go through the image proxy signer, got %v", z.CoverURL)
	}
	if m := search("MARIO"); len(m) != 1 || len(m[0].Products) != 2 || !m[0].Products[0].Locked && !m[0].Products[1].Locked {
		t.Fatalf("mario = %+v", m)
	}
	if n := len(search(`%`)); n != 1 {
		t.Fatalf("a percent sign must be literal, got %d hits", n)
	}
	if n := len(search(`' OR 1=1 --`)); n != 0 {
		t.Fatalf("injection-looking input matched %d games", n)
	}
	if byID := search(strconv.FormatInt(mario, 10)); len(byID) != 1 || byID[0].ID != mario {
		t.Fatalf("search by game id = %+v", byID)
	}
	// Case and accents do not matter, in any language the UI has.
	h.newGame("ÉTOILE Şehir", 0, "")
	h.place(h.product("gog", "4", "Pokémon Ünlü", "", false), h.newGame("Other", 0, ""), "title")
	for _, q := range []string{"étoile", "etoile", "şehir", "ŞEHİR", "sehir", "pokemon", "POKÉMON", "ünlü"} {
		if n := len(search(q)); n != 1 {
			t.Errorf("%q: %d hits, want 1", q, n)
		}
	}
	if lim, _ := h.svc.SearchGames(ctx, "", 2); len(lim) != 2 {
		t.Fatalf("limit ignored: %d", len(lim))
	}
}

// A user who hid a game must keep hiding their copy when automation or the
// admin takes only that copy out of the game.
func TestPartialMovesKeepHiddenGames(t *testing.T) {
	for name, move := range map[string]func(h *harness, p int64){
		"split": func(h *harness, p int64) {
			if _, err := h.svc.Split(h.t.Context(), p); err != nil {
				h.t.Fatal(err)
			}
		},
		"igdb": func(h *harness, p int64) {
			h.fake.ids[steamRef("1")] = 99
			h.exec(`UPDATE store_products SET igdb_checked_at = NULL WHERE id = ?`, p)
			h.backfill()
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			game := h.newGame("Shared", 77, "")
			mine, other := h.steam("1", "Shared"), h.gog("2", "Shared")
			h.fake.ids[gogRef("2")] = 77
			alice, bob, carol := h.user("alice"), h.user("bob"), h.user("carol")
			for user, product := range map[int64]int64{alice: mine, bob: other, carol: mine} {
				h.place(product, game, "igdb")
				h.exec(`INSERT INTO store_accounts (user_id, store, external_id, display_name, next_sync_at, created_at)
					VALUES (?, 'steam', ?, 'x', 0, 0)`, user, user)
				h.exec(`INSERT INTO ownerships (account_id, product_id, first_seen_at, last_seen_at)
					SELECT id, ?, 1, 1 FROM store_accounts WHERE user_id = ?`, product, user)
			}
			h.hide(alice, game)
			h.hide(bob, game)

			move(h, mine)
			moved, _, _ := h.gameOf(mine)
			if stay, _, _ := h.gameOf(other); moved == game || stay != game {
				t.Fatalf("products in games %d and %d, want only the first to leave %d", moved, stay, game)
			}
			if !h.hiddenBy(alice, moved) || !h.hiddenBy(alice, game) || !h.hiddenBy(bob, game) {
				t.Error("a hidden-game row was lost")
			}
			if h.hiddenBy(bob, moved) || h.hiddenBy(carol, moved) {
				t.Error("the new game is hidden for a user who does not own the copy or did not hide it")
			}
		})
	}
}

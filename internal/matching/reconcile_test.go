// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/migrations"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/igdb"
)

const plague = "A Plague Tale: Innocence"

func (h *harness) exec(query string, args ...any) int64 {
	h.t.Helper()
	res, err := h.db.Exec(query, args...)
	if err != nil {
		h.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// game inserts a game; igdbID 0 means none.
func (h *harness) game(title string, igdbID int64) int64 {
	h.t.Helper()
	return h.exec(`INSERT INTO games (title, sort_title, normalized_title, igdb_id, created_at) VALUES (?, ?, ?, NULLIF(?, 0), 1)`,
		title, title, titleKey(title), igdbID)
}

// in adds an epic product already placed in a game.
func (h *harness) in(gameID int64, pid, title string, locked bool) int64 {
	h.t.Helper()
	id := h.product("epic", pid, title, "", locked)
	h.exec(`UPDATE store_products SET game_id = ?, match_source = 'new' WHERE id = ?`, gameID, id)
	return id
}

func (h *harness) sync() {
	h.t.Helper()
	if _, err := h.svc.MatchUnmatched(context.Background()); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) reconcile() int {
	h.t.Helper()
	n, err := h.svc.ReconcileDuplicates(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	return n
}

func (h *harness) assertShared(igdbID int64, products ...int64) {
	h.t.Helper()
	first, _, _ := h.gameOf(products[0])
	for _, p := range products {
		if g, _, _ := h.gameOf(p); g != first {
			h.t.Fatalf("product %d is in game %d, want %d", p, g, first)
		}
	}
	if h.games() != 1 || h.gameIGDB(first).Int64 != igdbID {
		h.t.Fatalf("games = %d, igdb = %v; want one game with %d", h.games(), h.gameIGDB(first), igdbID)
	}
}

func TestNoDuplicateRegardlessOfSyncOrder(t *testing.T) {
	for _, epicFirst := range []bool{true, false} {
		h := newHarness(t)
		h.fake.ids[gogRef("1")] = 27316
		var epic, gog int64
		if epicFirst {
			epic = h.epic("e", plague)
			h.sync()
			old, _, _ := h.gameOf(epic)
			h.hide(h.user("alice"), old)
			gog = h.gog("1", plague)
			h.sync()
			if g, _, _ := h.gameOf(gog); g != old || !h.hiddenBy(1, old) {
				t.Fatalf("the existing title game must adopt the id: %d != %d", g, old)
			}
		} else {
			gog = h.gog("1", plague)
			h.sync()
			epic = h.epic("e", plague)
			h.sync()
		}
		h.assertShared(27316, epic, gog)
		h.backfill()
		h.assertShared(27316, epic, gog)
	}
}

func TestHitsAreAppliedFirstWithinABatch(t *testing.T) {
	h := newHarness(t)
	h.fake.ids[gogRef("1")] = 27316
	epic := h.epic("e", plague)
	gog := h.gog("1", plague)
	h.sync()
	h.assertShared(27316, epic, gog)
	if _, src, _ := h.gameOf(epic); src != "title" {
		t.Fatalf("epic source = %q, want title", src)
	}
}

func TestIGDBHitAbsorbsDuplicatesAndFillsArtwork(t *testing.T) {
	h := newHarness(t)
	target := h.game(plague, 27316)
	h.exec(`UPDATE games SET hero_url = 'https://cdn.example.com/kept.jpg' WHERE id = ?`, target)
	dup := h.game(plague, 0)
	h.exec(`UPDATE games SET cover_url = 'https://cdn.example.com/dup-cover.jpg' WHERE id = ?`, dup)
	epic := h.in(dup, "e", plague, false)
	h.hide(h.user("alice"), dup)
	h.fake.ids[gogRef("1")] = 27316
	gog := h.gog("1", plague)
	h.exec(`UPDATE store_products SET hero_url = 'https://cdn.example.com/other.jpg', igdb_checked_at = NULL WHERE id = ?`, gog)
	h.exec(`UPDATE store_products SET igdb_checked_at = 1 WHERE id = ?`, epic)
	h.backfill()
	h.assertShared(27316, epic, gog)
	if !h.hiddenBy(1, target) {
		t.Fatal("hidden row did not follow")
	}
	if h.count(`SELECT COUNT(*) FROM games WHERE cover_url = 'https://cdn.example.com/dup-cover.jpg' AND hero_url = 'https://cdn.example.com/kept.jpg'`) != 1 {
		t.Fatal("missing artwork must be filled and existing artwork kept")
	}
}

func TestLockedGamesAreNeverAdoptedOrAbsorbed(t *testing.T) {
	h := newHarness(t)
	manual := h.game(plague, 0)
	locked := h.in(manual, "locked", plague, true)
	h.fake.ids[gogRef("1")] = 27316
	gog := h.gog("1", plague)
	h.sync()
	h.backfill()
	h.reconcile()
	if g, _, _ := h.gameOf(locked); g != manual || h.gameIGDB(manual).Valid {
		t.Fatalf("locked game changed: %d igdb %v", g, h.gameIGDB(manual))
	}
	if g, _, _ := h.gameOf(gog); g == manual || h.games() != 2 {
		t.Fatalf("gog joined the locked game (%d games)", h.games())
	}

	// A manual split does not attract new title matches over an unlocked game.
	h2 := newHarness(t)
	split := h2.game("Example", 0)
	h2.in(split, "locked", "Example", true)
	open := h2.game("Example", 0)
	h2.in(open, "open", "Example", false)
	added := h2.epic("new", "Example")
	h2.sync()
	if g, _, _ := h2.gameOf(added); g != open || h2.games() != 2 {
		t.Fatalf("new product in game %d, want the unlocked %d (%d games)", g, open, h2.games())
	}
}

func TestMatchAndReconcileKeepMegaManXSeparate(t *testing.T) {
	h := newHarness(t)
	x := h.epic("x", "Mega Man X")
	ten := h.gog("10", "Mega Man 10")
	h.sync()

	assertSeparate := func() {
		t.Helper()
		gx, _, _ := h.gameOf(x)
		g10, _, _ := h.gameOf(ten)
		if gx == 0 || g10 == 0 || gx == g10 {
			t.Fatalf("want two distinct games, got IDs %d and %d", gx, g10)
		}
	}
	assertSeparate()
	h.reconcile()
	assertSeparate()
}

func TestReconcileDuplicates(t *testing.T) {
	h := newHarness(t)
	// One IGDB game, known under IGDB's name too.
	backed := h.game("Localised Name", 5)
	h.exec(`UPDATE games SET igdb_normalized_title = 'example quest' WHERE id = ?`, backed)
	a := h.in(h.game("Example Quest", 0), "a", "Example Quest", false)
	// Two games without an id: the oldest stays.
	oldest := h.game("Twins", 0)
	b := h.in(oldest, "b", "Twins", false)
	c := h.in(h.game("Twins", 0), "c", "Twins", false)
	// Two IGDB games with one name: none is chosen.
	h.game("Prey", 1)
	h.game("Prey", 2)
	prey := h.game("Prey", 0)
	d := h.in(prey, "d", "Prey", false)
	// A product IGDB resolved keeps its game.
	resolved := h.game("Example Quest", 0)
	e := h.in(resolved, "e", "Example Quest", false)
	h.exec(`UPDATE store_products SET igdb_id = 9 WHERE id = ?`, e)

	if n := h.reconcile(); n != 2 {
		t.Fatalf("removed = %d, want 2", n)
	}
	for p, want := range map[int64]int64{a: backed, b: oldest, c: oldest, d: prey, e: resolved} {
		if g, _, _ := h.gameOf(p); g != want {
			t.Errorf("product %d in game %d, want %d", p, g, want)
		}
	}
	if _, src, _ := h.gameOf(a); src != "title" {
		t.Errorf("source = %q, want title", src)
	}
	if n := h.reconcile(); n != 0 {
		t.Fatalf("second run removed %d", n)
	}
}

func TestTitleLookupMatchesProductsWithoutIDs(t *testing.T) {
	h := newHarness(t)
	h.fake.titles[plague] = 27316
	h.fake.searchTitles["Hidden Gem"] = 42
	epic := h.epic("e", plague)
	amazon := h.product("amazon", "am", "Hidden Gem", "", false)
	h.fake.games[27316] = igdb.Game{ID: 27316, Name: plague, Summary: "Rats."}

	h.sync()
	if g, src, id := h.gameOf(epic); src != "igdb" || id.Int64 != 27316 || h.gameIGDB(g).Int64 != 27316 {
		t.Fatalf("epic: source %q igdb %v", src, id)
	}
	if h.checkedAt(amazon).Valid {
		t.Fatal("a sync miss must wait for the search")
	}
	if len(h.fake.titleReqs) != 1 || h.fake.titleReqs[0].search {
		t.Fatalf("a sync must not search: %+v", h.fake.titleReqs)
	}
	h.backfill()
	if _, _, id := h.gameOf(amazon); id.Int64 != 42 {
		t.Fatalf("amazon igdb = %v", id)
	}
}

func TestExternalIDsOutrankTitles(t *testing.T) {
	h := newHarness(t)
	h.fake.ids[steamRef("1")] = 10
	h.fake.titles["Alpha"] = 99
	p := h.steam("1", "Alpha")
	h.sync()
	if _, _, id := h.gameOf(p); id.Int64 != 10 || len(h.fake.titleReqs) != 0 {
		t.Fatalf("igdb = %v, title lookups = %d", id, len(h.fake.titleReqs))
	}
}

func TestTitleLookupFailure(t *testing.T) {
	h := newHarness(t)
	h.fake.ids[steamRef("1")] = 10
	h.fake.failTitles = igdb.ErrUpstream
	hit := h.steam("1", "Alpha")
	miss := h.epic("e", "Beta")
	h.sync()
	if _, _, id := h.gameOf(hit); id.Int64 != 10 {
		t.Fatalf("the external id hit must still apply: %v", id)
	}
	if g, src, _ := h.gameOf(miss); g == 0 || src != "new" || h.checkedAt(miss).Valid {
		t.Fatalf("fallback: game %d source %q checked %v", g, src, h.checkedAt(miss))
	}
	if _, err := h.svc.Backfill(context.Background()); !errors.Is(err, igdb.ErrUpstream) || h.checkedAt(miss).Valid {
		t.Fatalf("strict: err = %v checked %v", err, h.checkedAt(miss))
	}
}

// A slow background search must not hold up a sync.
func TestSearchDoesNotBlockSync(t *testing.T) {
	h := newHarness(t)
	h.epic("e", "Slow")
	searching, release := make(chan struct{}), make(chan struct{})
	h.fake.onTitles = func(search bool) {
		if search {
			close(searching)
			<-release
		}
	}
	done := make(chan error)
	go func() { _, err := h.svc.Backfill(context.Background()); done <- err }()
	<-searching
	synced := make(chan error)
	go func() { _, err := h.svc.MatchUnmatched(context.Background()); synced <- err }()
	select {
	case err := <-synced:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("MatchUnmatched waited for the background search")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if h.games() != 1 {
		t.Fatalf("games = %d", h.games())
	}
}

func TestMetadataStoresNormalizedNameAndReconciles(t *testing.T) {
	h := newHarness(t)
	backed := h.game("Localised Name", 5)
	unnamed := h.game("Unnamed", 6)
	gone := h.game("Gone", 7)
	// Fresh metadata from before the column existed.
	h.exec(`UPDATE games SET metadata_updated_at = ?`, h.now.Unix())
	dup := h.in(h.game("Example Quest", 0), "a", "Example Quest", false)
	h.exec(`UPDATE store_products SET igdb_checked_at = 1 WHERE id = ?`, dup)
	h.fake.games[5] = igdb.Game{ID: 5, Name: "The Example Quest"}
	h.fake.games[6] = igdb.Game{ID: 6}
	h.svc.batch = 1 // must terminate even for games without a name
	if err := h.svc.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]string{backed: "example quest", unnamed: "", gone: ""} {
		var got sql.NullString
		if err := h.db.QueryRow(`SELECT igdb_normalized_title FROM games WHERE id = ?`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !got.Valid || got.String != want {
			t.Errorf("game %d: igdb_normalized_title = %v, want %q", id, got, want)
		}
	}
	if g, _, _ := h.gameOf(dup); g != backed {
		t.Fatalf("duplicate in game %d, want %d", g, backed)
	}
}

func TestMatchUnmatchedNudgesForMissingMetadata(t *testing.T) {
	h := newHarness(t)
	h.fake.ids[steamRef("1")] = 10
	h.steam("1", "Alpha")
	h.sync() // the hit leaves no lookup pending, only metadata
	if n, _ := h.svc.PendingLookups(context.Background()); n != 0 {
		t.Fatalf("pending lookups = %d", n)
	}
	select {
	case <-h.svc.nudge:
	default:
		t.Fatal("an IGDB game without metadata must nudge the job")
	}
}

func TestTitleMatchingMigrationRequeuesUnmatched(t *testing.T) {
	h := newHarness(t)
	p, err := goose.NewProvider(goose.DialectSQLite3, h.db, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := p.DownTo(ctx, 5); err != nil {
		t.Fatal(err)
	}
	miss, hit, locked := h.epic("miss", "A"), h.epic("hit", "B"), h.product("epic", "locked", "C", "", true)
	h.exec(`UPDATE store_products SET igdb_checked_at = 1`)
	h.exec(`UPDATE store_products SET igdb_id = 3 WHERE id = ?`, hit)
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if h.checkedAt(miss).Valid || !h.checkedAt(hit).Valid || !h.checkedAt(locked).Valid {
		t.Fatalf("checked: miss %v hit %v locked %v", h.checkedAt(miss), h.checkedAt(hit), h.checkedAt(locked))
	}
}

// A title two IGDB games carry (an original and its remake) says nothing about
// which one a product is.
func TestAmbiguousTitleJoinsNoIGDBGame(t *testing.T) {
	for name, second := range map[string]string{
		"same title":     `UPDATE games SET normalized_title = 'prey' WHERE igdb_id = 2`,
		"same IGDB name": `UPDATE games SET igdb_normalized_title = 'prey' WHERE igdb_id = 2`,
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			a, b := h.game("Prey", 1), h.game("Prey (2017)", 2)
			h.exec(second)
			first := h.epic("e1", "Prey")
			h.sync()
			own, src, _ := h.gameOf(first)
			if own == a || own == b || src != "new" || h.gameIGDB(own).Valid {
				t.Fatalf("product in game %d (%s), want a new one", own, src)
			}
			// The next one shares that game instead of adding another.
			next := h.product("amazon", "a1", "Prey", "", false)
			h.sync()
			if g, _, _ := h.gameOf(next); g != own || h.games() != 3 {
				t.Fatalf("second product in game %d, want %d (%d games)", g, own, h.games())
			}
		})
	}
}

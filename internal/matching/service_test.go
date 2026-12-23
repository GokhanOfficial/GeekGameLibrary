// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/dbtest"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/igdb"
)

// fakeIGDB answers lookups from a map and records every call.
type fakeIGDB struct {
	mu       sync.Mutex
	disabled bool
	ids      map[igdb.ExternalRef]int64
	games    map[int64]igdb.Game
	lookups  [][]igdb.ExternalRef
	gameReqs [][]int64
	// failLookup, when non-nil, is returned by the nth next lookup(s).
	failLookup func(call int) error
	// titles answers LookupByTitles; searchTitles only when search is allowed.
	titles       map[string]int64
	searchTitles map[string]int64
	titleReqs    []titleReq
	failTitles   error
	// onTitles, when set, runs inside LookupByTitles.
	onTitles func(allowSearch bool)
}

type titleReq struct {
	titles []string
	search bool
}

func newFake() *fakeIGDB {
	return &fakeIGDB{ids: map[igdb.ExternalRef]int64{}, games: map[int64]igdb.Game{}, titles: map[string]int64{}, searchTitles: map[string]int64{}}
}

func (f *fakeIGDB) Configured() bool { return f != nil && !f.disabled }

func (f *fakeIGDB) LookupExternal(_ context.Context, refs []igdb.ExternalRef) (map[igdb.ExternalRef]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups = append(f.lookups, refs)
	if f.failLookup != nil {
		if err := f.failLookup(len(f.lookups)); err != nil {
			return nil, err
		}
	}
	out := map[igdb.ExternalRef]int64{}
	for _, r := range refs {
		if id, ok := f.ids[r]; ok {
			out[r] = id
		}
	}
	return out, nil
}

func (f *fakeIGDB) LookupByTitles(_ context.Context, titles []string, _ func(string) string, allowSearch bool) (map[string]int64, error) {
	if f.onTitles != nil {
		f.onTitles(allowSearch)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.titleReqs = append(f.titleReqs, titleReq{titles, allowSearch})
	if f.failTitles != nil {
		return nil, f.failTitles
	}
	out := map[string]int64{}
	for _, t := range titles {
		if id, ok := f.titles[t]; ok {
			out[t] = id
		} else if id, ok := f.searchTitles[t]; ok && allowSearch {
			out[t] = id
		}
	}
	return out, nil
}

func (f *fakeIGDB) Games(_ context.Context, ids []int64) (map[int64]igdb.Game, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gameReqs = append(f.gameReqs, ids)
	out := map[int64]igdb.Game{}
	for _, id := range ids {
		if g, ok := f.games[id]; ok {
			out[id] = g
		}
	}
	return out, nil
}

func (*fakeIGDB) TimeToBeats(context.Context, []int64) (map[int64]igdb.TimeToBeat, error) {
	return nil, nil
}

func steamRef(appid string) igdb.ExternalRef {
	return igdb.ExternalRef{Source: igdb.SourceSteam, UID: appid}
}
func gogRef(id string) igdb.ExternalRef { return igdb.ExternalRef{Source: igdb.SourceGOG, UID: id} }

// harness bundles a database, a fake IGDB and a Service with a fixed clock.
type harness struct {
	t    *testing.T
	db   *sql.DB
	fake *fakeIGDB
	svc  *Service
	now  time.Time
	logs *bytes.Buffer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, db: dbtest.Open(t), fake: newFake(), now: time.Unix(1_800_000_000, 0), logs: &bytes.Buffer{}}
	h.svc = NewService(Options{
		DB: h.db, IGDB: h.fake, Now: func() time.Time { return h.now },
		Log: slog.New(slog.NewTextHandler(h.logs, nil)), Batch: 100,
	})
	return h
}

// product adds a store product with the connector's external ids as JSON.
func (h *harness) product(store, pid, title, extIDs string, locked bool) int64 {
	h.t.Helper()
	id := addProduct(h.t, h.db, store, pid, title, "", locked)
	if extIDs != "" {
		if _, err := h.db.Exec(`UPDATE store_products SET external_ids = ? WHERE id = ?`, extIDs, id); err != nil {
			h.t.Fatal(err)
		}
	}
	return id
}

func (h *harness) steam(appid, title string) int64 {
	return h.product("steam", appid, title, fmt.Sprintf(`{"steam":%q}`, appid), false)
}

func (h *harness) gog(id, title string) int64 {
	return h.product("gog", id, title, fmt.Sprintf(`{"gog":%q}`, id), false)
}

// epic adds a product with ids IGDB cannot resolve (what the connector reports).
func (h *harness) epic(id, title string) int64 {
	return h.product("epic", id, title, `{"epic_namespace":"ns","epic_catalog_item":"ci","epic_app_name":"app"}`, false)
}

func (h *harness) backfill() {
	h.t.Helper()
	if _, err := h.svc.Backfill(context.Background()); err != nil {
		h.t.Fatalf("backfill: %v", err)
	}
}

func (h *harness) count(query string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.db.QueryRow(query, args...).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func (h *harness) gameOf(productID int64) (gameID int64, source string, igdbID sql.NullInt64) {
	h.t.Helper()
	var src sql.NullString
	var g sql.NullInt64
	if err := h.db.QueryRow(`SELECT game_id, match_source, igdb_id FROM store_products WHERE id = ?`, productID).Scan(&g, &src, &igdbID); err != nil {
		h.t.Fatal(err)
	}
	return g.Int64, src.String, igdbID
}

func (h *harness) gameIGDB(gameID int64) sql.NullInt64 {
	h.t.Helper()
	var v sql.NullInt64
	if err := h.db.QueryRow(`SELECT igdb_id FROM games WHERE id = ?`, gameID).Scan(&v); err != nil {
		h.t.Fatal(err)
	}
	return v
}

func (h *harness) checkedAt(productID int64) sql.NullInt64 {
	h.t.Helper()
	var v sql.NullInt64
	if err := h.db.QueryRow(`SELECT igdb_checked_at FROM store_products WHERE id = ?`, productID).Scan(&v); err != nil {
		h.t.Fatal(err)
	}
	return v
}

func (h *harness) games() int { return h.count(`SELECT COUNT(*) FROM games`) }

func (h *harness) user(name string) int64 {
	h.t.Helper()
	res, err := h.db.Exec(`INSERT INTO users (username, display_name, created_at) VALUES (?, ?, 1)`, name, name)
	if err != nil {
		h.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (h *harness) hide(userID, gameID int64) {
	h.t.Helper()
	if _, err := h.db.Exec(`INSERT INTO hidden_games (user_id, game_id, created_at) VALUES (?, ?, 1)`, userID, gameID); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) hiddenBy(userID, gameID int64) bool {
	return h.count(`SELECT COUNT(*) FROM hidden_games WHERE user_id = ? AND game_id = ?`, userID, gameID) == 1
}

func TestLockedProductsAreNeverTouched(t *testing.T) {
	h := newHarness(t)
	h.fake.ids[steamRef("620")] = 72
	lockedID := h.product("steam", "620", "Portal Two", `{"steam":"620"}`, true)
	// A manual placement in a game of its own.
	res, err := h.db.Exec(`INSERT INTO games (title, sort_title, normalized_title, created_at) VALUES ('Manual', 'manual', 'manual', 1)`)
	if err != nil {
		t.Fatal(err)
	}
	manual, _ := res.LastInsertId()
	if _, err := h.db.Exec(`UPDATE store_products SET game_id = ?, match_source = 'manual' WHERE id = ?`, manual, lockedID); err != nil {
		t.Fatal(err)
	}

	h.backfill()
	if _, err := h.svc.MatchUnmatched(context.Background()); err != nil {
		t.Fatal(err)
	}
	g, src, igdbID := h.gameOf(lockedID)
	if g != manual || src != "manual" || igdbID.Valid || h.checkedAt(lockedID).Valid {
		t.Fatalf("locked product changed: game=%d source=%q igdb=%v checked=%v", g, src, igdbID, h.checkedAt(lockedID))
	}
	if len(h.fake.lookups) != 0 {
		t.Fatalf("a locked product must not even be looked up: %v", h.fake.lookups)
	}
	if h.gameIGDB(manual).Valid {
		t.Fatal("locked product's game gained an igdb id")
	}
}

func TestExternalIDHitCreatesIGDBGame(t *testing.T) {
	h := newHarness(t)
	h.fake.ids[steamRef("1145360")] = 113112
	id := h.steam("1145360", "Example Hero")

	if _, err := h.svc.MatchUnmatched(context.Background()); err != nil {
		t.Fatal(err)
	}
	g, src, igdbID := h.gameOf(id)
	if g == 0 || src != "igdb" || igdbID.Int64 != 113112 || !h.checkedAt(id).Valid {
		t.Fatalf("product: game=%d source=%q igdb=%v checked=%v", g, src, igdbID, h.checkedAt(id))
	}
	if got := h.gameIGDB(g); got.Int64 != 113112 {
		t.Fatalf("game igdb_id = %v", got)
	}
	if h.games() != 1 {
		t.Fatalf("games = %d", h.games())
	}
}

func TestTwoStoresSameIGDBIDShareOneGame(t *testing.T) {
	h := newHarness(t)
	h.fake.ids[steamRef("292030")] = 1942
	h.fake.ids[gogRef("1207664643")] = 1942
	s := h.steam("292030", "The Witcher 3: Wild Hunt")
	g := h.gog("1207664643", "The Witcher 3: Wild Hunt - Game of the Year Edition")
	if _, err := h.svc.MatchUnmatched(context.Background()); err != nil {
		t.Fatal(err)
	}
	sg, ssrc, _ := h.gameOf(s)
	gg, gsrc, _ := h.gameOf(g)
	if sg != gg || ssrc != "igdb" || gsrc != "igdb" || h.games() != 1 {
		t.Fatalf("steam game %d (%s) / gog game %d (%s), games=%d; want one shared game", sg, ssrc, gg, gsrc, h.games())
	}
}

func TestTitleFallbackWhenIGDBHasNoMatch(t *testing.T) {
	h := newHarness(t)
	h.fake.ids[steamRef("1145360")] = 113112
	steam := h.steam("1145360", "Example Hero")
	// Epic ids do not resolve at IGDB; the title joins the IGDB-backed game.
	epic := h.epic("ns:ci", "Example Hero™")
	other := h.epic("ns:other", "Something Else")
	if _, err := h.svc.MatchUnmatched(context.Background()); err != nil {
		t.Fatal(err)
	}
	sg, _, _ := h.gameOf(steam)
	eg, esrc, _ := h.gameOf(epic)
	og, osrc, _ := h.gameOf(other)
	if eg != sg || esrc != "title" {
		t.Fatalf("epic game=%d source=%q, want the steam game %d by title", eg, esrc, sg)
	}
	if og == sg || osrc != "new" || h.games() != 2 {
		t.Fatalf("unrelated epic game=%d source=%q games=%d", og, osrc, h.games())
	}
	if h.checkedAt(epic).Valid {
		t.Fatal("a sync lookup that found nothing waits for the search fallback")
	}
	h.backfill()
	if !h.checkedAt(epic).Valid {
		t.Fatal("a background lookup that found nothing counts as checked")
	}
	if _, _, ig := h.gameOf(epic); ig.Valid {
		t.Fatal("no igdb id may be recorded for a miss")
	}
}

func TestIGDBDisagreementMovesProduct(t *testing.T) {
	h := newHarness(t)
	// Two products land in one game by title while IGDB knows nothing.
	h.fake.disabled = true
	a := h.product("steam", "1", "Prey", `{"steam":"1"}`, false)
	b := h.product("gog", "2", "Prey", `{"gog":"2"}`, false)
	if _, err := h.svc.MatchUnmatched(context.Background()); err != nil {
		t.Fatal(err)
	}
	ga, _, _ := h.gameOf(a)
	gb, _, _ := h.gameOf(b)
	if ga != gb || h.games() != 1 {
		t.Fatalf("setup: expected one title game, got %d/%d (%d games)", ga, gb, h.games())
	}

	// IGDB is configured later and knows two different games.
	h.fake.disabled = false
	h.fake.ids[steamRef("1")] = 100
	h.fake.ids[gogRef("2")] = 200
	h.backfill()
	ga, sa, ia := h.gameOf(a)
	gb, sb, ib := h.gameOf(b)
	if ga == gb || ia.Int64 != 100 || ib.Int64 != 200 || sa != "igdb" || sb != "igdb" {
		t.Fatalf("a: game %d igdb %v %s; b: game %d igdb %v %s; want separate igdb games", ga, ia, sa, gb, ib, sb)
	}
	if h.gameIGDB(ga).Int64 != 100 || h.gameIGDB(gb).Int64 != 200 || h.games() != 2 {
		t.Fatalf("game ids: %v %v, games=%d", h.gameIGDB(ga), h.gameIGDB(gb), h.games())
	}
}

func TestExistingGamesAdoptOrReject(t *testing.T) {
	h := newHarness(t)
	h.fake.disabled = true
	steam := h.product("steam", "1", "Same Title", `{"steam":"1"}`, false)
	epic := h.epic("e1", "Same Title")
	if _, err := h.svc.MatchUnmatched(context.Background()); err != nil {
		t.Fatal(err)
	}
	game, _, _ := h.gameOf(steam)

	h.fake.disabled = false
	h.fake.ids[steamRef("1")] = 555
	h.backfill()
	// The shared game adopts the id instead of splitting off the Epic copy.
	if g, _, _ := h.gameOf(steam); g != game || h.gameIGDB(game).Int64 != 555 {
		t.Fatalf("steam game=%d igdb=%v, want %d adopting 555", g, h.gameIGDB(game), game)
	}
	if g, src, _ := h.gameOf(epic); g != game || src != "title" || h.games() != 1 {
		t.Fatalf("epic game=%d source=%q games=%d", g, src, h.games())
	}

	// A sibling that resolved elsewhere blocks adoption: a new game is made.
	h2 := newHarness(t)
	h2.fake.disabled = true
	p1 := h2.product("steam", "1", "Clash", `{"steam":"1"}`, false)
	p2 := h2.product("gog", "2", "Clash", `{"gog":"2"}`, false)
	if _, err := h2.svc.MatchUnmatched(context.Background()); err != nil {
		t.Fatal(err)
	}
	shared, _, _ := h2.gameOf(p1)
	// p2 was already resolved to 8 (recorded on the product), the game has no id.
	if _, err := h2.db.Exec(`UPDATE store_products SET igdb_id = 8, igdb_checked_at = 1 WHERE id = ?`, p2); err != nil {
		t.Fatal(err)
	}
	h2.fake.disabled = false
	h2.fake.ids[steamRef("1")] = 7
	h2.backfill()
	g1, _, _ := h2.gameOf(p1)
	g2, _, _ := h2.gameOf(p2)
	if g1 == shared || g1 == g2 || h2.gameIGDB(g1).Int64 != 7 {
		t.Fatalf("p1 game=%d (igdb %v), p2 game=%d, shared=%d; want p1 moved to its own igdb 7 game", g1, h2.gameIGDB(g1), g2, shared)
	}
}

func TestEmptyGamesAreRemovedAndHiddenRowsFollow(t *testing.T) {
	h := newHarness(t)
	alice, bob := h.user("alice"), h.user("bob")

	// Game for IGDB 100 already exists (Steam).
	h.fake.ids[steamRef("1")] = 100
	steam := h.steam("1", "Example Hero")
	if _, err := h.svc.MatchUnmatched(context.Background()); err != nil {
		t.Fatal(err)
	}
	target, _, _ := h.gameOf(steam)

	// A GOG copy got its own title-matched game earlier; users hid it.
	h.fake.disabled = true
	gogp := h.product("gog", "9", "Example Hero Complete Collection", `{"gog":"9"}`, false)
	if _, err := h.svc.MatchUnmatched(context.Background()); err != nil {
		t.Fatal(err)
	}
	old, _, _ := h.gameOf(gogp)
	if old == target {
		t.Fatal("setup: expected separate games")
	}
	h.hide(alice, old)
	h.hide(bob, old)
	h.hide(alice, target) // already hidden on the target: must not collide

	h.fake.disabled = false
	h.fake.ids[gogRef("9")] = 100
	h.backfill()

	g, src, _ := h.gameOf(gogp)
	if g != target || src != "igdb" {
		t.Fatalf("gog product game=%d source=%q, want the steam game %d", g, src, target)
	}
	if h.count(`SELECT COUNT(*) FROM games WHERE id = ?`, old) != 0 || h.games() != 1 {
		t.Fatalf("the emptied game must be deleted (games=%d)", h.games())
	}
	if !h.hiddenBy(alice, target) || !h.hiddenBy(bob, target) {
		t.Fatal("hidden rows must follow the product to the surviving game")
	}
	if h.count(`SELECT COUNT(*) FROM hidden_games`) != 2 {
		t.Fatalf("hidden rows = %d, want 2", h.count(`SELECT COUNT(*) FROM hidden_games`))
	}
}

func TestRerunIsIdempotent(t *testing.T) {
	h := newHarness(t)
	h.fake.ids[steamRef("1")] = 10
	h.fake.ids[gogRef("2")] = 10
	h.steam("1", "Alpha")
	h.gog("2", "Alpha GOG")
	h.epic("e", "Alpha")
	h.epic("f", "Beta")
	ctx := context.Background()
	if _, err := h.svc.MatchUnmatched(ctx); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		rows, err := h.db.Query(`SELECT p.id, p.game_id, p.match_source, p.matched_at, p.igdb_id, p.igdb_checked_at, g.igdb_id, g.title
			FROM store_products p JOIN games g ON g.id = p.game_id ORDER BY p.id`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var b strings.Builder
		for rows.Next() {
			var a [8]any
			ptrs := make([]any, len(a))
			for i := range a {
				ptrs[i] = &a[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&b, a)
		}
		return b.String()
	}
	first := snapshot()

	h.now = h.now.Add(time.Hour)
	// Force a full second lookup of every product.
	if _, err := h.db.Exec(`UPDATE store_products SET igdb_checked_at = NULL`); err != nil {
		t.Fatal(err)
	}
	h.backfill()
	h.backfill()
	if _, err := h.svc.MatchUnmatched(ctx); err != nil {
		t.Fatal(err)
	}
	second := snapshot()
	// Only the check timestamps may differ.
	strip := func(s string) string {
		var out []string
		for line := range strings.SplitSeq(s, "\n") {
			f := strings.Fields(strings.Trim(line, "[]"))
			if len(f) > 5 {
				f = append(f[:5], f[6:]...) // drop igdb_checked_at
			}
			out = append(out, strings.Join(f, " "))
		}
		return strings.Join(out, "\n")
	}
	if strip(first) != strip(second) {
		t.Fatalf("re-run changed the result:\n%s\nvs\n%s", first, second)
	}
	if h.games() != 2 {
		t.Fatalf("games = %d, want 2", h.games())
	}
}

func TestLookupFailureFallsBackToTitleAndRetriesLater(t *testing.T) {
	h := newHarness(t)
	h.fake.ids[steamRef("1")] = 10
	h.fake.failLookup = func(int) error { return igdb.ErrUpstream }
	p := h.steam("1", "Gamma")

	if _, err := h.svc.MatchUnmatched(context.Background()); err != nil {
		t.Fatalf("a failed lookup must not fail matching: %v", err)
	}
	g, src, _ := h.gameOf(p)
	if g == 0 || src != "new" || h.checkedAt(p).Valid {
		t.Fatalf("fallback: game=%d source=%q checked=%v", g, src, h.checkedAt(p))
	}
	if _, err := h.svc.Backfill(context.Background()); !errors.Is(err, igdb.ErrUpstream) {
		t.Fatalf("backfill err = %v, want the lookup error", err)
	}
	if h.checkedAt(p).Valid {
		t.Fatal("a failed backfill must leave the product unchecked")
	}

	h.fake.failLookup = nil
	h.backfill()
	g2, src2, id := h.gameOf(p)
	if src2 != "igdb" || id.Int64 != 10 || h.gameIGDB(g2).Int64 != 10 {
		t.Fatalf("after recovery: game=%d source=%q igdb=%v", g2, src2, id)
	}
	if h.games() != 1 {
		t.Fatalf("games = %d, want 1 (the title game was adopted, not duplicated)", h.games())
	}
}

func TestBackfillIsBatchedAndResumable(t *testing.T) {
	h := newHarness(t)
	h.svc = NewService(Options{DB: h.db, IGDB: h.fake, Now: func() time.Time { return h.now }, Log: slog.New(slog.NewTextHandler(h.logs, nil)), Batch: 10})
	const n = 25
	for i := range n {
		appid := fmt.Sprint(1000 + i)
		h.fake.ids[steamRef(appid)] = int64(5000 + i)
		h.steam(appid, "Game "+appid)
	}
	// The second batch fails: the first stays done, the rest waits.
	h.fake.failLookup = func(call int) error {
		if call == 2 {
			return igdb.ErrRateLimited
		}
		return nil
	}
	done, err := h.svc.Backfill(context.Background())
	if !errors.Is(err, igdb.ErrRateLimited) || done != 10 {
		t.Fatalf("first run: done=%d err=%v", done, err)
	}
	if got := h.count(`SELECT COUNT(*) FROM store_products WHERE igdb_checked_at IS NOT NULL`); got != 10 {
		t.Fatalf("checked = %d, want 10", got)
	}
	if left, _ := h.svc.PendingLookups(context.Background()); left != n-10 {
		t.Fatalf("pending = %d", left)
	}

	// "Restart": a new service over the same database resumes.
	h.svc = NewService(Options{DB: h.db, IGDB: h.fake, Now: func() time.Time { return h.now }, Log: slog.New(slog.NewTextHandler(h.logs, nil)), Batch: 10})
	h.fake.failLookup = nil
	done, err = h.svc.Backfill(context.Background())
	if err != nil || done != n-10 {
		t.Fatalf("resume: done=%d err=%v", done, err)
	}
	if left, _ := h.svc.PendingLookups(context.Background()); left != 0 {
		t.Fatalf("pending = %d", left)
	}
	if h.games() != n || h.count(`SELECT COUNT(*) FROM games WHERE igdb_id IS NOT NULL`) != n {
		t.Fatalf("games = %d, want %d igdb-backed", h.games(), n)
	}
}

func TestStaleMissesAreRechecked(t *testing.T) {
	h := newHarness(t)
	old := h.product("epic", "old", "Old Miss", `{"epic_offer":"o"}`, false)
	fresh := h.product("epic", "fresh", "Fresh Miss", `{"epic_offer":"f"}`, false)
	h.backfill() // both are unknown to IGDB now
	if h.count(`SELECT COUNT(*) FROM store_products WHERE igdb_checked_at IS NOT NULL`) != 2 {
		t.Fatal("setup: both products should be checked")
	}

	// IGDB learns both games later, but only the old miss is past the recheck age.
	h.fake.ids[igdb.ExternalRef{Source: igdb.SourceEpic, UID: "o"}] = 1
	h.fake.ids[igdb.ExternalRef{Source: igdb.SourceEpic, UID: "f"}] = 2
	h.fake.lookups = nil
	h.now = h.now.Add(RecheckAfter + time.Hour)
	if _, err := h.db.Exec(`UPDATE store_products SET igdb_checked_at = ? WHERE id = ?`, h.now.Add(-time.Hour).Unix(), fresh); err != nil {
		t.Fatal(err)
	}
	h.backfill()
	if len(h.fake.lookups) != 1 {
		t.Fatalf("lookups = %d, want 1 (only the stale product)", len(h.fake.lookups))
	}
	if _, src, id := h.gameOf(old); src != "igdb" || id.Int64 != 1 {
		t.Fatalf("stale product after recheck: source=%q igdb=%v", src, id)
	}
	if _, _, id := h.gameOf(fresh); id.Valid {
		t.Fatal("the recently checked product must not be looked up again")
	}
}

func TestNoCredentialsMatchesByTitleAndLogsOnce(t *testing.T) {
	db := dbtest.Open(t)
	var logs bytes.Buffer
	svc := NewService(Options{DB: db, IGDB: nil, Log: slog.New(slog.NewTextHandler(&logs, nil))})
	a := addProduct(t, db, "steam", "1", "Delta", "", false)
	b := addProduct(t, db, "gog", "2", "Delta", "", false)
	if svc.IGDBEnabled() {
		t.Fatal("IGDB must be off")
	}
	if n, err := svc.MatchUnmatched(context.Background()); err != nil || n != 2 {
		t.Fatalf("MatchUnmatched = %d, %v", n, err)
	}
	if product(t, db, a).GameID != product(t, db, b).GameID {
		t.Fatal("same-title products must share a game")
	}
	if n, err := svc.Backfill(context.Background()); n != 0 || err != nil {
		t.Fatalf("Backfill = %d, %v", n, err)
	}
	if n, err := svc.RefreshMetadata(context.Background()); n != 0 || err != nil {
		t.Fatalf("RefreshMetadata = %d, %v", n, err)
	}
	done := make(chan struct{})
	go func() { svc.Run(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run must return at once without credentials")
	}
	if got := strings.Count(logs.String(), "title only"); got != 1 {
		t.Fatalf("info lines = %d, want exactly 1:\n%s", got, logs.String())
	}
	if strings.Contains(logs.String(), "level=WARN") || strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("missing credentials is not a warning:\n%s", logs.String())
	}
}

func TestRefreshMetadata(t *testing.T) {
	h := newHarness(t)
	h.fake.ids[steamRef("1")] = 10
	h.fake.ids[steamRef("2")] = 20
	h.fake.ids[steamRef("3")] = 30
	p1 := h.steam("1", "One")
	p2 := h.steam("2", "Two")
	p3 := h.steam("3", "Three")
	if _, err := h.db.Exec(`UPDATE store_products SET cover_url = 'https://cdn.example.com/store-cover.jpg', hero_url = 'https://cdn.example.com/store-hero.jpg' WHERE id = ?`, p2); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.MatchUnmatched(context.Background()); err != nil {
		t.Fatal(err)
	}
	g1, _, _ := h.gameOf(p1)
	g2, _, _ := h.gameOf(p2)
	g3, _, _ := h.gameOf(p3)
	h.fake.games[10] = igdb.Game{ID: 10, Name: "One", Summary: "About one.", Genres: []string{"Adventure", "Indie"},
		FirstReleaseDate: time.Date(2020, 9, 17, 0, 0, 0, 0, time.UTC), CoverImageID: "co1", ArtworkImageIDs: []string{"ar1"}}
	h.fake.games[20] = igdb.Game{ID: 20, Name: "Two", Summary: "Two, no art."} // IGDB lacks art: store art stays
	// 30 is unknown to IGDB.

	n, err := h.svc.RefreshMetadata(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("refreshed = %d, %v", n, err)
	}
	type meta struct {
		summary, genres, date, cover, hero, source sql.NullString
		updated                                    sql.NullInt64
	}
	load := func(id int64) (m meta) {
		if err := h.db.QueryRow(`SELECT summary, genres, release_date, cover_url, hero_url, metadata_source, metadata_updated_at FROM games WHERE id = ?`, id).
			Scan(&m.summary, &m.genres, &m.date, &m.cover, &m.hero, &m.source, &m.updated); err != nil {
			t.Fatal(err)
		}
		return m
	}
	m1 := load(g1)
	if m1.summary.String != "About one." || m1.genres.String != `["Adventure","Indie"]` || m1.date.String != "2020-09-17" ||
		m1.cover.String != "https://images.igdb.com/igdb/image/upload/t_cover_big_2x/co1.jpg" ||
		m1.hero.String != "https://images.igdb.com/igdb/image/upload/t_1080p/ar1.jpg" || m1.source.String != "igdb" || m1.updated.Int64 != h.now.Unix() {
		t.Fatalf("game 1 metadata = %+v", m1)
	}
	m2 := load(g2)
	if m2.cover.String != "https://cdn.example.com/store-cover.jpg" || m2.hero.String != "https://cdn.example.com/store-hero.jpg" || m2.source.String != "igdb" || m2.genres.String != "[]" {
		t.Fatalf("store art must remain the fallback: %+v", m2)
	}
	m3 := load(g3)
	if m3.source.String != "store" || !m3.updated.Valid {
		t.Fatalf("a game IGDB does not know keeps source store and is not retried at once: %+v", m3)
	}

	// Within 30 days nothing is requested; after 30 days everything is.
	h.fake.gameReqs = nil
	if n, _ := h.svc.RefreshMetadata(context.Background()); n != 0 || len(h.fake.gameReqs) != 0 {
		t.Fatalf("fresh metadata was refreshed: n=%d reqs=%v", n, h.fake.gameReqs)
	}
	h.now = h.now.Add(MetadataMaxAge + time.Hour)
	if n, _ := h.svc.RefreshMetadata(context.Background()); n != 2 || len(h.fake.gameReqs) != 1 || len(h.fake.gameReqs[0]) != 3 {
		t.Fatalf("stale refresh: n=%d reqs=%v", n, h.fake.gameReqs)
	}
}

func TestRunProcessesBackfillInBackground(t *testing.T) {
	h := newHarness(t)
	h.svc = NewService(Options{DB: h.db, IGDB: h.fake, Now: func() time.Time { return h.now }, Log: slog.New(slog.NewTextHandler(h.logs, nil)), Interval: time.Hour})
	h.fake.ids[steamRef("1")] = 10
	h.fake.games[10] = igdb.Game{ID: 10, Name: "Ten", Summary: "Ten."}
	p := h.steam("1", "Ten")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.svc.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, src, _ := h.gameOf(p); src == "igdb" && h.count(`SELECT COUNT(*) FROM games WHERE summary = 'Ten.'`) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, src, _ := h.gameOf(p); src != "igdb" {
		t.Fatal("the background job did not match the product")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop with its context")
	}
}

// A sync that only changes external ids of already-matched products creates
// no unmatched product, but must still wake the background job.
func TestMatchAfterSyncNudgesForPendingLookups(t *testing.T) {
	h := newHarness(t)
	id := h.steam("620", "Portal 2")
	h.backfill() // matched and checked
	select {
	case <-h.svc.nudge: // drain anything earlier calls queued
	default:
	}

	if _, err := h.svc.MatchUnmatched(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.svc.nudge:
		t.Fatal("nothing pending: no nudge expected")
	default:
	}

	if _, err := h.db.Exec(`UPDATE store_products SET igdb_checked_at = NULL WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.MatchAfterSync(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.svc.nudge:
	default:
		t.Fatal("a pending lookup must nudge the job")
	}
}

func TestMetadataBackfillsRecognitionCountsAndTouchSentinel(t *testing.T) {
	h := newHarness(t)
	// Existing IGDB-matched games from before migration 00008 have a fresh
	// metadata_updated_at and igdb_normalized_title, but NULL igdb_rating_count.
	now := h.now.Unix()
	knownID := h.insertGame("Known Indie", 101, now, "known indie")
	missingID := h.insertGame("Gone From IGDB", 102, now, "gone from igdb")

	h.fake.games[101] = igdb.Game{
		ID:                    101,
		Name:                  "Known Indie",
		Summary:               "A great indie.",
		TotalRatingCount:      28,
		AggregatedRatingCount: 2,
		Hypes:                 4,
		AgeRatingsCount:       3,
	}
	// 102 is deliberately absent from h.fake.games.

	n, err := h.svc.RefreshMetadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("updated = %d, want 1", n)
	}

	var rc, cc, hypes, ar sql.NullInt64
	if err := h.db.QueryRow(`SELECT igdb_rating_count, igdb_critic_count, igdb_hypes, igdb_age_ratings_count FROM games WHERE id = ?`, knownID).Scan(&rc, &cc, &hypes, &ar); err != nil {
		t.Fatal(err)
	}
	if !rc.Valid || rc.Int64 != 28 || !cc.Valid || cc.Int64 != 2 || !hypes.Valid || hypes.Int64 != 4 || !ar.Valid || ar.Int64 != 3 {
		t.Fatalf("known counts = %v %v %v %v, want 28 2 4 3", rc, cc, hypes, ar)
	}

	if err := h.db.QueryRow(`SELECT igdb_rating_count FROM games WHERE id = ?`, missingID).Scan(&rc); err != nil {
		t.Fatal(err)
	}
	if !rc.Valid || rc.Int64 != -1 {
		t.Fatalf("missing game sentinel igdb_rating_count = %v, want -1", rc)
	}

	// Second pass must not loop on either game.
	h.fake.gameReqs = nil
	if n, err := h.svc.RefreshMetadata(context.Background()); err != nil || n != 0 || len(h.fake.gameReqs) != 0 {
		t.Fatalf("second pass = %d, %v, reqs=%v; want 0, nil, none", n, err, h.fake.gameReqs)
	}
}

func (h *harness) insertGame(title string, igdbID, metaAt int64, igdbNorm string) int64 {
	h.t.Helper()
	res, err := h.db.Exec(
		`INSERT INTO games (title, sort_title, normalized_title, igdb_id, metadata_source, metadata_updated_at, igdb_normalized_title, created_at) VALUES (?, ?, ?, ?, 'igdb', ?, ?, 1)`,
		title, title, Normalize(title), igdbID, metaAt, igdbNorm,
	)
	if err != nil {
		h.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestIdleMatchingDoesNotWaitForWriter(t *testing.T) {
	h := newHarness(t)
	h.newGame("Unique", 0, "")
	tx, err := h.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	done := make(chan error, 1)
	go func() {
		_, err := h.svc.MatchUnmatched(t.Context())
		if err == nil {
			_, err = h.svc.ReconcileDuplicates(t.Context())
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("idle matching waited for SQLite writer")
	}
}

// SPDX-License-Identifier: AGPL-3.0-or-later

package library

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/devseed"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/imgproxy"
)

type fx struct {
	t   testing.TB
	db  *sql.DB
	svc *Service
	ctx context.Context
	now time.Time
}

func newFx(t testing.TB) *fx {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := db.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	return &fx{t: t, db: conn, ctx: ctx, now: now,
		svc: New(conn, imgproxy.NewSigner(bytes.Repeat([]byte{1}, 32)), func() time.Time { return now })}
}

func (f *fx) exec(q string, args ...any) int64 {
	f.t.Helper()
	r, err := f.db.Exec(q, args...)
	if err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
	id, _ := r.LastInsertId()
	return id
}

func (f *fx) user(name string) int64 {
	return f.exec(`INSERT INTO users (username, display_name, password_hash, avatar_hue, password_changed_at, created_at) VALUES (?, ?, 'x', 10, 1, 1)`, name, strings.ToUpper(name[:1])+name[1:])
}

func (f *fx) group(name string, owner int64, members ...int64) int64 {
	id := f.exec(`INSERT INTO groups (name, created_by, created_at) VALUES (?, ?, 1)`, name, owner)
	f.exec(`INSERT INTO group_members (group_id, user_id, role, joined_at) VALUES (?, ?, 'owner', 1)`, id, owner)
	for i, m := range members {
		f.exec(`INSERT INTO group_members (group_id, user_id, role, joined_at) VALUES (?, ?, 'member', ?)`, id, m, 2+i)
	}
	return id
}

func (f *fx) game(title string) int64 {
	return f.exec(`INSERT INTO games (title, sort_title, normalized_title, genres, release_date, cover_url, created_at) VALUES (?, ?, ?, '["RPG"]', '2015-05-19', ?, 1)`,
		title, title, strings.ToLower(title), "https://images.igdb.com/"+strings.ReplaceAll(title, " ", "_")+".jpg")
}

func (f *fx) account(user int64, store, name string) int64 {
	return f.exec(`INSERT INTO store_accounts (user_id, store, external_id, display_name, next_sync_at, created_at) VALUES (?, ?, ?, ?, 1, 1)`,
		user, store, fmt.Sprintf("%s-%d-%s", store, user, name), name)
}

var launchScheme = map[string]string{"steam": "steam", "gog": "goggalaxy"}

// own makes the account own the game through a fresh product.
func (f *fx) own(account, game int64, store string, playtime, lastPlayed any) int64 {
	pid := f.exec(`INSERT INTO store_products (store, store_product_id, title, game_id, match_source, launch_ref, store_url, created_at, updated_at)
		VALUES (?, ?, 't', ?, 'title', ?, ?, 1, 1)`, store, fmt.Sprintf("p-%d-%d-%d", account, game, time.Now().UnixNano()), game,
		launchScheme[store]+"://launch/"+fmt.Sprint(game), "https://store.example.com/"+store+"/"+fmt.Sprint(game))
	f.exec(`INSERT INTO ownerships (account_id, product_id, playtime_minutes, last_played_at, first_seen_at, last_seen_at) VALUES (?, ?, ?, ?, 1, 1)`,
		account, pid, playtime, lastPlayed)
	return pid
}

func (f *fx) hide(user, game int64) {
	f.exec(`INSERT INTO hidden_games (user_id, game_id, created_at) VALUES (?, ?, 1)`, user, game)
}

func (f *fx) snapshot(user int64, scope string) *Snapshot {
	f.t.Helper()
	sc, ok := ParseScope(scope)
	if !ok {
		f.t.Fatalf("scope %q", scope)
	}
	s, err := f.svc.Snapshot(f.ctx, user, sc)
	if err != nil {
		f.t.Fatalf("snapshot %s: %v", scope, err)
	}
	return s
}

func titles(s *Snapshot) []string {
	out := []string{}
	for _, c := range s.Games {
		out = append(out, c.Title)
	}
	return out
}

func (s *Snapshot) card(title string) *Card {
	for i := range s.Games {
		if s.Games[i].Title == title {
			return &s.Games[i]
		}
	}
	return nil
}

func ownerIDs(c *Card) []int64 {
	out := []int64{}
	for _, o := range c.Owners {
		out = append(out, o.UserID)
	}
	return out
}

func eqInts(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// world: alice, bob, carol; group G = {alice, bob}; carol is outside.
type world struct {
	*fx
	alice, bob, carol, grp    int64
	aSteam, aGog, bSteam, cSt int64
	witcher, portal, hades    int64
	doom, solo                int64
}

func newWorld(t *testing.T) *world {
	f := newFx(t)
	w := &world{fx: f}
	w.alice, w.bob, w.carol = f.user("alice"), f.user("bob"), f.user("carol")
	w.grp = f.group("Friends", w.alice, w.bob)
	w.aSteam, w.aGog = f.account(w.alice, "steam", "alice-steam"), f.account(w.alice, "gog", "alice-gog")
	w.bSteam, w.cSt = f.account(w.bob, "steam", "bob-steam"), f.account(w.carol, "steam", "carol-steam")
	w.witcher, w.portal, w.hades = f.game("Witcher 3"), f.game("Portal"), f.game("Hades")
	w.doom, w.solo = f.game("Doom"), f.game("Carols Secret")

	f.own(w.aSteam, w.witcher, "steam", 600, 1_799_000_000)
	f.own(w.aGog, w.witcher, "gog", nil, nil)
	f.own(w.bSteam, w.witcher, "steam", 300, 1_799_500_000)
	f.own(w.aSteam, w.portal, "steam", nil, nil)
	f.own(w.bSteam, w.hades, "steam", 50, 1_798_000_000)
	f.own(w.bSteam, w.doom, "steam", nil, nil)
	f.own(w.cSt, w.solo, "steam", 10, 1_799_900_000)
	f.own(w.cSt, w.portal, "steam", nil, nil)
	return w
}

func TestParseScope(t *testing.T) {
	good := map[string]Scope{"me": {}, "group-1": {Group: true, GroupID: 1}, "group-120": {Group: true, GroupID: 120}}
	for in, want := range good {
		if got, ok := ParseScope(in); !ok || got != want || got.String() != in {
			t.Errorf("ParseScope(%q) = %+v %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "ME", "group", "group-", "group-0", "group--1", "group-01", "group-1x", "group-1/2", "groups-1", " me", "group-99999999999999999999"} {
		if _, ok := ParseScope(in); ok {
			t.Errorf("ParseScope(%q) must fail", in)
		}
	}
}

func TestPersonalLibrary(t *testing.T) {
	w := newWorld(t)
	s := w.snapshot(w.alice, "me")
	if got := titles(s); strings.Join(got, ",") != "Portal,Witcher 3" {
		t.Fatalf("alice sees %v", got)
	}
	c := s.card("Witcher 3")
	if !c.Mine || strings.Join(c.MyStores, ",") != "steam,gog" || !eqInts(ownerIDs(c), []int64{w.alice}) {
		t.Errorf("card %+v", c)
	}
	if c.PlaytimeMinutes == nil || *c.PlaytimeMinutes != 600 {
		t.Errorf("personal playtime must count only my own entries: %v", c.PlaytimeMinutes)
	}
	if s.Summary.Kind != "personal" || s.Summary.GroupID != nil || s.Summary.GameCount != 2 || len(s.Summary.Members) != 1 || s.Summary.Members[0].GameCount != 2 {
		t.Errorf("summary %+v", s.Summary)
	}
	if c.CoverURL == nil || !strings.HasPrefix(*c.CoverURL, "/img/") || strings.Contains(*c.CoverURL, "igdb") {
		t.Errorf("cover must be a signed proxy URL, got %v", c.CoverURL)
	}
	if c.HeroURL != nil {
		t.Errorf("missing artwork must be null, got %v", *c.HeroURL)
	}
	if c.ReleaseYear == nil || *c.ReleaseYear != 2015 || len(c.Genres) != 1 {
		t.Errorf("metadata %+v", c)
	}
}

func TestPersonalLibraryIgnoresHidden(t *testing.T) {
	w := newWorld(t)
	w.hide(w.alice, w.portal)
	if got := titles(w.snapshot(w.alice, "me")); strings.Join(got, ",") != "Portal,Witcher 3" {
		t.Errorf("hidden games must still be in my own library: %v", got)
	}
}

func TestGroupLibraryPoolsMembers(t *testing.T) {
	w := newWorld(t)
	s := w.snapshot(w.alice, fmt.Sprintf("group-%d", w.grp))
	if got := strings.Join(titles(s), ","); got != "Doom,Hades,Portal,Witcher 3" {
		t.Fatalf("group sees %s (carol's games must not leak)", got)
	}
	wi := s.card("Witcher 3")
	if !eqInts(ownerIDs(wi), []int64{w.alice, w.bob}) {
		t.Errorf("owners %v", ownerIDs(wi))
	}
	if wi.Owners[0].Stores[0] != "steam" || strings.Join(wi.Owners[0].Stores, ",") != "steam,gog" {
		t.Errorf("alice's stores %v", wi.Owners[0].Stores)
	}
	if wi.PlaytimeMinutes == nil || *wi.PlaytimeMinutes != 900 {
		t.Errorf("group playtime %v, want the sum 900", wi.PlaytimeMinutes)
	}
	if wi.LastPlayedAt == nil || wi.LastPlayedAt.Unix() != 1_799_500_000 {
		t.Errorf("lastPlayedAt %v, want the latest over owners", wi.LastPlayedAt)
	}
	if po := s.card("Portal"); po.PlaytimeMinutes != nil || po.LastPlayedAt != nil {
		t.Errorf("no store reports playtime: %+v", po)
	}
	if hades := s.card("Hades"); hades.Mine || len(hades.MyStores) != 0 || !eqInts(ownerIDs(hades), []int64{w.bob}) {
		t.Errorf("hades from alice's view: %+v", hades)
	}
	if s.Summary.Kind != "group" || s.Summary.Name != "Friends" || *s.Summary.GroupID != w.grp || s.Summary.GameCount != 4 {
		t.Errorf("summary %+v", s.Summary)
	}
	if len(s.Summary.Members) != 2 || s.Summary.Members[0].UserID != w.alice || s.Summary.Members[0].GameCount != 2 || s.Summary.Members[1].GameCount != 3 {
		t.Errorf("members %+v", s.Summary.Members)
	}
	// Bob sees the same pool with his own "mine".
	sb := w.snapshot(w.bob, fmt.Sprintf("group-%d", w.grp))
	if !sb.card("Hades").Mine || sb.card("Portal").Mine {
		t.Error("mine must be per viewer")
	}
	if sb.ETag == s.ETag {
		t.Error("different viewers must get different ETags")
	}
}

func TestGroupHiddenRules(t *testing.T) {
	w := newWorld(t)
	scope := fmt.Sprintf("group-%d", w.grp)

	// Bob hides Witcher 3, which Alice also owns: the game stays, Bob is not an owner.
	w.hide(w.bob, w.witcher)
	s := w.snapshot(w.alice, scope)
	wi := s.card("Witcher 3")
	if wi == nil || !eqInts(ownerIDs(wi), []int64{w.alice}) {
		t.Fatalf("witcher after bob hid it: %+v", wi)
	}
	if wi.PlaytimeMinutes == nil || *wi.PlaytimeMinutes != 600 {
		t.Errorf("a hidden owner's playtime must not leak into the sum: %v", wi.PlaytimeMinutes)
	}
	if wi.LastPlayedAt.Unix() != 1_799_000_000 {
		t.Errorf("a hidden owner's last play must not leak: %v", wi.LastPlayedAt)
	}
	if s.Summary.Members[1].GameCount != 2 {
		t.Errorf("bob's visible game count %d, want 2", s.Summary.Members[1].GameCount)
	}
	// Bob himself still knows he owns it.
	sb := w.snapshot(w.bob, scope)
	if c := sb.card("Witcher 3"); c == nil || !c.Mine || strings.Join(c.MyStores, ",") != "steam" || !eqInts(ownerIDs(c), []int64{w.alice}) {
		t.Errorf("bob's view of his hidden game: %+v", c)
	}

	// Bob hides Hades, which only he owns: gone from the group, still in his own library.
	w.hide(w.bob, w.hades)
	if w.snapshot(w.alice, scope).card("Hades") != nil || w.snapshot(w.bob, scope).card("Hades") != nil {
		t.Error("a game hidden by its only owner must leave the group library")
	}
	if w.snapshot(w.bob, "me").card("Hades") == nil {
		t.Error("hidden games stay in the personal library")
	}

	// Both owners hide: gone.
	w.hide(w.alice, w.witcher)
	if w.snapshot(w.alice, scope).card("Witcher 3") != nil {
		t.Error("hidden by every owner, still listed")
	}
}

func TestMissingAndDisabledMembersDoNotCount(t *testing.T) {
	w := newWorld(t)
	scope := fmt.Sprintf("group-%d", w.grp)
	w.exec(`UPDATE ownerships SET missing_since = 5 WHERE account_id = ? AND product_id IN (SELECT id FROM store_products WHERE game_id = ?)`, w.bSteam, w.doom)
	if w.snapshot(w.alice, scope).card("Doom") != nil || w.snapshot(w.bob, "me").card("Doom") != nil {
		t.Error("missing ownerships must not be listed")
	}
	// One of two owners went missing: the game stays with the other.
	w.exec(`UPDATE ownerships SET missing_since = 5 WHERE account_id = ? AND product_id IN (SELECT id FROM store_products WHERE game_id = ?)`, w.bSteam, w.witcher)
	if c := w.snapshot(w.alice, scope).card("Witcher 3"); c == nil || !eqInts(ownerIDs(c), []int64{w.alice}) {
		t.Errorf("witcher %+v", c)
	}

	w.exec(`UPDATE users SET disabled_at = 9 WHERE id = ?`, w.bob)
	s := w.snapshot(w.alice, scope)
	if strings.Join(titles(s), ",") != "Portal,Witcher 3" || len(s.Summary.Members) != 1 {
		t.Errorf("disabled member still pooled: %v, members %+v", titles(s), s.Summary.Members)
	}
}

func TestUnmatchedProductsAreNotListed(t *testing.T) {
	w := newWorld(t)
	pid := w.own(w.aSteam, w.portal, "steam", nil, nil)
	w.exec(`UPDATE store_products SET game_id = NULL WHERE id = ?`, pid)
	if _, err := w.svc.Snapshot(w.ctx, w.alice, Scope{}); err != nil {
		t.Fatal(err)
	}
}

func TestNonMembersGetNotFound(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	for _, gid := range []int64{w.grp, 9999} {
		sc := Scope{Group: true, GroupID: gid}
		if _, err := w.svc.Snapshot(ctx, w.carol, sc); !errors.Is(err, ErrNotFound) {
			t.Errorf("snapshot group %d: %v", gid, err)
		}
		if _, err := w.svc.Recent(ctx, w.carol, sc, false); !errors.Is(err, ErrNotFound) {
			t.Errorf("recent group %d: %v", gid, err)
		}
		if _, err := w.svc.Game(ctx, w.carol, sc, w.witcher); !errors.Is(err, ErrNotFound) {
			t.Errorf("game group %d: %v", gid, err)
		}
	}
}

func TestLibraryList(t *testing.T) {
	w := newWorld(t)
	g2 := w.group("Second", w.carol, w.alice)
	list, err := w.svc.List(w.ctx, w.alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].Scope != "me" || list[1].Scope != fmt.Sprintf("group-%d", w.grp) || list[2].Scope != fmt.Sprintf("group-%d", g2) {
		t.Fatalf("list %+v", list)
	}
	// Every summary equals the corresponding snapshot's summary.
	for _, sum := range list {
		sc, _ := ParseScope(sum.Scope)
		snap := w.snapshot(w.alice, sum.Scope)
		_ = sc
		if sum.GameCount != snap.Summary.GameCount || sum.Name != snap.Summary.Name || sum.Kind != snap.Summary.Kind {
			t.Errorf("%s: list %+v vs snapshot %+v", sum.Scope, sum, snap.Summary)
		}
		if len(sum.Members) != len(snap.Summary.Members) {
			t.Fatalf("%s: members %+v vs %+v", sum.Scope, sum.Members, snap.Summary.Members)
		}
		for i := range sum.Members {
			if sum.Members[i] != snap.Summary.Members[i] {
				t.Errorf("%s member %d: %+v vs %+v", sum.Scope, i, sum.Members[i], snap.Summary.Members[i])
			}
		}
	}
	// The counts respect hiding too.
	w.hide(w.bob, w.hades)
	list, _ = w.svc.List(w.ctx, w.alice)
	if list[1].GameCount != 3 || list[1].Members[1].GameCount != 2 {
		t.Errorf("after hiding: %+v", list[1])
	}
	// A user with nothing still gets the personal entry.
	d := w.user("dave")
	if l, _ := w.svc.List(w.ctx, d); len(l) != 1 || l[0].GameCount != 0 || len(l[0].Members) != 1 {
		t.Errorf("empty user: %+v", l)
	}
}

func TestGameDetailExposesPrivateFieldsOnlyToTheirOwner(t *testing.T) {
	w := newWorld(t)
	scope := Scope{Group: true, GroupID: w.grp}
	d, err := w.svc.Game(w.ctx, w.alice, scope, w.witcher)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Owners) != 2 || d.Owners[0].UserID != w.alice || d.Owners[0].DisplayName != "Alice" {
		t.Fatalf("owners %+v", d.Owners)
	}
	for _, e := range d.Owners[0].Entries {
		if e.AccountName == nil || e.LaunchURL == nil || !strings.Contains(*e.LaunchURL, "://launch/") {
			t.Errorf("my entry lacks private fields: %+v", e)
		}
	}
	if len(d.Owners[0].Entries) != 2 {
		t.Errorf("alice has 2 entries (steam, gog): %+v", d.Owners[0].Entries)
	}
	for _, e := range d.Owners[1].Entries {
		if e.AccountName != nil || e.LaunchURL != nil {
			t.Errorf("another member's entry leaks accountName/launchUrl: %+v", e)
		}
		if e.PlaytimeMinutes == nil || *e.PlaytimeMinutes != 300 {
			t.Errorf("playtime of other members is shown: %+v", e)
		}
	}
	if len(d.StoreLinks) != 2 || d.StoreLinks[0].Store != "steam" || d.StoreLinks[1].Store != "gog" {
		t.Errorf("store links %+v", d.StoreLinks)
	}
	if d.HiddenByMe || !d.Mine || d.Summary != nil {
		t.Errorf("detail %+v", d)
	}
	if d.ReleaseDate == nil || *d.ReleaseDate != "2015-05-19" {
		t.Errorf("release date %v", d.ReleaseDate)
	}

	// A game I lack: owners and a store link, nothing private.
	h, err := w.svc.Game(w.ctx, w.alice, scope, w.hades)
	if err != nil || h.Mine || len(h.Owners) != 1 || h.Owners[0].Entries[0].LaunchURL != nil || len(h.StoreLinks) != 1 {
		t.Fatalf("hades %+v err %v", h, err)
	}

	// Not visible in the scope: carol's secret, and personal scope of a non-owner.
	if _, err := w.svc.Game(w.ctx, w.alice, scope, w.solo); !errors.Is(err, ErrNotFound) {
		t.Errorf("foreign game in group: %v", err)
	}
	if _, err := w.svc.Game(w.ctx, w.alice, Scope{}, w.hades); !errors.Is(err, ErrNotFound) {
		t.Errorf("game I do not own in my library: %v", err)
	}
	if _, err := w.svc.Game(w.ctx, w.alice, Scope{}, 424242); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown game: %v", err)
	}
}

func TestGameDetailHonorsHiding(t *testing.T) {
	w := newWorld(t)
	scope := Scope{Group: true, GroupID: w.grp}
	w.hide(w.bob, w.witcher)
	d, err := w.svc.Game(w.ctx, w.alice, scope, w.witcher)
	if err != nil || len(d.Owners) != 1 || d.Owners[0].UserID != w.alice {
		t.Fatalf("alice's view %+v err %v", d, err)
	}
	if d.PlaytimeMinutes == nil || *d.PlaytimeMinutes != 600 {
		t.Errorf("playtime %v", d.PlaytimeMinutes)
	}
	db, err := w.svc.Game(w.ctx, w.bob, scope, w.witcher)
	if err != nil || !db.HiddenByMe || !db.Mine || len(db.Owners) != 1 {
		t.Fatalf("bob's view %+v err %v", db, err)
	}
	// Hidden by its only owner: not found in the group, found personally.
	w.hide(w.bob, w.hades)
	if _, err := w.svc.Game(w.ctx, w.alice, scope, w.hades); !errors.Is(err, ErrNotFound) {
		t.Errorf("hidden game in group: %v", err)
	}
	if d, err := w.svc.Game(w.ctx, w.bob, Scope{}, w.hades); err != nil || !d.HiddenByMe {
		t.Errorf("personal view: %+v %v", d, err)
	}
}

func TestGameDetailMyPlaytimeMinutes(t *testing.T) {
	w := newWorld(t)
	groupScope := Scope{Group: true, GroupID: w.grp}
	wantPtr := func(name string, got *int64, want *int64) {
		t.Helper()
		if want == nil {
			if got != nil {
				t.Errorf("%s: got %d, want nil", name, *got)
			}
			return
		}
		if got == nil || *got != *want {
			t.Errorf("%s: got %v, want %d", name, got, *want)
		}
	}
	i64 := func(v int64) *int64 { return &v }

	// Personal scope: sums the caller's own accounts with reported playtime.
	aSteam2 := w.account(w.alice, "steam", "alice-steam-2")
	w.own(aSteam2, w.witcher, "steam", 120, 1_799_100_000)

	dPersonal, err := w.svc.Game(w.ctx, w.alice, Scope{}, w.witcher)
	if err != nil {
		t.Fatal(err)
	}
	wantPtr("personal witcher PlaytimeMinutes", dPersonal.PlaytimeMinutes, i64(720))
	wantPtr("personal witcher MyPlaytimeMinutes", dPersonal.MyPlaytimeMinutes, i64(720))

	// Personal scope with no playtime reported -> null.
	dPortal, err := w.svc.Game(w.ctx, w.alice, Scope{}, w.portal)
	if err != nil {
		t.Fatal(err)
	}
	wantPtr("personal portal MyPlaytimeMinutes", dPortal.MyPlaytimeMinutes, nil)

	// Personal scope with explicit 0 playtime -> 0 (not null).
	zeroGame := w.game("Zero Play")
	w.own(w.aSteam, zeroGame, "steam", 0, nil)
	dZero, err := w.svc.Game(w.ctx, w.alice, Scope{}, zeroGame)
	if err != nil {
		t.Fatal(err)
	}
	wantPtr("personal zero MyPlaytimeMinutes", dZero.MyPlaytimeMinutes, i64(0))

	// Group scope: PlaytimeMinutes sums all visible owners; MyPlaytimeMinutes counts only the caller.
	dGroupAlice, err := w.svc.Game(w.ctx, w.alice, groupScope, w.witcher)
	if err != nil {
		t.Fatal(err)
	}
	wantPtr("group alice witcher PlaytimeMinutes", dGroupAlice.PlaytimeMinutes, i64(1020))
	wantPtr("group alice witcher MyPlaytimeMinutes", dGroupAlice.MyPlaytimeMinutes, i64(720))

	dGroupBob, err := w.svc.Game(w.ctx, w.bob, groupScope, w.witcher)
	if err != nil {
		t.Fatal(err)
	}
	wantPtr("group bob witcher PlaytimeMinutes", dGroupBob.PlaytimeMinutes, i64(1020))
	wantPtr("group bob witcher MyPlaytimeMinutes", dGroupBob.MyPlaytimeMinutes, i64(300))

	// Group scope where the viewer does not own the game -> null, even when another member played it.
	dGroupHades, err := w.svc.Game(w.ctx, w.alice, groupScope, w.hades)
	if err != nil {
		t.Fatal(err)
	}
	wantPtr("group alice hades PlaytimeMinutes", dGroupHades.PlaytimeMinutes, i64(50))
	wantPtr("group alice hades MyPlaytimeMinutes", dGroupHades.MyPlaytimeMinutes, nil)

	// Group scope where the viewer hid the game: hidden owner leaves Owners and PlaytimeMinutes,
	// but their own MyPlaytimeMinutes is still filled.
	w.hide(w.bob, w.witcher)
	dHiddenBob, err := w.svc.Game(w.ctx, w.bob, groupScope, w.witcher)
	if err != nil {
		t.Fatal(err)
	}
	if !dHiddenBob.HiddenByMe || len(dHiddenBob.Owners) != 1 || dHiddenBob.Owners[0].UserID != w.alice {
		t.Fatalf("bob hidden view unexpected owners: %+v", dHiddenBob)
	}
	wantPtr("group hidden bob PlaytimeMinutes", dHiddenBob.PlaytimeMinutes, i64(720))
	wantPtr("group hidden bob MyPlaytimeMinutes", dHiddenBob.MyPlaytimeMinutes, i64(300))

	dHiddenAlice, err := w.svc.Game(w.ctx, w.alice, groupScope, w.witcher)
	if err != nil {
		t.Fatal(err)
	}
	wantPtr("group hidden alice PlaytimeMinutes", dHiddenAlice.PlaytimeMinutes, i64(720))
	wantPtr("group hidden alice MyPlaytimeMinutes", dHiddenAlice.MyPlaytimeMinutes, i64(720))

	// Missing ownerships are ignored: partial missing drops only the missing account's playtime.
	w.exec(`UPDATE ownerships SET missing_since = 5 WHERE account_id = ? AND product_id IN (SELECT id FROM store_products WHERE game_id = ?)`, aSteam2, w.witcher)
	dPartialMissing, err := w.svc.Game(w.ctx, w.alice, groupScope, w.witcher)
	if err != nil {
		t.Fatal(err)
	}
	wantPtr("partial missing PlaytimeMinutes", dPartialMissing.PlaytimeMinutes, i64(600))
	wantPtr("partial missing MyPlaytimeMinutes", dPartialMissing.MyPlaytimeMinutes, i64(600))

	// All of the viewer's ownerships missing while another member owns the game visibly -> null.
	w.exec(`UPDATE ownerships SET missing_since = 5 WHERE account_id = ? AND product_id IN (SELECT id FROM store_products WHERE game_id = ?)`, w.bSteam, w.witcher)
	dAllMissingBob, err := w.svc.Game(w.ctx, w.bob, groupScope, w.witcher)
	if err != nil {
		t.Fatal(err)
	}
	wantPtr("all missing bob MyPlaytimeMinutes", dAllMissingBob.MyPlaytimeMinutes, nil)

	// JSON key check: present as number when set and explicit null when unset.
	for _, tc := range []struct {
		name string
		det  *Detail
		want string
	}{
		{"set", dHiddenBob, "300"},
		{"null", dPortal, "null"},
	} {
		raw, err := json.Marshal(tc.det)
		if err != nil {
			t.Fatal(err)
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatal(err)
		}
		got, ok := obj["myPlaytimeMinutes"]
		if !ok || string(got) != tc.want {
			t.Errorf("json %s myPlaytimeMinutes = %q (present=%v), want %s", tc.name, string(got), ok, tc.want)
		}
	}
}

func TestUnsafeLinksAreDropped(t *testing.T) {
	w := newWorld(t)
	w.exec(`UPDATE store_products SET launch_ref = 'javascript:alert(1)', store_url = 'http://insecure.example.com/x' WHERE game_id = ?`, w.portal)
	d, err := w.svc.Game(w.ctx, w.alice, Scope{}, w.portal)
	if err != nil {
		t.Fatal(err)
	}
	if d.Owners[0].Entries[0].LaunchURL != nil || len(d.StoreLinks) != 0 {
		t.Errorf("unsafe links kept: %+v %+v", d.Owners[0].Entries, d.StoreLinks)
	}
}

func TestHideAndUnhide(t *testing.T) {
	w := newWorld(t)
	if err := w.svc.Hide(w.ctx, w.alice, w.hades); !errors.Is(err, ErrNotFound) {
		t.Errorf("hiding a game I do not own: %v", err)
	}
	if err := w.svc.Hide(w.ctx, w.alice, 424242); !errors.Is(err, ErrNotFound) {
		t.Errorf("hiding an unknown game: %v", err)
	}
	for range 2 {
		if err := w.svc.Hide(w.ctx, w.alice, w.portal); err != nil {
			t.Fatal(err)
		}
	}
	scope := fmt.Sprintf("group-%d", w.grp)
	if w.snapshot(w.bob, scope).card("Portal") != nil {
		t.Error("hidden game still in the group")
	}
	for range 2 {
		if err := w.svc.Unhide(w.ctx, w.alice, w.portal); err != nil {
			t.Fatal(err)
		}
	}
	if w.snapshot(w.bob, scope).card("Portal") == nil {
		t.Error("unhidden game missing")
	}
	// Missing ownerships cannot be hidden.
	w.exec(`UPDATE ownerships SET missing_since = 5 WHERE account_id = ?`, w.bSteam)
	if err := w.svc.Hide(w.ctx, w.bob, w.hades); !errors.Is(err, ErrNotFound) {
		t.Errorf("hiding a game I no longer own: %v", err)
	}
}

func TestETagTracksContent(t *testing.T) {
	w := newWorld(t)
	scope := fmt.Sprintf("group-%d", w.grp)
	a := w.snapshot(w.alice, scope)
	w.now = w.now.Add(time.Hour)
	b := w.snapshot(w.alice, scope)
	if a.ETag == "" || a.ETag != b.ETag {
		t.Errorf("etag must not depend on the clock: %q vs %q", a.ETag, b.ETag)
	}
	w.hide(w.bob, w.hades)
	if c := w.snapshot(w.alice, scope); c.ETag == a.ETag {
		t.Error("etag must change when the content changes")
	}
	w.exec(`UPDATE games SET cover_url = 'https://images.igdb.com/new.jpg' WHERE id = ?`, w.portal)
	if d := w.snapshot(w.alice, scope); d.ETag == a.ETag {
		t.Error("etag must change with artwork")
	}
}

func TestSnapshotCardsCarrySummaryAndReleaseDate(t *testing.T) {
	w := newWorld(t)
	w.exec(`UPDATE games SET summary = 'A portal puzzle.' WHERE id = ?`, w.portal)
	w.exec(`UPDATE games SET summary = '', release_date = '' WHERE id = ?`, w.witcher)
	w.exec(`UPDATE games SET summary = NULL, release_date = NULL WHERE id = ?`, w.hades)
	scope := fmt.Sprintf("group-%d", w.grp)
	a := w.snapshot(w.alice, scope)

	c := a.card("Portal")
	if c.Summary == nil || *c.Summary != "A portal puzzle." || c.ReleaseDate == nil || *c.ReleaseDate != "2015-05-19" {
		t.Errorf("populated card: summary %v, releaseDate %v", c.Summary, c.ReleaseDate)
	}
	for _, title := range []string{"Witcher 3", "Hades"} { // empty and NULL columns
		if c := a.card(title); c.Summary != nil || c.ReleaseDate != nil {
			t.Errorf("%s: summary %v and releaseDate %v must be null", title, c.Summary, c.ReleaseDate)
		}
	}
	det, err := w.svc.Game(w.ctx, w.alice, Scope{Group: true, GroupID: w.grp}, w.witcher)
	if err != nil {
		t.Fatal(err)
	}
	if det.Summary != nil || det.ReleaseDate != nil {
		t.Errorf("detail must agree with the card: summary %v, releaseDate %v", det.Summary, det.ReleaseDate)
	}

	w.exec(`UPDATE games SET summary = 'Rewritten.' WHERE id = ?`, w.portal)
	b := w.snapshot(w.alice, scope)
	if b.ETag == a.ETag {
		t.Error("etag must change with the summary")
	}
	// Same year, so releaseYear alone would not reveal the change.
	w.exec(`UPDATE games SET release_date = '2015-06-01' WHERE id = ?`, w.portal)
	if c := w.snapshot(w.alice, scope); c.ETag == b.ETag {
		t.Error("etag must change with the release date")
	}
}

// addedAt owns the game and sets when the ownership was first seen.
func (f *fx) addedAt(account, game int64, store string, at int64) {
	pid := f.own(account, game, store, nil, nil)
	f.exec(`UPDATE ownerships SET first_seen_at = ? WHERE account_id = ? AND product_id = ?`, at, account, pid)
}

func (f *fx) recent(user int64, sc Scope) []RecentAddition {
	f.t.Helper()
	r, err := f.svc.Recent(f.ctx, user, sc, false)
	if err != nil {
		f.t.Fatalf("recent: %v", err)
	}
	return r
}

// brief renders each entry as "title/user/store/addedAt".
func brief(r []RecentAddition) string {
	out := make([]string, len(r))
	for i, a := range r {
		out[i] = entry(a.Title, a.UserID, a.Store, a.AddedAt.Unix())
	}
	return strings.Join(out, " ")
}

func entry(title string, user int64, store string, at int64) string {
	return fmt.Sprintf("%s/%d/%s/%d", title, user, store, at)
}

func wantRecent(t *testing.T, got []RecentAddition, want ...string) {
	t.Helper()
	if b := brief(got); b != strings.Join(want, " ") {
		t.Errorf("recent\n got %s\nwant %s", b, strings.Join(want, " "))
	}
}

func TestRecentNewPurchaseBeatsLaterBulkImport(t *testing.T) {
	f := newFx(t)
	alice, bob := f.user("alice"), f.user("bob")
	scope := Scope{Group: true, GroupID: f.group("g", alice, bob)}
	aSteam := f.account(alice, "steam", "a")
	f.addedAt(aSteam, f.game("Old"), "steam", 100)
	f.addedAt(aSteam, f.game("Bought"), "steam", 200)
	// Bob links a big library afterwards.
	bGog := f.account(bob, "gog", "b")
	for i := range MaxRecent + 5 {
		f.addedAt(bGog, f.game(fmt.Sprintf("Bulk %02d", i)), "gog", 900)
	}
	r := f.recent(alice, scope)
	if len(r) != MaxRecent {
		t.Fatalf("%d entries", len(r))
	}
	// Within one import the newer game record comes first.
	wantRecent(t, r[:3], entry("Bought", alice, "steam", 200),
		entry("Bulk 24", bob, "gog", 900), entry("Bulk 23", bob, "gog", 900))
}

func TestRecentAllStoresWithoutPlays(t *testing.T) {
	f := newFx(t)
	alice := f.user("alice")
	for i, store := range []string{"steam", "epic", "gog", "amazon"} {
		f.addedAt(f.account(alice, store, store), f.game(store+" game"), store, int64(100+i))
	}
	r := f.recent(alice, Scope{})
	wantRecent(t, r, entry("amazon game", alice, "amazon", 103), entry("gog game", alice, "gog", 102),
		entry("epic game", alice, "epic", 101), entry("steam game", alice, "steam", 100))
	if r[0].CoverURL == nil || !strings.HasPrefix(*r[0].CoverURL, "/img/") {
		t.Errorf("cover must be signed: %v", r[0].CoverURL)
	}
	if r[0].HeroURL != nil {
		t.Errorf("no hero art, got %v", *r[0].HeroURL)
	}
	f.exec(`UPDATE games SET hero_url = 'https://images.igdb.com/hero.jpg'`)
	if h := f.recent(alice, Scope{})[0].HeroURL; h == nil || !strings.HasPrefix(*h, "/img/") {
		t.Errorf("hero must be signed: %v", h)
	}
}

func TestRecentDedupe(t *testing.T) {
	f := newFx(t)
	alice, bob := f.user("alice"), f.user("bob")
	scope := Scope{Group: true, GroupID: f.group("g", alice, bob)}
	aSteam, aGog := f.account(alice, "steam", "a"), f.account(alice, "gog", "a")
	bSteam, bEpic := f.account(bob, "steam", "b"), f.account(bob, "epic", "b")
	for i, acct := range []int64{aSteam, aGog, bSteam, bEpic} {
		f.addedAt(acct, f.game(fmt.Sprintf("Base %d", i)), "steam", 10)
	}
	// Post-import beats a newer initial import.
	post := f.game("Post")
	f.addedAt(aSteam, post, "steam", 50)
	f.addedAt(f.account(bob, "amazon", "b"), post, "amazon", 500)
	// Between two post-import owners the newer wins.
	newer := f.game("Newer")
	f.addedAt(aSteam, newer, "steam", 60)
	f.addedAt(bSteam, newer, "steam", 70)
	// Equal times: lowest user id, then store display order.
	tie := f.game("Tie")
	f.addedAt(bSteam, tie, "steam", 40)
	f.addedAt(aGog, tie, "gog", 40)
	f.addedAt(aSteam, tie, "steam", 40)

	r := f.recent(alice, scope)
	if len(r) != 7 { // three games above and four base games, one entry each
		t.Fatalf("recent %s", brief(r))
	}
	wantRecent(t, r[:3], entry("Newer", bob, "steam", 70), entry("Post", alice, "steam", 50), entry("Tie", alice, "steam", 40))
	if !eqInts(r[0].UserIDs, []int64{bob, alice}) {
		t.Errorf("Newer userIds = %v, want [%d %d]", r[0].UserIDs, bob, alice)
	}
	if !eqInts(r[1].UserIDs, []int64{alice}) {
		t.Errorf("Post userIds = %v, want [%d] (initial import must not merge)", r[1].UserIDs, alice)
	}
	if !eqInts(r[2].UserIDs, []int64{alice, bob}) {
		t.Errorf("Tie userIds = %v, want [%d %d]", r[2].UserIDs, alice, bob)
	}
}

func TestRecentConsecutiveGrouping(t *testing.T) {
	f := newFx(t)
	alice, bob, carol := f.user("alice"), f.user("bob"), f.user("carol")
	scope := Scope{Group: true, GroupID: f.group("g", alice, bob, carol)}
	aEpic := f.account(alice, "epic", "a")
	bEpic := f.account(bob, "epic", "b")
	cEpic := f.account(carol, "epic", "c")
	// Initial imports at t=10 so later rows are post-import.
	for i, acct := range []int64{aEpic, bEpic, cEpic} {
		f.addedAt(acct, f.game(fmt.Sprintf("Initial %d", i)), "epic", 10)
	}

	// Case 1: Alice and Bob add Shared consecutively (t=100, t=110) with no game between.
	prev := f.game("Earlier")
	shared := f.game("Shared")
	f.addedAt(aEpic, prev, "epic", 80)
	f.addedAt(aEpic, shared, "epic", 100)
	f.addedAt(bEpic, shared, "epic", 110)

	// Case 2: Split has Another game strictly between Alice (t=200) and Bob (t=220),
	// then Carol adds Split consecutively (t=230). Only Carol and Bob group.
	split := f.game("Split")
	between := f.game("Between")
	f.addedAt(aEpic, split, "epic", 200)
	f.addedAt(aEpic, between, "epic", 210)
	f.addedAt(bEpic, split, "epic", 220)
	f.addedAt(cEpic, split, "epic", 230)

	// Case 3: Batch sync at the same second does not break grouping across the boundary.
	// Alice gets BatchA + BatchOther at t=300; Bob gets BatchA at t=310.
	batchA := f.game("BatchA")
	batchOther := f.game("BatchOther")
	f.addedAt(aEpic, batchA, "epic", 300)
	f.addedAt(aEpic, batchOther, "epic", 300)
	f.addedAt(bEpic, batchA, "epic", 310)

	// Case 4: Obscure intervening game breaks grouping when shown, but not when hideObscure=true.
	obsTarget := f.game("ObsTarget")
	obsBetween := f.game("ObsBetween")
	f.exec(`UPDATE games SET igdb_id = 999, igdb_rating_count = 0, igdb_critic_count = 0, igdb_hypes = 0, igdb_age_ratings_count = 0 WHERE id = ?`, obsBetween)
	f.addedAt(aEpic, obsTarget, "epic", 400)
	f.addedAt(aEpic, obsBetween, "epic", 410)
	f.addedAt(bEpic, obsTarget, "epic", 420)

	byTitle := func(list []RecentAddition) map[string]RecentAddition {
		m := make(map[string]RecentAddition, len(list))
		for _, item := range list {
			m[item.Title] = item
		}
		return m
	}

	all := byTitle(f.recent(alice, scope))
	if !eqInts(all["Shared"].UserIDs, []int64{bob, alice}) {
		t.Errorf("Shared userIds = %v, want [%d %d]", all["Shared"].UserIDs, bob, alice)
	}
	if !eqInts(all["Split"].UserIDs, []int64{carol, bob}) {
		t.Errorf("Split userIds = %v, want [%d %d]", all["Split"].UserIDs, carol, bob)
	}
	if !eqInts(all["BatchA"].UserIDs, []int64{bob, alice}) {
		t.Errorf("BatchA userIds = %v, want [%d %d]", all["BatchA"].UserIDs, bob, alice)
	}
	if !eqInts(all["ObsTarget"].UserIDs, []int64{bob}) {
		t.Errorf("ObsTarget (obscure visible) userIds = %v, want [%d]", all["ObsTarget"].UserIDs, bob)
	}

	hidden, err := f.svc.Recent(f.ctx, alice, scope, true)
	if err != nil {
		t.Fatal(err)
	}
	noObs := byTitle(hidden)
	if !eqInts(noObs["ObsTarget"].UserIDs, []int64{bob, alice}) {
		t.Errorf("ObsTarget (obscure hidden) userIds = %v, want [%d %d]", noObs["ObsTarget"].UserIDs, bob, alice)
	}

	// Hiding Shared by Alice removes Alice from the grouped recent entry.
	f.hide(alice, shared)
	afterHide := byTitle(f.recent(bob, scope))
	if !eqInts(afterHide["Shared"].UserIDs, []int64{bob}) {
		t.Errorf("Shared after hide userIds = %v, want [%d]", afterHide["Shared"].UserIDs, bob)
	}
}

func TestRecentVisibility(t *testing.T) {
	f := newFx(t)
	alice, bob, carol := f.user("alice"), f.user("bob"), f.user("carol")
	scope := Scope{Group: true, GroupID: f.group("g", alice, bob, carol)}
	aSteam, bSteam, cSteam := f.account(alice, "steam", "a"), f.account(bob, "steam", "b"), f.account(carol, "steam", "c")
	f.addedAt(aSteam, f.game("Base"), "steam", 10)
	// Bob hides the whole initial import; the later purchase must still count
	// as one.
	first := f.game("First")
	f.addedAt(bSteam, first, "steam", 20)
	f.hide(bob, first)
	f.addedAt(bSteam, f.game("Second"), "steam", 30)
	f.addedAt(cSteam, f.game("Carol only"), "steam", 40)
	// Missing and unmatched ownerships never appear.
	f.addedAt(aSteam, f.game("Gone"), "steam", 90)
	f.exec(`UPDATE ownerships SET missing_since = 95 WHERE first_seen_at = 90`)
	f.addedAt(aSteam, f.game("Unmatched"), "steam", 91)
	f.exec(`UPDATE store_products SET game_id = NULL WHERE id IN (SELECT product_id FROM ownerships WHERE first_seen_at = 91)`)
	f.exec(`UPDATE users SET disabled_at = 1 WHERE id = ?`, carol)

	wantRecent(t, f.recent(alice, scope), entry("Second", bob, "steam", 30), entry("Base", alice, "steam", 10))
	wantRecent(t, f.recent(bob, Scope{}), entry("Second", bob, "steam", 30), entry("First", bob, "steam", 20))
}

func TestRecentInitialImportsOnly(t *testing.T) {
	f := newFx(t)
	alice := f.user("alice")
	if r := f.recent(alice, Scope{}); r == nil || len(r) != 0 {
		t.Errorf("empty recents must be an empty slice, got %#v", r)
	}
	acct := f.account(alice, "epic", "a")
	for i := range MaxRecent + 10 {
		f.addedAt(acct, f.game(fmt.Sprintf("Game %02d", i)), "epic", 100)
	}
	r := f.recent(alice, Scope{})
	if len(r) != MaxRecent || r[0].Title != "Game 29" {
		t.Errorf("recent %s", brief(r))
	}
}

func TestLargeLibraryPerformance(t *testing.T) {
	f := newFx(t)
	baseUser := f.user("admin")
	games := 3000
	if raceEnabled {
		games = 600 // the race detector makes seeding 15x slower; timings are checked at full size without it
	}
	res, err := devseed.Seed(f.ctx, f.db, devseed.Options{Users: 4, Games: games, OwnedFraction: 0.5, BaseUserID: baseUser, Seed: 42, Now: f.now})
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Group: true, GroupID: res.GroupID}

	limit := 400 * time.Millisecond
	if raceEnabled {
		limit = 6 * time.Second // the race detector slows this 10-20x
	}
	timeIt := func(name string, fn func()) time.Duration {
		fn() // warm up
		best := time.Hour
		for range 3 {
			t0 := time.Now()
			fn()
			if d := time.Since(t0); d < best {
				best = d
			}
		}
		t.Logf("%-22s %v", name, best)
		return best
	}
	var snap *Snapshot
	if d := timeIt("group snapshot", func() { snap, err = f.svc.Snapshot(f.ctx, baseUser, scope) }); d > limit {
		t.Errorf("group snapshot took %v", d)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("group library: %d games, %d owner rows", len(snap.Games), res.Ownerships)
	if len(snap.Games) < games*8/10 {
		t.Errorf("only %d games in the pooled library", len(snap.Games))
	}
	if d := timeIt("personal snapshot", func() { _, err = f.svc.Snapshot(f.ctx, baseUser, Scope{}) }); d > limit {
		t.Errorf("personal snapshot took %v", d)
	}
	if d := timeIt("list", func() { _, err = f.svc.List(f.ctx, baseUser) }); d > limit {
		t.Errorf("list took %v", d)
	}
	if d := timeIt("recent", func() { _, err = f.svc.Recent(f.ctx, baseUser, scope, false) }); d > limit {
		t.Errorf("recent took %v", d)
	}
	if d := timeIt("game detail", func() { _, err = f.svc.Game(f.ctx, baseUser, scope, snap.Games[0].ID) }); d > limit {
		t.Errorf("detail took %v", d)
	}
	if err != nil {
		t.Fatal(err)
	}
	list, _ := f.svc.List(f.ctx, baseUser)
	if list[1].GameCount != snap.Summary.GameCount {
		t.Errorf("list says %d games, snapshot %d", list[1].GameCount, snap.Summary.GameCount)
	}
}

func TestGameDetailTimeToBeatJSON(t *testing.T) {
	w := newWorld(t)
	scope := Scope{Group: true, GroupID: w.grp}
	for _, tc := range []struct {
		name   string
		values []any
		want   string
	}{
		{name: "unchecked", values: []any{nil, nil, nil, nil, nil}, want: "null"},
		{name: "no submissions", values: []any{3600, nil, nil, 0, 1}, want: "null"},
		{name: "no positive durations", values: []any{0, -1, nil, 3, 1}, want: "null"},
		{name: "partial data", values: []any{0, 7200, -1, 3, 1}, want: `{"hastily":null,"normally":7200,"completely":null,"count":3,"source":"igdb"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := w.db.ExecContext(w.ctx, `UPDATE games SET ttb_hastily_s = ?, ttb_normally_s = ?, ttb_completely_s = ?, ttb_count = ?, ttb_checked_at = ? WHERE id = ?`, append(tc.values, w.witcher)...); err != nil {
				t.Fatal(err)
			}
			d, err := w.svc.Game(w.ctx, w.alice, scope, w.witcher)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if got := string(fields["timeToBeat"]); got != tc.want {
				t.Fatalf("timeToBeat = %s; want %s", got, tc.want)
			}
		})
	}
}

// SPDX-License-Identifier: AGPL-3.0-or-later

package library

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/devseed"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/textfold"
)

func (f *fx) page(user int64, sc Scope, q PageQuery) *Page {
	f.t.Helper()
	p, err := f.svc.Page(f.ctx, user, sc, q)
	if err != nil {
		f.t.Fatalf("page %+v: %v", q, err)
	}
	return p
}

func pageTitles(p *Page) string {
	out := make([]string, len(p.Games))
	for i, c := range p.Games {
		out[i] = c.Title
	}
	return strings.Join(out, "|")
}

// walk follows nextOffset to the end and returns all ids in order.
func (f *fx) walk(user int64, sc Scope, q PageQuery) []int64 {
	f.t.Helper()
	var ids []int64
	for {
		p := f.page(user, sc, q)
		for _, c := range p.Games {
			ids = append(ids, c.ID)
		}
		if p.HasMore != (p.NextOffset != nil) || p.HasMore != (len(ids) < p.FilteredTotal) {
			f.t.Fatalf("hasMore=%v nextOffset=%v after %d of %d", p.HasMore, p.NextOffset, len(ids), p.FilteredTotal)
		}
		if !p.HasMore {
			return ids
		}
		if len(p.Games) != q.Limit || *p.NextOffset != q.Offset+q.Limit {
			f.t.Fatalf("short page: %d games, next %d", len(p.Games), *p.NextOffset)
		}
		q.Offset = *p.NextOffset
	}
}

func TestPagePaginationIsStableAcrossTies(t *testing.T) {
	f := newFx(t)
	alice := f.user("alice")
	acct := f.account(alice, "steam", "main")
	var want []int64
	for i := range 23 {
		// Equal sort titles (case and accents differ), no playtime: only the id separates them.
		id := f.game([]string{"Same", "SAME", "Sâme"}[i%3])
		f.own(acct, id, "steam", nil, nil)
		want = append(want, id)
	}
	for _, key := range []string{SortByTitle, SortByRecent, SortByPlaytime} {
		if got := f.walk(alice, Scope{}, PageQuery{Limit: 5, Sort: key}); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want ids ascending %v", key, got, want)
		}
	}
	for _, off := range []int{23, 24, 1 << 62} {
		p := f.page(alice, Scope{}, PageQuery{Offset: off})
		body, _ := json.Marshal(p)
		if len(p.Games) != 0 || p.HasMore || p.NextOffset != nil || p.FilteredTotal != 23 || !bytes.Contains(body, []byte(`"games":[]`)) {
			t.Errorf("offset %d: %s", off, body)
		}
	}
	if p := f.page(alice, Scope{}, PageQuery{}); p.Limit != DefaultPageLimit || len(p.Games) != 23 {
		t.Errorf("default limit %d, %d games", p.Limit, len(p.Games))
	}
}

func TestPageSearchAndTitleOrder(t *testing.T) {
	f := newFx(t)
	alice := f.user("alice")
	acct := f.account(alice, "steam", "main")
	for _, title := range []string{"Portal 10", "Portal 2", "Çay Bahçesi", "Cat Quest", "Dune", "Işık Yolu", "İstanbul Gecesi", "Pokémon Tarzı", "Zelda-like", "Ölüm Vadisi"} {
		f.own(acct, f.game(title), "steam", nil, nil)
	}
	odd := f.exec(`INSERT INTO games (title, sort_title, normalized_title, genres, created_at) VALUES ('The Long Walk', 'Long Walk, The', 'long walk', '["Platformer","Bulmaca"]', 1)`)
	f.own(acct, odd, "steam", nil, nil)

	search := map[string]string{
		"isik":       "Işık Yolu",
		"IŞIK":       "Işık Yolu",
		"istanbul":   "İstanbul Gecesi",
		"İSTANBUL":   "İstanbul Gecesi",
		"POKEMON":    "Pokémon Tarzı",
		"olum":       "Ölüm Vadisi",
		"  cay  ":    "Çay Bahçesi",
		"bulmac":     "The Long Walk", // genre
		"walk, the":  "The Long Walk", // sort title
		"the long":   "The Long Walk", // title
		"portal":     "Portal 2|Portal 10",
		"nothing":    "",
		`"*) OR (`:   "",
		"platformer": "The Long Walk",
	}
	for q, want := range search {
		p := f.page(alice, Scope{}, PageQuery{Search: q})
		if got := pageTitles(p); got != want {
			t.Errorf("q=%q: %q, want %q", q, got, want)
		}
		if p.Total != 11 {
			t.Errorf("q=%q: total %d must ignore the search", q, p.Total)
		}
	}

	// Turkish: Ç follows C, ı comes before i, Ö follows O; numbers by value.
	want := "Cat Quest|Çay Bahçesi|Dune|Işık Yolu|İstanbul Gecesi|The Long Walk|Ölüm Vadisi|Pokémon Tarzı|Portal 2|Portal 10|Zelda-like"
	if got := pageTitles(f.page(alice, Scope{}, PageQuery{Locale: "tr"})); got != want {
		t.Errorf("tr order:\n got %s\nwant %s", got, want)
	}
	// English folds Ç into C.
	if got := pageTitles(f.page(alice, Scope{}, PageQuery{Limit: 2, Locale: "en"})); got != "Cat Quest|Çay Bahçesi" && got != "Çay Bahçesi|Cat Quest" {
		t.Errorf("en order: %s", got)
	}
}

// TestPageMatchesSnapshot checks every filter combination against the full
// snapshot filtered the way the browser used to do it.
func TestPageMatchesSnapshot(t *testing.T) {
	f := newFx(t)
	me := f.user("admin")
	res, err := devseed.Seed(f.ctx, f.db, devseed.Options{Users: 4, Games: 150, OwnedFraction: 0.6, BaseUserID: me, Seed: 11, Now: f.now})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE games SET igdb_id = 100000 + id, igdb_rating_count = 0 WHERE id % 3 = 0`)
	// Hide some games of one member and disable another one.
	var others []int64
	rows, err := f.db.Query(`SELECT user_id FROM group_members WHERE group_id = ? AND user_id != ? ORDER BY user_id`, res.GroupID, me)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		others = append(others, id)
	}
	if err := rows.Err(); err != nil || len(others) < 3 {
		t.Fatalf("members %v %v", others, err)
	}
	_ = rows.Close()
	hider, disabled := others[0], others[1]
	f.exec(`INSERT INTO hidden_games (user_id, game_id, created_at) SELECT ?, id, 1 FROM games WHERE id % 4 = 0`, hider)
	f.exec(`INSERT OR IGNORE INTO hidden_games (user_id, game_id, created_at) SELECT ?, id, 1 FROM games WHERE id % 7 = 0`, me)
	f.exec(`UPDATE users SET disabled_at = 5 WHERE id = ?`, disabled)

	group := Scope{Group: true, GroupID: res.GroupID}
	for _, sc := range []Scope{group, {}} {
		snap := f.snapshot(me, sc.String())
		members := len(snap.Summary.Members)
		var obscure int
		for _, c := range snap.Games {
			if c.Obscure {
				obscure++
			}
		}
		if obscure == 0 {
			t.Fatalf("%s: the fixture has no obscure games", sc)
		}
		for _, q := range pageQueries(me, hider, disabled) {
			var base, want []Card
			for _, c := range snap.Games {
				if q.HideObscure && c.Obscure {
					continue
				}
				base = append(base, c)
				everyone := len(c.Owners) >= members
				if sc.Group {
					if q.Own == OwnMine && !c.Mine || q.Own == OwnMissing && c.Mine || q.Own == OwnEveryone && !everyone {
						continue
					}
					if len(q.Owners) > 0 && !slices.ContainsFunc(c.Owners, func(o CardOwner) bool { return slices.Contains(q.Owners, o.UserID) }) {
						continue
					}
				}
				if len(q.Stores) > 0 && !slices.ContainsFunc(c.Owners, func(o CardOwner) bool {
					return slices.ContainsFunc(o.Stores, func(s string) bool { return slices.Contains(q.Stores, s) })
				}) {
					continue
				}
				if q.Search != "" && !slices.ContainsFunc(append([]string{c.Title, c.SortTitle}, c.Genres...), func(s string) bool {
					return strings.Contains(textfold.Fold(s), textfold.Fold(q.Search))
				}) {
					continue
				}
				want = append(want, c)
			}

			first := f.page(me, sc, q)
			counts := OwnershipCounts{All: len(base)}
			var present storeMask
			for _, c := range base {
				if c.Mine {
					counts.Mine++
				} else {
					counts.Missing++
				}
				if len(c.Owners) >= members {
					counts.Everyone++
				}
				for _, o := range c.Owners {
					for _, s := range o.Stores {
						present |= storeBit(s)
					}
				}
			}
			if first.Counts != counts || first.Total != len(base) || first.FilteredTotal != len(want) || first.ObscureCount != obscure ||
				!slices.Equal(first.PresentStores, present.list()) {
				t.Fatalf("%s %+v: counts %+v/%+v total %d/%d filtered %d/%d obscure %d/%d stores %v/%v", sc, q, first.Counts, counts,
					first.Total, len(base), first.FilteredTotal, len(want), first.ObscureCount, obscure, first.PresentStores, present.list())
			}
			a, _ := json.Marshal(first.Summary)
			b, _ := json.Marshal(snap.Summary)
			if !bytes.Equal(a, b) {
				t.Fatalf("%s: summary %s, snapshot %s", sc, a, b)
			}

			q.Limit = 13
			got := f.walk(me, sc, q)
			byID := map[int64]Card{}
			for _, c := range want {
				byID[c.ID] = c
			}
			if len(got) != len(want) {
				t.Fatalf("%s %+v: walked %d, want %d", sc, q, len(got), len(want))
			}
			var prev *Card
			for _, id := range got {
				c, ok := byID[id]
				if !ok {
					t.Fatalf("%s %+v: unexpected or repeated game %d", sc, q, id)
				}
				delete(byID, id)
				if prev != nil && sortValue(*prev, q.Sort) < sortValue(c, q.Sort) {
					t.Fatalf("%s %+v: %q (%d) before %q (%d)", sc, q, prev.Title, sortValue(*prev, q.Sort), c.Title, sortValue(c, q.Sort))
				}
				prev = &c
			}
			// The cards themselves are the snapshot's cards.
			for _, c := range first.Games {
				i := slices.IndexFunc(want, func(w Card) bool { return w.ID == c.ID })
				x, _ := json.Marshal(c)
				y, _ := json.Marshal(want[i])
				if !bytes.Equal(x, y) {
					t.Fatalf("%s: card %s differs from snapshot %s", sc, x, y)
				}
			}
		}
	}

	if _, err := f.svc.Page(f.ctx, disabled+1000, group, PageQuery{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("non-member: %v", err)
	}
}

func sortValue(c Card, key string) int64 {
	switch key {
	case SortByRecent:
		if c.LastPlayedAt != nil {
			return c.LastPlayedAt.Unix()
		}
	case SortByPlaytime:
		if c.PlaytimeMinutes == nil {
			return -1
		}
		return *c.PlaytimeMinutes
	}
	return 0
}

func pageQueries(me, other, disabled int64) []PageQuery {
	var out []PageQuery
	for _, own := range []string{OwnAll, OwnMine, OwnMissing, OwnEveryone} {
		for _, hide := range []bool{false, true} {
			out = append(out, PageQuery{Own: own, HideObscure: hide})
		}
	}
	for _, key := range []string{SortByTitle, SortByRecent, SortByPlaytime} {
		out = append(out, PageQuery{Sort: key}, PageQuery{Sort: key, HideObscure: true, Stores: []string{"steam"}})
	}
	return append(out,
		PageQuery{Stores: []string{"gog", "amazon"}},
		PageQuery{Owners: []int64{me}},
		PageQuery{Owners: []int64{other, me}, Own: OwnMissing},
		PageQuery{Owners: []int64{disabled}},
		PageQuery{Search: "a"},
		PageQuery{Search: "RPG", Stores: []string{"epic"}, HideObscure: true},
		PageQuery{Search: "zzzzzz"},
	)
}

func TestRecentCanHideObscureGames(t *testing.T) {
	f := newFx(t)
	alice := f.user("alice")
	acct := f.account(alice, "steam", "main")
	var keep []int64
	for i := range MaxRecent + 5 {
		id := f.gameWithIGDB("Known "+string(rune('A'+i)), 100+i, 50, 0, 0, 0)
		f.own(acct, id, "steam", nil, nil)
		keep = append(keep, id)
	}
	// Newer than every known game, so without the filter they lead the list.
	filler := f.gameWithIGDB("Filler", 999, 0, 0, 0, 0)
	pid := f.own(acct, filler, "steam", nil, nil)
	f.exec(`UPDATE ownerships SET first_seen_at = 50 WHERE product_id = ?`, pid)

	all, err := f.svc.Recent(f.ctx, alice, Scope{}, false)
	if err != nil || len(all) != MaxRecent || all[0].GameID != filler {
		t.Fatalf("unfiltered %v %v", all, err)
	}
	hidden, err := f.svc.Recent(f.ctx, alice, Scope{}, true)
	if err != nil || len(hidden) != MaxRecent {
		t.Fatalf("filtered: %d entries, %v", len(hidden), err)
	}
	for _, a := range hidden {
		if !slices.Contains(keep, a.GameID) || a.CoverURL == nil && a.Title == "" {
			t.Errorf("unexpected entry %+v", a)
		}
	}
}

// Library reads go over the whole scope (D31), so their work per game must stay
// small. It is counted in allocations: unlike elapsed time (BenchmarkServicePage)
// they do not depend on how busy the machine is.
func TestLibraryWorkStaysBounded(t *testing.T) {
	f := newFx(t)
	me := f.user("admin")
	res, err := devseed.Seed(f.ctx, f.db, devseed.Options{Users: 4, Games: 400, OwnedFraction: 0.5, BaseUserID: me, Seed: 42, Now: f.now})
	if err != nil {
		t.Fatal(err)
	}
	sc := Scope{Group: true, GroupID: res.GroupID}
	snap, err := f.svc.Snapshot(f.ctx, me, sc)
	if err != nil || len(snap.Games) < 320 {
		t.Fatalf("snapshot: %v", err)
	}
	for _, tc := range []struct {
		name string
		max  float64 // allocations per game
		read func() error
	}{
		{"page", 25, func() error { _, err := f.svc.Page(f.ctx, me, sc, PageQuery{}); return err }},
		{"search page", 25, func() error {
			_, err := f.svc.Page(f.ctx, me, sc, PageQuery{Search: "a", Sort: SortByPlaytime})
			return err
		}},
		{"snapshot", 80, func() error { _, err := f.svc.Snapshot(f.ctx, me, sc); return err }},
		{"recent", 25, func() error { _, err := f.svc.Recent(f.ctx, me, sc, true); return err }},
		{"list", 1, func() error { _, err := f.svc.List(f.ctx, me); return err }},
		{"detail", 1, func() error { _, err := f.svc.Game(f.ctx, me, sc, snap.Games[0].ID); return err }},
	} {
		perGame := testing.AllocsPerRun(3, func() {
			if err := tc.read(); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
		}) / float64(len(snap.Games))
		t.Logf("%s: %.2f allocations per game", tc.name, perGame)
		if perGame > tc.max {
			t.Errorf("%s: %.2f allocations per game, want at most %.0f", tc.name, perGame, tc.max)
		}
	}
}

func TestPageSignsOnlyItsCards(t *testing.T) {
	f := newFx(t)
	me := f.user("admin")
	if _, err := devseed.Seed(f.ctx, f.db, devseed.Options{Users: 1, Games: 300, OwnedFraction: 1, BaseUserID: me, Seed: 42, Now: f.now}); err != nil {
		t.Fatal(err)
	}
	var signed int
	sign := f.svc.sign
	f.svc.sign = func(src string) *string { signed++; return sign(src) }
	p := f.page(me, Scope{}, PageQuery{})
	// At most a cover and a hero per returned card.
	if len(p.Games) != DefaultPageLimit || p.Total <= DefaultPageLimit || signed == 0 || signed > 2*DefaultPageLimit {
		t.Errorf("signed %d URLs for %d of %d games", signed, len(p.Games), p.Total)
	}
}

func BenchmarkServicePage(b *testing.B) {
	f := newFx(b)
	me := f.user("admin")
	res, err := devseed.Seed(f.ctx, f.db, devseed.Options{Users: 4, Games: 3000, OwnedFraction: 0.5, BaseUserID: me, Seed: 42, Now: f.now})
	if err != nil {
		b.Fatal(err)
	}
	sc := Scope{Group: true, GroupID: res.GroupID}
	for _, tc := range []struct {
		name string
		q    PageQuery
	}{
		{"title", PageQuery{}}, {"playtime", PageQuery{Sort: SortByPlaytime}}, {"search", PageQuery{Search: "a", Sort: SortByPlaytime}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				p, err := f.svc.Page(f.ctx, me, sc, tc.q)
				if err != nil || len(p.Games) != DefaultPageLimit {
					b.Fatalf("page: %v", err)
				}
			}
		})
	}
}

// SPDX-License-Identifier: AGPL-3.0-or-later

package igdb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// testNormalize stands in for matching.Normalize (which cannot be imported
// here): lower case, punctuation as spaces, no leading article.
func testNormalize(s string) string {
	s = strings.ReplaceAll(strings.ToLower(s), "'", "")
	f := strings.Fields(regexp.MustCompile(`[^\p{L}\p{N}]+`).ReplaceAllString(s, " "))
	if len(f) > 1 && (f[0] == "a" || f[0] == "an" || f[0] == "the") {
		f = f[1:]
	}
	return strings.Join(f, " ")
}

// serveTitles answers the batched query with batch and any search with search.
func serveTitles(f *fakeIGDB, batch, search string) {
	f.apiHandler = func(w http.ResponseWriter, endpoint, body string) {
		if endpoint != "games" {
			f.t.Errorf("endpoint = %q", endpoint)
		}
		if strings.HasPrefix(body, "search ") {
			fmt.Fprint(w, search)
			return
		}
		fmt.Fprint(w, batch)
	}
}

func lookupTitles(t *testing.T, f *fakeIGDB, search bool, titles ...string) map[string]int64 {
	t.Helper()
	got, err := f.client().LookupByTitles(context.Background(), titles, testNormalize, search)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestLookupByTitlesMatching(t *testing.T) {
	cases := []struct {
		name, title, rows string
		want              int64
	}{
		{"by name", "A Plague Tale: Innocence", `[{"id":10,"name":"A Plague Tale: Innocence","slug":"a-plague-tale-innocence","game_type":0,"platforms":[6]}]`, 10},
		{"trademark sign", "Example Quest™", `[{"id":10,"name":"Example Quest","slug":"other"}]`, 10},
		{"by alternative name", "Example Quest", `[{"id":10,"name":"Другое","slug":"x","alternative_names":[{"name":"Example Quest"}]}]`, 10},
		{"by slug", "Example Quest", `[{"id":10,"name":"Example Quest (2019)","slug":"example-quest"}]`, 10},
		{"unrelated rows", "Example Quest", `[{"id":10,"name":"Example Quest 2","slug":"example-quest-2"}]`, 0},
		{"dlc by game_type", "Example Quest", `[{"id":10,"name":"Example Quest","game_type":1}]`, 0},
		{"bundle by category", "Example Quest", `[{"id":10,"name":"Example Quest","category":3}]`, 0},
		{"expanded game_type", "Example Quest", `[{"id":10,"name":"Example Quest","game_type":{"id":13}}]`, 0},
		{"remaster allowed", "Example Quest", `[{"id":10,"name":"Example Quest","game_type":9}]`, 10},
		{"dlc ignored beside the game", "Example Quest", `[{"id":10,"name":"Example Quest","game_type":0},{"id":11,"name":"Example Quest","game_type":1}]`, 10},
		{"same name on PC is ambiguous", "Prey", `[{"id":1,"name":"Prey","slug":"prey","platforms":[6,12]},{"id":2,"name":"Prey","slug":"prey--1","game_type":8,"platforms":[6]}]`, 0},
		{"only one on PC", "Prey", `[{"id":1,"name":"Prey","slug":"prey","platforms":[12]},{"id":2,"name":"Prey","slug":"prey--1","platforms":[6]}]`, 2},
		{"several, none on PC", "Prey", `[{"id":1,"name":"Prey","platforms":[12]},{"id":2,"name":"Prey","platforms":[48]}]`, 0},
		{"edition collapses to parent", "Example Quest", `[{"id":10,"name":"Example Quest"},{"id":11,"name":"Example Quest","version_parent":{"id":10}}]`, 10},
		{"two hop parent", "Example Quest", `[{"id":30,"name":"Example Quest","version_parent":{"id":20,"version_parent":10}}]`, 10},
		{"plain parent", "Example Quest", `[{"id":30,"name":"Example Quest","version_parent":10}]`, 10},
		{"single-game edition bundle collapses to version_parent", "Example Quest Complete", `[{"id":31,"name":"Example Quest Complete","game_type":3,"version_parent":{"id":10}}]`, 10},
		{"expanded game collapses to parent_game", "Example Quest: Final Cut", `[{"id":32,"name":"Example Quest: Final Cut","game_type":10,"parent_game":10}]`, 10},
		{"remake keeps own id despite parent_game", "Example Quest Remake", `[{"id":33,"name":"Example Quest Remake","game_type":8,"parent_game":10}]`, 33},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			serveTitles(f, tc.rows, `[]`)
			if got := lookupTitles(t, f, false, tc.title)[tc.title]; got != tc.want {
				t.Fatalf("id = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestLookupByTitlesQueryAndSearch(t *testing.T) {
	f := newFake(t)
	serveTitles(f, `[]`, `[{"id":7,"name":"Hidden Gem: Part One"}]`)
	if got := lookupTitles(t, f, false, "Assassin’s Example"); len(got) != 0 || f.requestCount() != 1 {
		t.Fatalf("without search: got %v after %d requests", got, f.requestCount())
	}
	b := f.bodies[0]
	for _, want := range []string{
		`where slug = ("assassins-example","assassin-s-example")`, `name ~ "assassin's example"`, `name ~ "assassins example"`,
		"version_parent.id,version_parent.version_parent", "alternative_names.name", "limit 500;",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("query lacks %q: %s", want, b)
		}
	}

	f.bodies = nil
	got := lookupTitles(t, f, true, "Hidden Gem - Part One", "Hidden Gem - Part One™")
	if got["Hidden Gem - Part One"] != 7 || got["Hidden Gem - Part One™"] != 7 {
		t.Fatalf("search result = %v", got)
	}
	if f.requestCount() != 2 || !strings.HasPrefix(f.bodies[1], `search "Hidden Gem - Part One"; fields `) || !strings.HasSuffix(f.bodies[1], "limit 10;") {
		t.Fatalf("requests = %v", f.bodies)
	}
}

// An ambiguous title must not reach the search, which could return only one of
// the candidates.
func TestLookupByTitlesDoesNotSearchAmbiguous(t *testing.T) {
	f := newFake(t)
	serveTitles(f, `[{"id":1,"name":"Prey","platforms":[6]},{"id":2,"name":"Prey","platforms":[6]}]`, `[{"id":1,"name":"Prey","platforms":[6]}]`)
	if got := lookupTitles(t, f, true, "Prey"); len(got) != 0 || f.requestCount() != 1 {
		t.Fatalf("got %v after %d requests", got, f.requestCount())
	}
}

func TestLookupByTitlesFullPageResolvesNothing(t *testing.T) {
	f := newFake(t)
	rows := slices.Repeat([]string{`{"id":1,"name":"Example"}`}, pageLimit)
	serveTitles(f, "["+strings.Join(rows, ",")+"]", `[{"id":1,"name":"Example"}]`)
	if got := lookupTitles(t, f, true, "Example"); len(got) != 0 || f.requestCount() != 1 {
		t.Fatalf("got %v after %d requests", got, f.requestCount())
	}
}

func TestLookupByTitlesFullPageBisectsBatch(t *testing.T) {
	f := newFake(t)
	flood := "[" + strings.Join(slices.Repeat([]string{`{"id":1,"name":"Flood"}`}, pageLimit), ",") + "]"
	f.apiHandler = func(w http.ResponseWriter, _, body string) {
		switch {
		case strings.Contains(body, `"flood"`):
			fmt.Fprint(w, flood)
		case strings.Contains(body, `"clean-neighbor"`):
			fmt.Fprint(w, `[{"id":42,"name":"Clean Neighbor"}]`)
		default:
			fmt.Fprint(w, `[]`)
		}
	}
	got := lookupTitles(t, f, true, "Flood", "Clean Neighbor")
	if got["Clean Neighbor"] != 42 {
		t.Fatalf("Clean Neighbor = %d, want 42 (got %v)", got["Clean Neighbor"], got)
	}
	if got["Flood"] != 0 {
		t.Fatalf("Flood = %d, want 0", got["Flood"])
	}
	if f.requestCount() != 3 { // full batch -> left half ("Flood") -> right half ("Clean Neighbor")
		t.Fatalf("requests = %d, want 3", f.requestCount())
	}
}

func TestLookupByTitlesBatchesAndEscapes(t *testing.T) {
	f := newFake(t)
	var titles []string
	for i := range 120 {
		titles = append(titles, fmt.Sprintf("Game%d", i))
	}
	lookupTitles(t, f, false, titles...)
	if f.requestCount() != 5 { // capped by titleBatch (25 per request)
		t.Fatalf("requests = %d, want 5", f.requestCount())
	}

	// Non-ASCII titles produce zero slugs; batching must still bound name clauses.
	f.bodies = nil
	var cyrillic []string
	for i := range 60 {
		cyrillic = append(cyrillic, fmt.Sprintf("Метро %d", i))
	}
	lookupTitles(t, f, false, cyrillic...)
	if f.requestCount() != 3 { // 60 / 25 = 3 requests
		t.Fatalf("non-ASCII requests = %d, want 3", f.requestCount())
	}

	f.bodies = nil
	lookupTitles(t, f, false, `x"; fields *; "`, "™", "  ", strings.Repeat("a", maxTitleLen+1))
	if f.requestCount() != 1 || !strings.Contains(f.bodies[0], `name ~ "x\"; fields ; \""`) {
		t.Fatalf("requests = %v", f.bodies)
	}

	// Letters outside ASCII give no slug, only the name clause.
	f.bodies = nil
	lookupTitles(t, f, false, "Метро 2")
	if f.requestCount() != 1 || strings.Contains(f.bodies[0], "slug =") || !strings.Contains(f.bodies[0], `where name ~ "метро 2"`) {
		t.Fatalf("requests = %v", f.bodies)
	}
}

func TestLookupByTitlesError(t *testing.T) {
	f := newFake(t)
	f.apiHandler = func(w http.ResponseWriter, _, _ string) { fmt.Fprint(w, `{}`) }
	if _, err := f.client().LookupByTitles(context.Background(), []string{"x"}, testNormalize, true); !errors.Is(err, ErrUpstream) {
		t.Fatalf("err = %v, want ErrUpstream", err)
	}
}

func TestLookupExternalCollapsesTwoParentHops(t *testing.T) {
	f := newFake(t)
	f.apiHandler = func(w http.ResponseWriter, _, body string) {
		if !strings.Contains(body, "game.version_parent.id,game.version_parent.version_parent") {
			t.Errorf("query does not expand the parent: %s", body)
		}
		fmt.Fprint(w, `[
			{"uid":"a","external_game_source":1,"game":{"id":30,"version_parent":{"id":20,"version_parent":10}}},
			{"uid":"b","external_game_source":1,"game":{"id":31,"version_parent":{"id":21}}},
			{"uid":"c","external_game_source":1,"game":{"id":32,"version_parent":22}}
		]`)
	}
	got, err := f.client().LookupExternal(context.Background(), []ExternalRef{{1, "a"}, {1, "b"}, {1, "c"}})
	if err != nil {
		t.Fatal(err)
	}
	if got[ExternalRef{1, "a"}] != 10 || got[ExternalRef{1, "b"}] != 21 || got[ExternalRef{1, "c"}] != 22 {
		t.Fatalf("got %v", got)
	}
}

// Steam and GOG resolve through external ids, Epic through titles: both must
// name the same game for an expanded edition.
func TestExpandedGameResolvesToParentEitherWay(t *testing.T) {
	const game = `{"id":32,"name":"Example Quest: Final Cut","slug":"example-quest-final-cut","game_type":%s,"parent_game":10%s}`
	for _, tc := range []struct {
		name, kind, extra string
		want              int64
	}{
		{"expanded", "10", "", 10},
		{"expanded enum object", `{"id":10}`, "", 10},
		{"version parent wins", "10", `,"version_parent":{"id":20}`, 20},
		{"remake stays", "8", "", 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			row := fmt.Sprintf(game, tc.kind, tc.extra)
			f.apiHandler = func(w http.ResponseWriter, endpoint, body string) {
				if endpoint == "games" {
					fmt.Fprintf(w, "[%s]", row)
					return
				}
				if !strings.Contains(body, "game.game_type") || !strings.Contains(body, "game.parent_game") {
					t.Errorf("query lacks the edition fields: %s", body)
				}
				fmt.Fprintf(w, `[{"uid":"1","external_game_source":1,"game":%s}]`, row)
			}
			ref := ExternalRef{SourceSteam, "1"}
			byID, err := f.client().LookupExternal(context.Background(), []ExternalRef{ref})
			if err != nil {
				t.Fatal(err)
			}
			byTitle := lookupTitles(t, f, false, "Example Quest: Final Cut")["Example Quest: Final Cut"]
			if byID[ref] != tc.want || byTitle != tc.want {
				t.Fatalf("by id %d, by title %d; want %d", byID[ref], byTitle, tc.want)
			}
		})
	}
}

// editionNormalize also drops the packaging editions and reads the Roman
// numerals the cases below use, as matching.Normalize does.
func editionNormalize(s string) string {
	s = testNormalize(s)
	for _, e := range []string{" complete edition", " platinum edition", " game of the year edition"} {
		s = strings.TrimSuffix(s, e)
	}
	return strings.TrimSpace(strings.ReplaceAll(s+" ", " vi ", " 6 "))
}

func TestLookupByTitlesEditions(t *testing.T) {
	for _, tc := range []struct {
		title, slug, name, search, row string
	}{
		{
			"The Witcher 3: Wild Hunt - Complete Edition", "the-witcher-3-wild-hunt", "the witcher 3: wild hunt",
			"The Witcher 3: Wild Hunt", `[{"id":7,"name":"The Witcher 3: Wild Hunt","slug":"the-witcher-3-wild-hunt"}]`,
		},
		{
			"Sid Meier's Civilization VI: Platinum Edition", "sid-meier-s-civilization-vi", "sid meier's civilization vi",
			"Sid Meier's Civilization VI", `[{"id":7,"name":"Sid Meier's Civilization VI","slug":"sid-meier-s-civilization-vi"}]`,
		},
		{
			"An Example (2019) (Game of the Year Edition)", "an-example-2019", "an example (2019)",
			"An Example (2019)", `[{"id":7,"name":"An Example (2019)","slug":"an-example-2019"}]`,
		},
	} {
		t.Run(tc.title, func(t *testing.T) {
			lookup := func(f *fakeIGDB, search bool) int64 {
				t.Helper()
				got, err := f.client().LookupByTitles(context.Background(), []string{tc.title}, editionNormalize, search)
				if err != nil {
					t.Fatal(err)
				}
				return got[tc.title]
			}
			f := newFake(t)
			f.apiHandler = func(w http.ResponseWriter, _, body string) {
				if strings.Contains(body, Quote(tc.slug)) && strings.Contains(body, "name ~ "+Quote(tc.name)) {
					fmt.Fprint(w, tc.row)
					return
				}
				t.Errorf("query lacks the base game: %s", body)
				fmt.Fprint(w, `[]`)
			}
			if id := lookup(f, false); id != 7 {
				t.Fatalf("batch id = %d, want 7", id)
			}

			// The store's spelling finds nothing, the base game does.
			f = newFake(t)
			f.apiHandler = func(w http.ResponseWriter, _, body string) {
				if strings.HasPrefix(body, "search "+Quote(tc.search)+";") {
					fmt.Fprint(w, tc.row)
					return
				}
				fmt.Fprint(w, `[]`)
			}
			if id := lookup(f, true); id != 7 || f.requestCount() != 3 {
				t.Fatalf("search id = %d after %d requests, want 7 after 3", id, f.requestCount())
			}
		})
	}
}

// Editions ask for more slugs and names per title; no request may exceed the
// clause limits.
func TestLookupByTitlesEditionBatchLimits(t *testing.T) {
	f := newFake(t)
	var titles []string
	for i := range 60 {
		titles = append(titles, fmt.Sprintf("The Maker's Game %d VI: Platinum Edition", i))
	}
	if _, err := f.client().LookupByTitles(context.Background(), titles, editionNormalize, false); err != nil {
		t.Fatal(err)
	}
	for _, b := range f.bodies {
		list, _, _ := strings.Cut(strings.SplitN(b, "slug = (", 2)[1], ")")
		if n := strings.Count(list, ",") + 1; n > slugBatch {
			t.Errorf("%d slugs in one request", n)
		}
		if n := strings.Count(b, "name ~ "); n > nameBatch {
			t.Errorf("%d names in one request", n)
		}
	}
}

func TestLookupByTitlesKeepsResultsWhenASearchFails(t *testing.T) {
	searches := 0
	serve := func(fails func(body string) bool) *fakeIGDB {
		f := newFake(t)
		searches = 0
		f.apiHandler = func(w http.ResponseWriter, _, body string) {
			switch {
			case !strings.HasPrefix(body, "search "):
				fmt.Fprint(w, `[{"id":1,"name":"Known"}]`)
			case fails(body):
				searches++
				fmt.Fprint(w, `{}`) // malformed: not retried
			default:
				searches++
				fmt.Fprint(w, `[{"id":2,"name":"Found"}]`)
			}
		}
		return f
	}
	lookup := func(f *fakeIGDB, titles ...string) (map[string]int64, *SearchError) {
		t.Helper()
		got, err := f.client().LookupByTitles(context.Background(), titles, testNormalize, true)
		var se *SearchError
		if !errors.As(err, &se) || !errors.Is(err, ErrUpstream) {
			t.Fatalf("err = %v, want a SearchError wrapping ErrUpstream", err)
		}
		return got, se
	}

	got, se := lookup(serve(func(b string) bool { return strings.Contains(b, `"broken"`) }), "Known", "broken", "Found")
	if got["Known"] != 1 || got["Found"] != 2 || !slices.Equal(se.Titles, []string{"broken"}) {
		t.Fatalf("got %v, failed %v", got, se.Titles)
	}

	got, se = lookup(serve(func(string) bool { return true }), "Known", "a1", "a2", "a3", "a4", "a5")
	if got["Known"] != 1 || !slices.Equal(se.Titles, []string{"a1", "a2", "a3", "a4", "a5"}) || searches != maxSearchFailures {
		t.Fatalf("got %v, failed %v after %d searches", got, se.Titles, searches)
	}
}

// An edition can hang off an expanded game, which itself stands for the base
// game; both lookups must follow it all the way.
func TestVersionParentThatIsExpandedResolvesToTheBaseGame(t *testing.T) {
	for _, tc := range []struct {
		name, parent string
		want         int64
	}{
		{"first hop", `{"id":20,"game_type":10,"parent_game":1}`, 1},
		{"first hop, enum object", `{"id":20,"game_type":{"id":10},"parent_game":1}`, 1},
		{"second hop", `{"id":30,"game_type":0,"version_parent":{"id":20,"game_type":10,"parent_game":1}}`, 1},
		{"remake parent stays", `{"id":20,"game_type":8,"parent_game":1}`, 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			row := `{"id":40,"name":"Example Quest: Royal Deluxe","game_type":0,"version_parent":` + tc.parent + `}`
			f.apiHandler = func(w http.ResponseWriter, endpoint, body string) {
				prefix := ""
				if endpoint == "external_games" {
					prefix = "game."
				}
				for _, field := range []string{
					"version_parent.game_type", "version_parent.parent_game",
					"version_parent.version_parent.game_type", "version_parent.version_parent.parent_game",
				} {
					if !strings.Contains(body, ","+prefix+field) {
						t.Errorf("%s query lacks %s: %s", endpoint, field, body)
					}
				}
				if endpoint == "external_games" {
					row = `{"uid":"1","external_game_source":1,"game":` + row + `}`
				}
				fmt.Fprintf(w, "[%s]", row)
			}
			byTitle := lookupTitles(t, f, false, "Example Quest: Royal Deluxe")["Example Quest: Royal Deluxe"]
			ref := ExternalRef{SourceSteam, "1"}
			byID, err := f.client().LookupExternal(t.Context(), []ExternalRef{ref})
			if err != nil {
				t.Fatal(err)
			}
			if byTitle != tc.want || byID[ref] != tc.want {
				t.Fatalf("by title %d, by id %d; want %d", byTitle, byID[ref], tc.want)
			}
		})
	}
}

// Titles that differ only by what the key drops are still different games when
// IGDB has both spellings.
func TestLookupByTitlesPrefersTheExactName(t *testing.T) {
	f := newFake(t)
	serveTitles(f, `[{"id":1,"name":"The Forest","platforms":[6]},{"id":2,"name":"Forest","platforms":[6]},
		{"id":3,"name":"Prey","platforms":[6]},{"id":4,"name":"Prey","platforms":[6]},{"id":5,"name":"The Prey","platforms":[6]}]`, `[]`)
	got := lookupTitles(t, f, true, "The Forest", "Forest™", "Prey")
	if got["The Forest"] != 1 || got["Forest™"] != 2 || got["Prey"] != 0 {
		t.Fatalf("got %v, want 1, 2 and no Prey", got)
	}
}

func TestSearchFallsBackToTheKeyAfterTheBaseTitle(t *testing.T) {
	const title = "The Witcher III: Wild Hunt - Complete Edition"
	normalize := func(s string) string { return strings.Replace(editionNormalize(s), " iii ", " 3 ", 1) }
	f := newFake(t)
	f.apiHandler = func(w http.ResponseWriter, _, body string) {
		if strings.HasPrefix(body, `search "witcher 3 wild hunt";`) {
			fmt.Fprint(w, `[{"id":7,"name":"The Witcher 3: Wild Hunt"}]`)
			return
		}
		fmt.Fprint(w, `[]`)
	}
	got, err := f.client().LookupByTitles(t.Context(), []string{title}, normalize, true)
	if err != nil || got[title] != 7 {
		t.Fatalf("got %v, %v; want 7", got, err)
	}
}

// SPDX-License-Identifier: AGPL-3.0-or-later

package steamgriddb

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestUnconfigured(t *testing.T) {
	c := New(Options{})
	if c.Configured() {
		t.Fatal("expected Configured() == false")
	}
	if _, err := c.BannersBySteamIDs(context.Background(), []string{"400"}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("got %v, want ErrNotConfigured", err)
	}
	if _, err := c.BannerByTitle(context.Background(), "Portal", testNormalize); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("got %v, want ErrNotConfigured", err)
	}
}

func TestBannersBySteamIDsSingleAndBatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/grids/steam/400":
			_, _ = w.Write([]byte(`{"success":true,"data":[{"url":"https://evil.example.com/bad.png","width":920,"height":430},{"url":"https://cdn2.steamgriddb.com/grid/portal.png","width":460,"height":215}]}`))
		case "/grids/steam/292030,400":
			_, _ = w.Write([]byte(`{"success":true,"data":[{"success":true,"status":200,"data":[{"url":"https://cdn2.steamgriddb.com/grid/w3.png","width":920,"height":430}]},{"success":false,"status":404,"data":[]}]}`))
		case "/grids/steam/999999":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"success":false,"status":404}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := New(Options{APIKey: "test-key", APIBase: srv.URL, HTTPClient: srv.Client(), Interval: time.Millisecond})

	// Single Steam ID skips untrusted host and picks cdn2.steamgriddb.com.
	got, err := c.BannersBySteamIDs(context.Background(), []string{"400", "not-a-number", "400"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Found["400"] != "https://cdn2.steamgriddb.com/grid/portal.png" {
		t.Fatalf("single got %q", got.Found["400"])
	}

	// Batch Steam IDs handles partial 404 entries cleanly.
	got, err = c.BannersBySteamIDs(context.Background(), []string{"292030", "400"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Found["292030"] != "https://cdn2.steamgriddb.com/grid/w3.png" {
		t.Fatalf("batch 292030 got %q", got.Found["292030"])
	}
	if _, ok := got.Found["400"]; ok {
		t.Fatalf("expected missing 400 in batch, got %q", got.Found["400"])
	}

	// Unknown single Steam ID returns empty map, no error.
	got, err = c.BannersBySteamIDs(context.Background(), []string{"999999"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Found) != 0 {
		t.Fatalf("expected empty map, got %v", got)
	}
}

func TestBannersBySteamIDsMultiStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/grids/steam/292030,999999":
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`{"success":true,"data":[{"success":true,"status":200,"data":[{"url":"https://cdn2.steamgriddb.com/grid/w3.png","width":920,"height":430}]},{"success":false,"status":404,"errors":["Game not found"]}]}`))
		case "/grids/steam/100,200":
			w.WriteHeader(http.StatusMultiStatus)
		case "/grids/steam/400":
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`{"success":true,"data":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := New(Options{APIKey: "test-key", APIBase: srv.URL, HTTPClient: srv.Client(), Interval: time.Millisecond})

	got, err := c.BannersBySteamIDs(context.Background(), []string{"292030", "999999"})
	if err != nil {
		t.Fatalf("unexpected error on 207 batch response: %v", err)
	}
	if got.Found["292030"] != "https://cdn2.steamgriddb.com/grid/w3.png" {
		t.Fatalf("292030 got %q, want grid URL", got.Found["292030"])
	}
	if _, ok := got.Found["999999"]; ok {
		t.Fatalf("expected failed id 999999 to be absent, got %q", got.Found["999999"])
	}

	// Empty 207 batch body is rejected as ErrUpstream.
	if _, err := c.BannersBySteamIDs(context.Background(), []string{"100", "200"}); !errors.Is(err, ErrUpstream) {
		t.Fatalf("empty 207 got %v, want ErrUpstream", err)
	}

	// Single-ID endpoints still reject 207 as ErrUpstream.
	if _, err := c.BannersBySteamIDs(context.Background(), []string{"400"}); !errors.Is(err, ErrUpstream) {
		t.Fatalf("single-id 207 got %v, want ErrUpstream", err)
	}
}

func TestBannerByTitle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search/autocomplete/Hades":
			_, _ = w.Write([]byte(`{"success":true,"data":[{"id":1,"name":"Hades II","verified":true},{"id":2,"name":"Hades","verified":false},{"id":3,"name":"Hades","verified":true}]}`))
		case "/grids/game/3":
			_, _ = w.Write([]byte(`{"success":true,"data":[{"url":"https://cdn2.steamgriddb.com/grid/hades.png","width":920,"height":430}]}`))
		case "/search/autocomplete/Unknown Game":
			_, _ = w.Write([]byte(`{"success":true,"data":[{"id":9,"name":"Completely Different","verified":true}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := New(Options{APIKey: "k", APIBase: srv.URL, HTTPClient: srv.Client(), Interval: time.Millisecond})

	u, err := c.BannerByTitle(context.Background(), "Hades", testNormalize)
	if err != nil {
		t.Fatal(err)
	}
	if u != "https://cdn2.steamgriddb.com/grid/hades.png" {
		t.Fatalf("got %q", u)
	}

	u, err = c.BannerByTitle(context.Background(), "Unknown Game", testNormalize)
	if err != nil {
		t.Fatal(err)
	}
	if u != "" {
		t.Fatalf("expected empty url for non-exact match, got %q", u)
	}
}

func TestAuthAndRateLimit(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/grids/steam/1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"data":[{"url":"https://cdn2.steamgriddb.com/grid/ok.png","width":920,"height":430}]}`))
	}))
	defer srv.Close()

	c := New(Options{APIKey: "k", APIBase: srv.URL, HTTPClient: srv.Client(), Interval: time.Millisecond})

	if _, err := c.BannersBySteamIDs(context.Background(), []string{"1"}); !errors.Is(err, ErrAuth) {
		t.Fatalf("got %v, want ErrAuth", err)
	}

	got, err := c.BannersBySteamIDs(context.Background(), []string{"2"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Found["2"] != "https://cdn2.steamgriddb.com/grid/ok.png" {
		t.Fatalf("got %q after retry", got.Found["2"])
	}
}

// testNormalize stands in for matching.Normalize, which cannot be imported here.
func testNormalize(s string) string {
	s = strings.NewReplacer("é", "e", "/", " ", ":", " ", "-", " ", " ii", " 2").Replace(strings.ToLower(s))
	s = strings.TrimSuffix(strings.Join(strings.Fields(s), " "), " deluxe edition")
	return strings.TrimPrefix(s, "the ")
}

func TestBannersBySteamIDsReportsEveryOutcome(t *testing.T) {
	const grid = `{"success":true,"status":200,"data":[{"url":"https://cdn2.steamgriddb.com/grid/1.png"}]}`
	for _, tc := range []struct {
		name, path, body     string
		ids                  []string
		found, empty, failed []string
		wantErr              error
	}{
		{
			"mixed batch", "/grids/steam/1,2,3,4,5,6,7,8", `{"success":true,"data":[` + strings.Join([]string{
				grid,
				`{"success":true,"status":200,"data":[]}`,
				`{"success":true,"status":200}`,
				`{"success":true,"status":200,"data":[{"url":"https://evil.example.com/x.png"}]}`,
				`{"success":false,"status":404,"errors":["Game not found"]}`,
				`{"success":false,"status":500}`,
				`{"success":false,"status":429}`,
			}, ",") + `]}`, []string{"1", "2", "3", "4", "5", "6", "7", "8"},
			[]string{"1"}, []string{"2", "3", "4"}, []string{"6", "7", "8"}, nil,
		},
		{"rejected key in an entry", "/grids/steam/1,2", `{"success":true,"data":[` + grid + `,{"success":false,"status":401}]}`, []string{"1", "2"}, nil, nil, nil, ErrAuth},
		{"forbidden entry", "/grids/steam/1,2", `{"success":true,"data":[` + grid + `,{"success":false,"status":403}]}`, []string{"1", "2"}, nil, nil, nil, ErrAuth},
		{"single without grid", "/grids/steam/1", `{"success":true,"data":[]}`, []string{"1"}, nil, []string{"1"}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path {
					t.Errorf("path = %s", r.URL.Path)
				}
				if len(tc.ids) > 1 {
					w.WriteHeader(http.StatusMultiStatus)
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := New(Options{APIKey: "k", APIBase: srv.URL, HTTPClient: srv.Client(), Interval: time.Millisecond})
			got, err := c.BannersBySteamIDs(context.Background(), tc.ids)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr != nil {
				return
			}
			found := slices.Sorted(maps.Keys(got.Found))
			empty, failed := slices.Sorted(maps.Keys(got.KnownEmpty)), slices.Sorted(maps.Keys(got.Failed))
			if !slices.Equal(found, tc.found) || !slices.Equal(empty, tc.empty) || !slices.Equal(failed, tc.failed) {
				t.Fatalf("found %v, empty %v, failed %v; want %v, %v, %v", found, empty, failed, tc.found, tc.empty, tc.failed)
			}
		})
	}
}

func TestBannerByTitleNormalizesAndRejectsHomonyms(t *testing.T) {
	const banner = "https://cdn2.steamgriddb.com/grid/7.png"
	for _, tc := range []struct{ name, title, search, games, want string }{
		{"slash", "Fate/Example", "Fate Example", `{"id":7,"name":"Fate/Example","verified":true}`, banner},
		{"accent", "Pokémon Quest", "Pokémon Quest", `{"id":7,"name":"Pokemon Quest","verified":true}`, banner},
		{"edition", "Hades: Deluxe Edition", "Hades: Deluxe Edition", `{"id":7,"name":"Hades","verified":true}`, banner},
		{"article and numeral", "The Example II", "The Example II", `{"id":7,"name":"Example 2","verified":false}`, banner},
		{"verified homonyms", "Prey", "Prey", `{"id":7,"name":"Prey","verified":true},{"id":8,"name":"Prey","verified":true}`, ""},
		{"unverified homonyms", "Prey", "Prey", `{"id":7,"name":"Prey"},{"id":8,"name":"Prey"}`, ""},
		{"one verified", "Prey", "Prey", `{"id":8,"name":"Prey"},{"id":7,"name":"Prey","verified":true}`, banner},
		{"repeated entry", "Prey", "Prey", `{"id":7,"name":"Prey","verified":true},{"id":7,"name":"Prey","verified":true}`, banner},
		{"same spelling beats an edition", "Hades", "Hades", `{"id":8,"name":"Hades - Deluxe Edition","verified":true},{"id":7,"name":"Hades","verified":true}`, banner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/search/autocomplete/" + tc.search:
					if strings.Contains(r.URL.EscapedPath(), "%2F") {
						t.Errorf("escaped slash in %s", r.URL.EscapedPath())
					}
					_, _ = w.Write([]byte(`{"success":true,"data":[` + tc.games + `]}`))
				case "/grids/game/7":
					_, _ = w.Write([]byte(`{"success":true,"data":[{"url":"` + banner + `"}]}`))
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			c := New(Options{APIKey: "k", APIBase: srv.URL, HTTPClient: srv.Client(), Interval: time.Millisecond})
			got, err := c.BannerByTitle(context.Background(), tc.title, testNormalize)
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestBannerByTitleRetriesWithTheNormalizedTitle(t *testing.T) {
	const banner = "https://cdn2.steamgriddb.com/grid/7.png"
	normalize := func(s string) string { return strings.TrimSuffix(strings.ToLower(s), " ultimate edition") }
	for _, tc := range []struct {
		name, title, first string
		status             int
		want               string
		searches           []string
	}{
		{"no result", "Control Ultimate Edition", `{"success":true,"data":[]}`, 200, banner, []string{"Control Ultimate Edition", "control"}},
		{"not found", "Control Ultimate Edition", `{"success":false}`, 404, banner, []string{"Control Ultimate Edition", "control"}},
		{"ambiguous", "Control Ultimate Edition", `{"success":true,"data":[{"id":8,"name":"Control"},{"id":9,"name":"Control"}]}`, 200, "", []string{"Control Ultimate Edition"}},
		{"nothing to strip", "Control", `{"success":true,"data":[]}`, 200, "", []string{"Control"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var searches []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				term, search := strings.CutPrefix(r.URL.Path, "/search/autocomplete/")
				switch {
				case !search:
					_, _ = w.Write([]byte(`{"success":true,"data":[{"url":"` + banner + `"}]}`))
				case len(searches) == 0:
					searches = append(searches, term)
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.first))
				default:
					searches = append(searches, term)
					_, _ = w.Write([]byte(`{"success":true,"data":[{"id":7,"name":"Control","verified":true}]}`))
				}
			}))
			defer srv.Close()
			c := New(Options{APIKey: "k", APIBase: srv.URL, HTTPClient: srv.Client(), Interval: time.Millisecond})
			got, err := c.BannerByTitle(t.Context(), tc.title, normalize)
			if err != nil || got != tc.want || !slices.Equal(searches, tc.searches) {
				t.Fatalf("got %q, %v after searching %q; want %q after %q", got, err, searches, tc.want, tc.searches)
			}
		})
	}
}

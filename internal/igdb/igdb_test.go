// SPDX-License-Identifier: AGPL-3.0-or-later

package igdb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testID     = "test-client-id"
	testSecret = "test-client-secret"
)

// fakeIGDB serves the Twitch token endpoint and the IGDB API from one server.
type fakeIGDB struct {
	t   *testing.T
	srv *httptest.Server

	mu         sync.Mutex
	tokens     int      // tokens issued
	validToken string   // the only token the API accepts
	expiresIn  int      // seconds reported for new tokens
	bodies     []string // API request bodies, in arrival order
	starts     []time.Time
	apiHandler func(w http.ResponseWriter, endpoint, body string)
	inflight   atomic.Int32
	maxInfl    atomic.Int32
	delay      time.Duration
	rejectAll  bool
}

func newFake(t *testing.T) *fakeIGDB {
	t.Helper()
	f := &fakeIGDB{t: t, expiresIn: 3600}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		if r.PostForm.Get("client_id") != testID || r.PostForm.Get("client_secret") != testSecret || r.PostForm.Get("grant_type") != "client_credentials" {
			http.Error(w, `{"status":400,"message":"invalid client"}`, http.StatusBadRequest)
			return
		}
		if r.URL.RawQuery != "" {
			t.Errorf("token request leaks parameters in the URL: %q", r.URL.RawQuery)
		}
		f.mu.Lock()
		f.tokens++
		f.validToken = fmt.Sprintf("tok-%d", f.tokens)
		tok, exp := f.validToken, f.expiresIn
		f.mu.Unlock()
		fmt.Fprintf(w, `{"access_token":%q,"expires_in":%d,"token_type":"bearer"}`, tok, exp)
	})
	mux.HandleFunc("POST /v4/{endpoint}", func(w http.ResponseWriter, r *http.Request) {
		n := f.inflight.Add(1)
		defer f.inflight.Add(-1)
		for {
			m := f.maxInfl.Load()
			if n <= m || f.maxInfl.CompareAndSwap(m, n) {
				break
			}
		}
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.bodies = append(f.bodies, string(b))
		f.starts = append(f.starts, time.Now())
		valid, h, d, rej := f.validToken, f.apiHandler, f.delay, f.rejectAll
		f.mu.Unlock()
		if r.Header.Get("Client-ID") != testID {
			http.Error(w, "no", http.StatusBadRequest)
			return
		}
		if rej || valid == "" || r.Header.Get("Authorization") != "Bearer "+valid {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if d > 0 {
			time.Sleep(d)
		}
		if h == nil {
			fmt.Fprint(w, "[]")
			return
		}
		h(w, r.PathValue("endpoint"), string(b))
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIGDB) client(opts ...func(*Options)) *Client {
	o := Options{
		ClientID: testID, ClientSecret: testSecret,
		APIBase: f.srv.URL + "/v4", TokenURL: f.srv.URL + "/oauth2/token",
		Interval: time.Millisecond,
	}
	for _, fn := range opts {
		fn(&o)
	}
	return New(o)
}

func (f *fakeIGDB) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bodies)
}

func TestNotConfigured(t *testing.T) {
	c := New(Options{})
	if c.Configured() {
		t.Fatal("empty credentials must not be configured")
	}
	if _, err := c.LookupExternal(context.Background(), []ExternalRef{{SourceSteam, "1"}}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("LookupExternal err = %v, want ErrNotConfigured", err)
	}
	if _, err := c.Games(context.Background(), []int64{1}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("Games err = %v, want ErrNotConfigured", err)
	}
	if _, err := c.LookupByTitles(context.Background(), []string{"x"}, strings.ToLower, true); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("LookupByTitles err = %v, want ErrNotConfigured", err)
	}
	var nilClient *Client
	if nilClient.Configured() {
		t.Fatal("nil client must not be configured")
	}
}

func TestTokenIsCachedAndRefreshedBeforeExpiry(t *testing.T) {
	f := newFake(t)
	f.expiresIn = 3600
	now := time.Unix(1_700_000_000, 0)
	var mu sync.Mutex
	c := f.client(func(o *Options) {
		o.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	})
	ctx := context.Background()
	for range 3 {
		if _, err := c.LookupExternal(ctx, []ExternalRef{{SourceSteam, "620"}}); err != nil {
			t.Fatal(err)
		}
	}
	if f.tokens != 1 {
		t.Fatalf("tokens issued = %d, want 1 (cached)", f.tokens)
	}
	// Within the safety margin of the expiry the token is renewed.
	mu.Lock()
	now = now.Add(time.Hour - time.Minute)
	mu.Unlock()
	if _, err := c.LookupExternal(ctx, []ExternalRef{{SourceSteam, "620"}}); err != nil {
		t.Fatal(err)
	}
	if f.tokens != 2 {
		t.Fatalf("tokens issued = %d, want 2 (refreshed before expiry)", f.tokens)
	}
}

func TestTokenRefreshedOnceOn401(t *testing.T) {
	f := newFake(t)
	c := f.client()
	ctx := context.Background()
	if _, err := c.LookupExternal(ctx, []ExternalRef{{SourceSteam, "620"}}); err != nil {
		t.Fatal(err)
	}
	// IGDB revokes the token behind the client's back.
	f.mu.Lock()
	f.validToken = "revoked-elsewhere"
	f.mu.Unlock()
	if _, err := c.LookupExternal(ctx, []ExternalRef{{SourceSteam, "620"}}); err != nil {
		t.Fatalf("a 401 must trigger one token refresh and a retry: %v", err)
	}
	if f.tokens != 2 {
		t.Fatalf("tokens issued = %d, want 2", f.tokens)
	}
}

func TestRepeated401IsAuthError(t *testing.T) {
	f := newFake(t)
	f.mu.Lock()
	f.rejectAll = true
	f.mu.Unlock()
	_, err := f.client().LookupExternal(context.Background(), []ExternalRef{{SourceSteam, "620"}})
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
	if f.tokens != 2 {
		t.Fatalf("tokens issued = %d, want exactly one refresh attempt", f.tokens)
	}
}

func TestBadCredentialsAreAuthError(t *testing.T) {
	f := newFake(t)
	c := f.client(func(o *Options) { o.ClientSecret = "wrong" })
	_, err := c.Games(context.Background(), []int64{1})
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
	if strings.Contains(err.Error(), "wrong") || strings.Contains(err.Error(), testID) {
		t.Fatalf("error leaks credentials: %v", err)
	}
}

func TestLookupBatchesPerSource(t *testing.T) {
	f := newFake(t)
	var refs []ExternalRef
	for i := range 120 {
		refs = append(refs, ExternalRef{SourceSteam, fmt.Sprint(1000 + i)})
	}
	refs = append(refs, ExternalRef{SourceGOG, "1207664643"}, ExternalRef{SourceGOG, "1207664643"} /* duplicate */)
	f.apiHandler = func(w http.ResponseWriter, endpoint, body string) {
		if endpoint != "external_games" {
			t.Errorf("endpoint = %q", endpoint)
		}
		switch {
		case strings.Contains(body, "external_game_source = 5 "):
			fmt.Fprint(w, `[{"uid":"1207664643","external_game_source":5,"game":{"id":42}}]`)
		case strings.Contains(body, `"1000"`):
			fmt.Fprint(w, `[{"uid":"1000","external_game_source":1,"game":{"id":7}}]`)
		default:
			fmt.Fprint(w, `[]`)
		}
	}
	got, err := f.client().LookupExternal(context.Background(), refs)
	if err != nil {
		t.Fatal(err)
	}
	if n := f.requestCount(); n != 4 { // 3 Steam batches of <= 50 + 1 GOG
		t.Fatalf("API requests = %d, want 4", n)
	}
	if got[ExternalRef{SourceGOG, "1207664643"}] != 42 || got[ExternalRef{SourceSteam, "1000"}] != 7 || len(got) != 2 {
		t.Fatalf("result = %v", got)
	}
	for _, b := range f.bodies {
		if !strings.Contains(b, "limit 500;") || !strings.Contains(b, "game != null") {
			t.Errorf("query lacks limit or null guard: %s", b)
		}
	}
}

func TestLookupPrefersParentAndLowestID(t *testing.T) {
	f := newFake(t)
	f.apiHandler = func(w http.ResponseWriter, _, _ string) {
		fmt.Fprint(w, `[
			{"uid":"a","external_game_source":1,"game":{"id":900,"version_parent":50}},
			{"uid":"b","external_game_source":1,"game":{"id":30}},
			{"uid":"b","external_game_source":1,"game":{"id":20}},
			{"uid":"zzz-unasked","external_game_source":1,"game":{"id":5}},
			{"uid":"c","external_game_source":99,"game":{"id":6}},
			{"uid":"d","external_game_source":1,"game":null}
		]`)
	}
	refs := []ExternalRef{{1, "a"}, {1, "b"}, {1, "c"}, {1, "d"}}
	got, err := f.client().LookupExternal(context.Background(), refs)
	if err != nil {
		t.Fatal(err)
	}
	want := map[ExternalRef]int64{{1, "a"}: 50, {1, "b"}: 20}
	if len(got) != len(want) || got[ExternalRef{1, "a"}] != 50 || got[ExternalRef{1, "b"}] != 20 {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestQuoteEscapes(t *testing.T) {
	cases := map[string]string{
		`plain`:             `"plain"`,
		`a"b`:               `"a\"b"`,
		`a\b`:               `"a\\b"`,
		`x"); fields *; "`:  `"x\"); fields *; \""`,
		"line\nbreak\r\x00": `"linebreak"`,
		`quote\"`:           `"quote\\\""`,
	}
	for in, want := range cases {
		if got := Quote(in); got != want {
			t.Errorf("Quote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestLookupEscapesInjectionInUID(t *testing.T) {
	f := newFake(t)
	evil := `x"; fields *; where id = 1; "`
	if _, err := f.client().LookupExternal(context.Background(), []ExternalRef{{SourceSteam, evil}}); err != nil {
		t.Fatal(err)
	}
	if len(f.bodies) != 1 {
		t.Fatalf("requests = %d", len(f.bodies))
	}
	b := f.bodies[0]
	if !strings.Contains(b, `uid = ("x\"; fields *; where id = 1; \"")`) {
		t.Fatalf("uid was not escaped: %s", b)
	}
	// An id with a control character is dropped, not sent.
	f.bodies = nil
	if _, err := f.client().LookupExternal(context.Background(), []ExternalRef{{SourceSteam, "1\n2"}, {SourceSteam, ""}, {0, "5"}}); err != nil {
		t.Fatal(err)
	}
	if len(f.bodies) != 0 {
		t.Fatalf("invalid refs must not reach IGDB: %v", f.bodies)
	}
}

func TestGamesParsesMetadataAndImages(t *testing.T) {
	f := newFake(t)
	f.apiHandler = func(w http.ResponseWriter, endpoint, body string) {
		if endpoint != "games" || !strings.Contains(body, "where id = (113112,1942);") {
			t.Errorf("unexpected request %s: %s", endpoint, body)
		}
		for _, field := range []string{"total_rating_count", "aggregated_rating_count", "hypes", "age_ratings"} {
			if !strings.Contains(body, field) {
				t.Errorf("games query missing %s: %s", field, body)
			}
		}
		fmt.Fprint(w, `[
		 {"id":113112,"name":"Example Hero","slug":"example-hero","summary":" A summary. ","first_release_date":1600300800,
		  "genres":[{"name":"Adventure"},{"name":"Indie"}],"cover":{"image_id":"co1abc"},
		  "artworks":[{"image_id":"ar0port","width":600,"height":900},{"image_id":"ar1xyz","width":1920,"height":1080},{"image_id":"../evil"}],"screenshots":[{"image_id":"sc1aaa"}],
		  "total_rating_count":42,"aggregated_rating_count":5,"hypes":3,"age_ratings":[101,102]},
		 {"id":1942,"name":"Shots Only","screenshots":[{"image_id":"sc2bbb"}],"total_rating_count":-1},
		 {"id":999,"name":"Not requested"}
		]`)
	}
	got, err := f.client().Games(context.Background(), []int64{113112, 1942, 1942, 0, -3})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("games = %d, want 2 (unrequested row dropped)", len(got))
	}
	g := got[113112]
	if g.Name != "Example Hero" || g.Summary != "A summary." || len(g.Genres) != 2 || g.ReleaseDate() != "2020-09-17" {
		t.Fatalf("game = %+v", g)
	}
	if g.TotalRatingCount != 42 || g.AggregatedRatingCount != 5 || g.Hypes != 3 || g.AgeRatingsCount != 2 {
		t.Fatalf("recognition counts = %+v", g)
	}
	if g.CoverURL() != "https://images.igdb.com/igdb/image/upload/t_cover_big_2x/co1abc.jpg" {
		t.Errorf("cover = %s", g.CoverURL())
	}
	if g.HeroURL() != "https://images.igdb.com/igdb/image/upload/t_1080p/ar1xyz.jpg" {
		t.Errorf("hero = %s", g.HeroURL())
	}
	if len(g.ArtworkImageIDs) != 1 {
		t.Errorf("invalid image id was kept: %v", g.ArtworkImageIDs)
	}
	s := got[1942]
	if s.CoverURL() != "" || s.HeroURL() != "https://images.igdb.com/igdb/image/upload/t_1080p/sc2bbb.jpg" || s.ReleaseDate() != "" {
		t.Errorf("screenshot fallback / empty cover failed: %+v", s)
	}
	if s.TotalRatingCount != 0 || s.AggregatedRatingCount != 0 || s.Hypes != 0 || s.AgeRatingsCount != 0 {
		t.Errorf("zero/clamped recognition counts failed: %+v", s)
	}
}

func TestGamesBatches(t *testing.T) {
	f := newFake(t)
	ids := make([]int64, 250)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	if _, err := f.client().Games(context.Background(), ids); err != nil {
		t.Fatal(err)
	}
	if n := f.requestCount(); n != 3 {
		t.Fatalf("requests = %d, want 3 batches of <= 100", n)
	}
}

func TestRateLimitSpacesRequests(t *testing.T) {
	f := newFake(t)
	const gap = 40 * time.Millisecond
	c := f.client(func(o *Options) { o.Interval = gap })
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if _, err := c.Games(context.Background(), []int64{1}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	f.mu.Lock()
	starts := append([]time.Time(nil), f.starts...)
	f.mu.Unlock()
	if len(starts) != 6 {
		t.Fatalf("requests = %d", len(starts))
	}
	span := starts[len(starts)-1].Sub(starts[0])
	if span < 5*gap-gap/2 { // 6 requests need at least 5 gaps (some slack for scheduling)
		t.Fatalf("6 requests started within %v; the limiter must space them by %v", span, gap)
	}
}

func TestInFlightCap(t *testing.T) {
	f := newFake(t)
	f.delay = 60 * time.Millisecond
	c := f.client(func(o *Options) { o.MaxInFlight = 2; o.Interval = time.Millisecond })
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() { _, _ = c.Games(context.Background(), []int64{1}) })
	}
	wg.Wait()
	if m := f.maxInfl.Load(); m > 2 {
		t.Fatalf("max open requests = %d, want <= 2", m)
	}
}

func TestRateLimitedResponseRetriesOnceThenFails(t *testing.T) {
	f := newFake(t)
	var calls atomic.Int32
	f.apiHandler = func(w http.ResponseWriter, _, _ string) {
		calls.Add(1)
		http.Error(w, "slow down", http.StatusTooManyRequests)
	}
	c := f.client()
	start := time.Now()
	_, err := c.Games(context.Background(), []int64{1})
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2 (one retry)", calls.Load())
	}
	if time.Since(start) < rateLimitRetry/2 {
		t.Fatal("no backoff before the retry")
	}
}

func TestServerErrorIsUpstreamAndSafe(t *testing.T) {
	f := newFake(t)
	f.apiHandler = func(w http.ResponseWriter, _, _ string) {
		http.Error(w, "boom with secret "+testSecret, http.StatusInternalServerError)
	}
	_, err := f.client().Games(context.Background(), []int64{1})
	if !errors.Is(err, ErrUpstream) {
		t.Fatalf("err = %v, want ErrUpstream", err)
	}
	if strings.Contains(err.Error(), "boom") || strings.Contains(err.Error(), testSecret) {
		t.Fatalf("error carries the response body: %v", err)
	}
}

func TestServerErrorIsRetriedOnce(t *testing.T) {
	f := newFake(t)
	var calls atomic.Int32
	failures := int32(1)
	f.apiHandler = func(w http.ResponseWriter, _, _ string) {
		if calls.Add(1) <= failures {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `[{"id":1,"name":"One"}]`)
	}
	got, err := f.client().Games(context.Background(), []int64{1})
	if err != nil || got[1].Name != "One" || calls.Load() != 2 {
		t.Fatalf("got %v, %v after %d calls", got, err, calls.Load())
	}

	calls.Store(0)
	failures = 10
	if _, err := f.client().Games(context.Background(), []int64{1}); !errors.Is(err, ErrUpstream) || calls.Load() != 2 {
		t.Fatalf("permanent failure: %v after %d calls, want ErrUpstream after 2", err, calls.Load())
	}

	ctx, cancel := context.WithTimeout(context.Background(), serverErrorRetry/5)
	defer cancel()
	if _, err := f.client().Games(ctx, []int64{1}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the backoff to respect the context", err)
	}
}

func TestMalformedAndOversizedResponses(t *testing.T) {
	f := newFake(t)
	f.apiHandler = func(w http.ResponseWriter, _, _ string) { fmt.Fprint(w, `{"not":"an array"}`) }
	if _, err := f.client().Games(context.Background(), []int64{1}); !errors.Is(err, ErrUpstream) {
		t.Fatalf("malformed: err = %v", err)
	}
	f.apiHandler = func(w http.ResponseWriter, _, _ string) {
		_, _ = w.Write([]byte("["))
		chunk := strings.Repeat(" ", 1<<20)
		for range 9 {
			_, _ = w.Write([]byte(chunk))
		}
		_, _ = w.Write([]byte("]"))
	}
	if _, err := f.client().Games(context.Background(), []int64{1}); !errors.Is(err, ErrUpstream) {
		t.Fatalf("oversized: err = %v", err)
	}
}

func TestCrossOriginRedirectRefused(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Client-ID") != "" {
			leaked.Store(true)
		}
		fmt.Fprint(w, "[]")
	}))
	defer other.Close()
	f := newFake(t)
	f.apiHandler = func(w http.ResponseWriter, _, _ string) {
		w.Header().Set("Location", other.URL)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}
	_, err := f.client().Games(context.Background(), []int64{1})
	if !errors.Is(err, ErrUpstream) {
		t.Fatalf("err = %v, want ErrUpstream", err)
	}
	if leaked.Load() {
		t.Fatal("the Client-ID header followed a redirect to another origin")
	}
}

func TestContextCancelStopsWaiting(t *testing.T) {
	f := newFake(t)
	c := f.client(func(o *Options) { o.Interval = time.Hour })
	if _, err := c.Games(context.Background(), []int64{1}); err != nil { // takes the first slot
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Games(ctx, []int64{1})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("cancellation did not interrupt the rate-limit wait")
	}
}

func TestRefsFor(t *testing.T) {
	got := RefsFor(map[string]string{
		"steam": "620", "gog": " 1207664643 ", "amazon_product": "amzn1.adg.product.x", "amazon_asin": "B000000000",
		"epic_namespace": "ns", "epic_catalog_item": "ci", "epic_app_name": "app", "bad": "x",
	})
	want := []ExternalRef{
		{SourceSteam, "620"}, {SourceGOG, "1207664643"},
		{SourceAmazonADG, "amzn1.adg.product.x"}, {SourceAmazonLuna, "amzn1.adg.product.x"}, {SourceAmazon, "B000000000"},
	}
	if len(got) != len(want) {
		t.Fatalf("refs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("refs[%d] = %v, want %v", i, got[i], want[i])
		}
	}
	if len(RefsFor(nil)) != 0 || len(RefsFor(map[string]string{"steam": "  "})) != 0 {
		t.Fatal("empty ids must yield no refs")
	}
}

func TestGamesReportsTheSteamAppID(t *testing.T) {
	f := newFake(t)
	f.apiHandler = func(w http.ResponseWriter, _, body string) {
		if !strings.Contains(body, "external_games.external_game_source,external_games.uid") {
			t.Errorf("query lacks the external games: %s", body)
		}
		fmt.Fprint(w, `[
			{"id":1,"external_games":[{"id":9,"external_game_source":26,"uid":"555"},{"id":8,"external_game_source":1,"uid":"620"},{"id":7,"external_game_source":{"id":1},"uid":" 620 "}]},
			{"id":2,"external_games":[{"id":6,"external_game_source":1,"uid":"620"},{"id":5,"external_game_source":1,"uid":"621"}]},
			{"id":3,"external_games":[{"id":4,"external_game_source":1,"uid":"not-an-id"},{"id":3,"external_game_source":1,"uid":"123456789012345678901"},{"id":2,"external_game_source":1}]},
			{"id":4,"external_games":[{"id":1,"external_game_source":1,"uid":"sub/1"},{"id":10,"external_game_source":1,"uid":"30"}]},
			{"id":5}
		]`)
	}
	got, err := f.client().Games(t.Context(), []int64{1, 2, 3, 4, 5})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]string{1: "620", 2: "", 3: "", 4: "30", 5: ""} {
		if got[id].SteamAppID != want {
			t.Errorf("game %d: SteamAppID = %q, want %q", id, got[id].SteamAppID, want)
		}
	}
}

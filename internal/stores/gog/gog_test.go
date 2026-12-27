// SPDX-License-Identifier: AGPL-3.0-or-later

package gog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

var testNow = time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)

// fake is a stand-in for every GOG host. All fixtures are hand-written and
// anonymized.
type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex
	// token endpoint
	exchangeStatus int    // 0 = 200 with token_exchange.json
	refreshStatus  int    // 0 = 200 with token_refresh.json
	tokenError     string // body of a failing token call; "" = invalid_grant
	grants         []string
	codes          []string
	tokenQueries   []string
	// profile
	userDataStatus int
	usersStatus    int
	// library: page_token -> fixture file ("" = first page)
	pages     map[string]string
	pageFail  map[string]int // page_token -> HTTP status
	libBearer []string
	valid     map[string]bool // accepted access tokens
	// products
	productsFail  int
	productsBatch []int
	// gamesdb
	gamesDBFail  int
	gamesDBCalls []string
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{
		t: t,
		pages: map[string]string{
			"":     "releases_page1.json",
			"tok2": "releases_page2.json",
		},
		pageFail: map[string]int{},
		valid:    map[string]bool{"fake-access-1": true, "fake-access-2": true},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", f.handleToken)
	mux.HandleFunc("/userData.json", f.handleUserData)
	mux.HandleFunc("/users/", f.handleUsers)
	mux.HandleFunc("/users/{id}/releases", f.handleReleases)
	mux.HandleFunc("/products", f.handleProducts)
	mux.HandleFunc("/platforms/gog/external_releases/{id}", f.handleGamesDB)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) connector() *Connector {
	return New(Options{
		HTTPClient:     f.srv.Client(),
		AuthBaseURL:    f.srv.URL,
		EmbedBaseURL:   f.srv.URL,
		APIBaseURL:     f.srv.URL,
		LibraryBaseURL: f.srv.URL,
		GamesDBBaseURL: f.srv.URL,
		UsersBaseURL:   f.srv.URL,
		Now:            func() time.Time { return testNow },
	})
}

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return b
}

func (f *fake) writeJSON(w http.ResponseWriter, name string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(fixture(f.t, name))
}

func (f *fake) handleToken(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method != http.MethodPost {
		f.t.Errorf("token: method %s, want POST", r.Method)
	}
	f.tokenQueries = append(f.tokenQueries, r.URL.RawQuery)
	if err := r.ParseForm(); err != nil {
		f.t.Errorf("token: parse form: %v", err)
	}
	if r.PostForm.Get("client_id") != clientID || r.PostForm.Get("client_secret") != clientSecret {
		f.t.Errorf("token: client credentials missing from the body")
	}
	grant := r.PostForm.Get("grant_type")
	f.grants = append(f.grants, grant)
	status, file := f.exchangeStatus, "token_exchange.json"
	switch grant {
	case "authorization_code":
		f.codes = append(f.codes, r.PostForm.Get("code"))
		if r.PostForm.Get("redirect_uri") != redirectURI {
			f.t.Errorf("token: redirect_uri = %q", r.PostForm.Get("redirect_uri"))
		}
	case "refresh_token":
		status, file = f.refreshStatus, "token_refresh.json"
		if r.PostForm.Get("refresh_token") == "" {
			f.t.Errorf("token: refresh_token missing")
		}
	default:
		f.t.Errorf("token: unexpected grant %q", grant)
	}
	if status == 0 {
		f.writeJSON(w, file)
		return
	}
	body := f.tokenError
	if body == "" {
		body = `{"error":"invalid_grant","error_description":"secret-detail-should-not-leak"}`
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (f *fake) handleUserData(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.userDataStatus != 0 {
		w.WriteHeader(f.userDataStatus)
		return
	}
	f.writeJSON(w, "userdata.json")
}

func (f *fake) handleUsers(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/releases") {
		return
	}
	if f.usersStatus != 0 {
		w.WriteHeader(f.usersStatus)
		return
	}
	f.writeJSON(w, "users.json")
}

func (f *fake) handleReleases(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.libBearer = append(f.libBearer, bearer)
	if !f.valid[bearer] {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
		return
	}
	if r.PathValue("id") != "1000000000000001" {
		f.t.Errorf("releases: user id %q", r.PathValue("id"))
	}
	token := r.URL.Query().Get("page_token")
	if status := f.pageFail[token]; status != 0 {
		w.WriteHeader(status)
		return
	}
	name, ok := f.pages[token]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	f.writeJSON(w, name)
}

func (f *fake) handleProducts(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "" {
		f.t.Errorf("products: bearer token must not be sent to the products API")
	}
	if f.productsFail != 0 {
		w.WriteHeader(f.productsFail)
		return
	}
	ids := strings.Split(r.URL.Query().Get("ids"), ",")
	f.productsBatch = append(f.productsBatch, len(ids))
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var all []map[string]any
	if err := json.Unmarshal(fixture(f.t, "products.json"), &all); err != nil {
		f.t.Fatal(err)
	}
	out := []map[string]any{}
	for _, p := range all {
		if want[fmt.Sprint(int64(p["id"].(float64)))] {
			out = append(out, p)
		}
	}
	// Synthetic extras for the batching test: ids >= 5000 are generated.
	for id := range want {
		if n, err := strconv.Atoi(id); err == nil && n >= 5000 {
			out = append(out, map[string]any{"id": n, "title": "Generated " + id, "slug": "gen_" + id, "game_type": "game"})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (f *fake) handleGamesDB(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "" {
		f.t.Errorf("gamesdb: bearer token must not be sent to GamesDB")
	}
	f.gamesDBCalls = append(f.gamesDBCalls, r.PathValue("id"))
	if f.gamesDBFail != 0 {
		w.WriteHeader(f.gamesDBFail)
		return
	}
	if r.PathValue("id") == "1001" {
		f.writeJSON(w, "gamesdb_1001.json")
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

// credsBlob builds a stored credentials blob.
func credsBlob(t testing.TB, access, refresh string, expiresAt time.Time) []byte {
	t.Helper()
	b, err := json.Marshal(credentials{V: 1, AccessToken: access, RefreshToken: refresh, ExpiresAt: expiresAt})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var acct = stores.AccountRef{ID: 7, ExternalID: "1000000000000001"}

func TestBeginLink(t *testing.T) {
	c := New(Options{})
	ls, err := c.BeginLink(context.Background(), stores.BeginLinkRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if ls.Mode != stores.LinkPaste || ls.PasteHint != "gog.redirect_url" || ls.PendingState != nil {
		t.Fatalf("unexpected LinkStart: %+v", ls)
	}
	u, err := url.Parse(ls.URL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "https" || u.Host != "auth.gog.com" || u.Path != "/auth" {
		t.Fatalf("auth URL = %s", ls.URL)
	}
	q := u.Query()
	want := map[string]string{
		"client_id":     "46899977096215655",
		"redirect_uri":  "https://embed.gog.com/on_login_success?origin=client",
		"response_type": "code",
		"layout":        "client2",
	}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	if q.Has("client_secret") {
		t.Error("the sign-in URL must not carry the client secret")
	}
	if c.Store() != stores.GOG {
		t.Errorf("Store() = %q", c.Store())
	}
}

func TestCompleteLinkInputs(t *testing.T) {
	const code = "AbC123_-xyzCODE0000000000000000000000"
	tests := []struct {
		name, input string
	}{
		{"full redirect URL", "https://embed.gog.com/on_login_success?origin=client&code=" + code},
		{"code before origin", "https://embed.gog.com/on_login_success?code=" + code + "&origin=client"},
		{"URL with fragment", "https://embed.gog.com/on_login_success?origin=client#code=" + code},
		{"query only", "?origin=client&code=" + code},
		{"code param only", "code=" + code},
		{"bare code", code},
		{"padded and quoted", "  \"" + code + "\"\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			acc, err := f.connector().CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: tc.input})
			if err != nil {
				t.Fatal(err)
			}
			if len(f.codes) != 1 || f.codes[0] != code {
				t.Fatalf("codes sent = %v, want [%s]", f.codes, code)
			}
			if acc.ExternalID != "1000000000000001" || acc.DisplayName != "example_player" {
				t.Fatalf("account = %q / %q", acc.ExternalID, acc.DisplayName)
			}
			var cr credentials
			if err := json.Unmarshal(acc.Credentials, &cr); err != nil {
				t.Fatal(err)
			}
			if cr.V != 1 || cr.RefreshToken != "fake-refresh-1" || cr.AccessToken != "fake-access-1" ||
				!cr.ExpiresAt.Equal(testNow.Add(time.Hour)) {
				t.Fatalf("credentials = %+v", cr)
			}
			if !acc.CredentialsExpireAt.IsZero() {
				t.Errorf("CredentialsExpireAt = %v, want zero", acc.CredentialsExpireAt)
			}
			for _, q := range f.tokenQueries {
				if q != "" {
					t.Errorf("token request carried a query string: %q", q)
				}
			}
		})
	}
}

func TestCompleteLinkGarbage(t *testing.T) {
	for _, in := range []string{
		"",
		"   ",
		"hello world",
		"short",
		"not a code at all!!",
		"https://embed.gog.com/on_login_success?origin=client",
		"https://embed.gog.com/on_login_success?origin=client&code=",
		"code=",
		"code=bad code with spaces",
		"{\"foo\":\"bar\"}",
	} {
		t.Run(in, func(t *testing.T) {
			f := newFake(t)
			_, err := f.connector().CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: in})
			if !errors.Is(err, stores.ErrInvalidInput) {
				t.Fatalf("err = %v, want ErrInvalidInput", err)
			}
			if len(f.grants) != 0 {
				t.Fatalf("token endpoint was called for garbage input")
			}
		})
	}
}

func TestCompleteLinkExchangeFailure(t *testing.T) {
	const code = "AbC123_-xyzCODE0000000000000000000000"
	tests := []struct {
		status int
		want   error
	}{
		{http.StatusBadRequest, stores.ErrInvalidInput},
		{http.StatusUnauthorized, stores.ErrInvalidInput},
		{http.StatusInternalServerError, stores.ErrUpstream},
		{http.StatusTooManyRequests, stores.ErrRateLimited},
	}
	for _, tc := range tests {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			f := newFake(t)
			f.exchangeStatus = tc.status
			_, err := f.connector().CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: code})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			assertNoLeak(t, err, f)
		})
	}
}

func TestCompleteLinkDisplayNameFallbacks(t *testing.T) {
	const code = "AbC123_-xyzCODE0000000000000000000000"
	t.Run("users API", func(t *testing.T) {
		f := newFake(t)
		f.userDataStatus = http.StatusInternalServerError
		acc, err := f.connector().CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: code})
		if err != nil || acc.DisplayName != "example_player_fallback" {
			t.Fatalf("name = %q, err = %v", acc.DisplayName, err)
		}
	})
	t.Run("generic label", func(t *testing.T) {
		f := newFake(t)
		f.userDataStatus = http.StatusInternalServerError
		f.usersStatus = http.StatusInternalServerError
		acc, err := f.connector().CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: code})
		if err != nil || acc.DisplayName != "GOG 1000000000000001" {
			t.Fatalf("name = %q, err = %v", acc.DisplayName, err)
		}
	})
}

func TestFetchLibraryValidToken(t *testing.T) {
	f := newFake(t)
	blob := credsBlob(t, "fake-access-1", "fake-refresh-0", testNow.Add(30*time.Minute))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if err != nil {
		t.Fatal(err)
	}
	if res.Credentials != nil || !res.CredentialsExpireAt.IsZero() {
		t.Fatalf("credentials must not be returned when nothing was refreshed")
	}
	if len(f.grants) != 0 {
		t.Fatalf("token endpoint called: %v", f.grants)
	}
	for _, b := range f.libBearer {
		if b != "fake-access-1" {
			t.Errorf("library bearer = %q", b)
		}
	}
	// Steam release, DLC (1003), movie (1004, unknown to products) and the
	// duplicate of 1001 are all dropped.
	if len(res.Items) != 2 {
		t.Fatalf("items = %d, want 2: %+v", len(res.Items), res.Items)
	}
	// The products API left out 1004; 1003 is known to be a DLC.
	if !slices.Equal(res.UnresolvedIDs, []string{"1004"}) {
		t.Fatalf("unresolved = %v, want 1004", res.UnresolvedIDs)
	}
	a, b := res.Items[0], res.Items[1]
	if a.ProductID != "1001" || a.Title != "Fake Quest: Enhanced Edition" {
		t.Fatalf("item 0 = %+v", a)
	}
	if a.PlaytimeMinutes != nil || a.LastPlayedAt != nil {
		t.Error("playtime must be nil")
	}
	if a.LaunchRef != "goggalaxy://openGameView/1001" {
		t.Errorf("LaunchRef = %q", a.LaunchRef)
	}
	if a.StoreURL != "https://www.gog.com/game/fake_quest" {
		t.Errorf("StoreURL = %q", a.StoreURL)
	}
	if a.ExternalIDs["gog"] != "1001" || len(a.ExternalIDs) != 1 {
		t.Errorf("ExternalIDs = %v", a.ExternalIDs)
	}
	if a.CoverURL != "https://images.gog.com/vvvv1111_glx_vertical_cover.jpg?namespace=gamesdb" {
		t.Errorf("CoverURL = %q", a.CoverURL)
	}
	if a.HeroURL != "https://images.gog.com/hhhh1111.jpg?namespace=gamesdb" {
		t.Errorf("HeroURL = %q", a.HeroURL)
	}
	// 1002: GamesDB has nothing (404). Store URL from the slug, hero from
	// the products background, no cover.
	if b.ProductID != "1002" || b.Title != "Sample Racer" {
		t.Fatalf("item 1 = %+v", b)
	}
	if b.StoreURL != "https://www.gog.com/game/sample_racer" {
		t.Errorf("StoreURL = %q", b.StoreURL)
	}
	if b.CoverURL != "" {
		t.Errorf("CoverURL = %q, want empty", b.CoverURL)
	}
	if b.HeroURL != "https://images-3.gog-statics.com/bbbb2222_bg.jpg" {
		t.Errorf("HeroURL = %q", b.HeroURL)
	}
}

func TestFetchLibraryRefreshesNearExpiry(t *testing.T) {
	for name, expiresAt := range map[string]time.Time{
		"inside the window": testNow.Add(90 * time.Second),
		"already expired":   testNow.Add(-time.Hour),
		"exactly 2 minutes": testNow.Add(2 * time.Minute),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			blob := credsBlob(t, "fake-access-stale", "fake-refresh-1", expiresAt)
			res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
			if err != nil {
				t.Fatal(err)
			}
			if len(f.grants) != 1 || f.grants[0] != "refresh_token" {
				t.Fatalf("grants = %v", f.grants)
			}
			if len(res.Items) != 2 {
				t.Fatalf("items = %d", len(res.Items))
			}
			for _, b := range f.libBearer {
				if b != "fake-access-2" {
					t.Errorf("library bearer = %q, want the refreshed token", b)
				}
			}
			var cr credentials
			if err := json.Unmarshal(res.Credentials, &cr); err != nil {
				t.Fatalf("rotated credentials: %v", err)
			}
			if cr.V != 1 || cr.RefreshToken != "fake-refresh-2" || cr.AccessToken != "fake-access-2" ||
				!cr.ExpiresAt.Equal(testNow.Add(time.Hour)) {
				t.Fatalf("rotated credentials = %+v", cr)
			}
		})
	}
}

func TestFetchLibraryRefreshInvalidGrant(t *testing.T) {
	f := newFake(t)
	f.refreshStatus = http.StatusBadRequest
	blob := credsBlob(t, "fake-access-stale", "fake-refresh-dead", testNow.Add(-time.Hour))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if !errors.Is(err, stores.ErrNeedsReauth) {
		t.Fatalf("err = %v, want ErrNeedsReauth", err)
	}
	if len(res.Items) != 0 || res.Credentials != nil {
		t.Fatalf("unexpected result: %+v", res)
	}
	assertNoLeak(t, err, f)
}

// Only GOG saying invalid_grant disconnects the account.
func TestFetchLibraryRefreshErrorClasses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"html 403", http.StatusForbidden, `<html>invalid_grant</html>`, stores.ErrUpstream},
		{"html 400", http.StatusBadRequest, `<html>invalid_grant</html>`, stores.ErrUpstream},
		{"empty 401", http.StatusUnauthorized, ` `, stores.ErrUpstream},
		{"invalid client", http.StatusUnauthorized, `{"error":"invalid_client"}`, stores.ErrUpstream},
		{"invalid grant 400", http.StatusBadRequest, `{"error":"invalid_grant"}`, stores.ErrNeedsReauth},
		{"invalid grant 401", http.StatusUnauthorized, `{"error":"invalid_grant"}`, stores.ErrNeedsReauth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.refreshStatus, f.tokenError = tc.status, tc.body
			_, err := f.connector().FetchLibrary(context.Background(), acct, credsBlob(t, "", "fake-refresh-0", time.Time{}))
			if !errors.Is(err, tc.want) || errors.Is(err, stores.ErrNeedsReauth) != errors.Is(tc.want, stores.ErrNeedsReauth) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// An invalid_grant from the token endpoint means the grant is bad. GOG failing
// (5xx) or being unreachable must not force a re-link (mirrors lutris
// 4088cf9: keep credentials when the refresh cannot reach GOG).
func TestFetchLibraryRefreshTransientFailureKeepsLink(t *testing.T) {
	t.Run("server error", func(t *testing.T) {
		f := newFake(t)
		f.refreshStatus = http.StatusServiceUnavailable
		blob := credsBlob(t, "fake-access-stale", "fake-refresh-1", testNow.Add(-time.Hour))
		res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
		if errors.Is(err, stores.ErrNeedsReauth) || !errors.Is(err, stores.ErrUpstream) {
			t.Fatalf("err = %v, want ErrUpstream without ErrNeedsReauth", err)
		}
		if len(res.Items) != 0 || res.Credentials != nil {
			t.Fatalf("unexpected result: %+v", res)
		}
		assertNoLeak(t, err, f)
	})
	t.Run("unreachable", func(t *testing.T) {
		f := newFake(t)
		c := f.connector()
		f.srv.Close()
		blob := credsBlob(t, "fake-access-stale", "fake-refresh-1", testNow.Add(-time.Hour))
		res, err := c.FetchLibrary(context.Background(), acct, blob)
		if err == nil || errors.Is(err, stores.ErrNeedsReauth) {
			t.Fatalf("err = %v, want a non-reauth error", err)
		}
		if len(res.Items) != 0 || res.Credentials != nil {
			t.Fatalf("unexpected result: %+v", res)
		}
	})
}

func TestFetchLibraryUnauthorizedRetriesOnce(t *testing.T) {
	t.Run("refresh fixes it", func(t *testing.T) {
		f := newFake(t)
		// Not expired by the clock, but GOG rejects the access token.
		blob := credsBlob(t, "fake-access-revoked", "fake-refresh-1", testNow.Add(30*time.Minute))
		res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Items) != 2 || res.Credentials == nil {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("still rejected", func(t *testing.T) {
		f := newFake(t)
		f.valid = map[string]bool{}
		blob := credsBlob(t, "fake-access-revoked", "fake-refresh-1", testNow.Add(30*time.Minute))
		res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
		if !errors.Is(err, stores.ErrNeedsReauth) {
			t.Fatalf("err = %v, want ErrNeedsReauth", err)
		}
		if len(res.Items) != 0 {
			t.Fatalf("items = %d", len(res.Items))
		}
		if len(f.grants) != 1 {
			t.Fatalf("refresh attempted %d times, want exactly 1", len(f.grants))
		}
		// The rotated refresh token must still reach the caller.
		if res.Credentials == nil {
			t.Fatal("rotated credentials were dropped")
		}
	})
}

func TestFetchLibraryPagination(t *testing.T) {
	f := newFake(t)
	f.pages = map[string]string{
		"":   "releases_3pages_1.json",
		"p2": "releases_3pages_2.json",
		"p3": "releases_3pages_3.json",
	}
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(30*time.Minute))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.libBearer) != 3 {
		t.Fatalf("library pages requested = %d, want 3", len(f.libBearer))
	}
	// 1003 is DLC in the products fixture.
	if len(res.Items) != 2 || res.Items[0].ProductID != "1001" || res.Items[1].ProductID != "1002" {
		t.Fatalf("items = %+v", res.Items)
	}
}

func TestFetchLibraryFailingMiddlePageReturnsNoPartialResult(t *testing.T) {
	f := newFake(t)
	f.pages = map[string]string{
		"":   "releases_3pages_1.json",
		"p2": "releases_3pages_2.json",
		"p3": "releases_3pages_3.json",
	}
	f.pageFail["p2"] = http.StatusInternalServerError
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(30*time.Minute))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if !errors.Is(err, stores.ErrUpstream) {
		t.Fatalf("err = %v, want ErrUpstream", err)
	}
	if len(res.Items) != 0 {
		t.Fatalf("partial result returned: %+v", res.Items)
	}
	assertNoLeak(t, err, f)
}

func TestFetchLibraryRateLimited(t *testing.T) {
	f := newFake(t)
	f.pageFail[""] = http.StatusTooManyRequests
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(30*time.Minute))
	_, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if !errors.Is(err, stores.ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
}

func TestFetchLibraryProductsFailureFailsFetch(t *testing.T) {
	f := newFake(t)
	f.productsFail = http.StatusBadGateway
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(30*time.Minute))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if !errors.Is(err, stores.ErrUpstream) || len(res.Items) != 0 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
}

func TestFetchLibraryRotatedCredentialsSurviveLaterFailure(t *testing.T) {
	f := newFake(t)
	f.productsFail = http.StatusBadGateway
	blob := credsBlob(t, "fake-access-stale", "fake-refresh-1", testNow.Add(-time.Hour))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if err == nil {
		t.Fatal("expected an error")
	}
	var cr credentials
	if jerr := json.Unmarshal(res.Credentials, &cr); jerr != nil || cr.RefreshToken != "fake-refresh-2" {
		t.Fatalf("rotated credentials not returned with the error: %s (%v)", res.Credentials, jerr)
	}
}

func TestFetchLibraryArtworkFailureKeepsItems(t *testing.T) {
	f := newFake(t)
	f.gamesDBFail = http.StatusInternalServerError
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(30*time.Minute))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if err != nil {
		t.Fatalf("artwork failure must not fail the fetch: %v", err)
	}
	if len(res.Items) != 2 {
		t.Fatalf("items = %d", len(res.Items))
	}
	for _, it := range res.Items {
		if it.CoverURL != "" {
			t.Errorf("%s: CoverURL = %q", it.ProductID, it.CoverURL)
		}
		if !strings.HasPrefix(it.HeroURL, "https://images-") {
			t.Errorf("%s: HeroURL fallback = %q", it.ProductID, it.HeroURL)
		}
	}
}

func TestFetchLibraryBatchesProductsBy50(t *testing.T) {
	f := newFake(t)
	// 120 generated gog releases on one page.
	var items []string
	for i := range 120 {
		items = append(items, fmt.Sprintf(`{"platform_id":"gog","external_id":"%d"}`, 5000+i))
	}
	// Serve the generated page through a dedicated server.
	mux := http.NewServeMux()
	mux.HandleFunc("/users/{id}/releases", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"items":[` + strings.Join(items, ",") + `]}`))
	})
	mux.HandleFunc("/products", f.handleProducts)
	mux.HandleFunc("/platforms/gog/external_releases/{id}", f.handleGamesDB)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := New(Options{HTTPClient: srv.Client(), LibraryBaseURL: srv.URL, APIBaseURL: srv.URL, GamesDBBaseURL: srv.URL, Now: func() time.Time { return testNow }})
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(30*time.Minute))
	res, err := c.FetchLibrary(context.Background(), acct, blob)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 120 {
		t.Fatalf("items = %d, want 120", len(res.Items))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	slices.Sort(f.productsBatch)
	if got := fmt.Sprint(f.productsBatch); got != "[20 50 50]" {
		t.Fatalf("batch sizes = %s, want [20 50 50]", got)
	}
}

func TestFetchLibraryBadCredentials(t *testing.T) {
	f := newFake(t)
	for name, blob := range map[string][]byte{
		"not json":      []byte("nope"),
		"wrong version": []byte(`{"v":2,"refresh_token":"x"}`),
		"no refresh":    []byte(`{"v":1,"access_token":"x"}`),
		"nil":           nil,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.connector().FetchLibrary(context.Background(), acct, blob)
			if !errors.Is(err, stores.ErrNeedsReauth) {
				t.Fatalf("err = %v, want ErrNeedsReauth", err)
			}
		})
	}
}

func TestFetchLibraryContextCanceled(t *testing.T) {
	f := newFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(30*time.Minute))
	_, err := f.connector().FetchLibrary(ctx, acct, blob)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestNormalizeImageURL(t *testing.T) {
	tests := map[string]string{
		"//images-2.gog-statics.com/abc.jpg":    "https://images-2.gog-statics.com/abc.jpg",
		"http://images.gog.com/abc.jpg":         "https://images.gog.com/abc.jpg",
		"https://images.gog.com/abc.jpg":        "https://images.gog.com/abc.jpg",
		"  //images-1.gog.com/x_glx_logo.jpg  ": "https://images-1.gog.com/x_glx_logo.jpg",
		"":                                      "",
		"/relative/path.jpg":                    "",
		"javascript:alert(1)":                   "",
		"ftp://images.gog.com/abc.jpg":          "",
		"//":                                    "",
		"images.gog.com/abc.jpg":                "",
	}
	for in, want := range tests {
		if got := stores.ImageURL(in); got != want {
			t.Errorf("stores.ImageURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatImage(t *testing.T) {
	got := formatImage("//images.gog.com/h{formatter}.{ext}?namespace=gamesdb", "_glx_vertical_cover", "jpg")
	if want := "https://images.gog.com/h_glx_vertical_cover.jpg?namespace=gamesdb"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if formatImage("", "x", "jpg") != "" {
		t.Error("empty template must give an empty URL")
	}
}

// assertNoLeak checks that an error never contains tokens, secrets, the fake
// server address or upstream body text.
func assertNoLeak(t *testing.T, err error, f *fake) {
	t.Helper()
	msg := err.Error()
	for _, bad := range []string{clientSecret, "fake-access", "fake-refresh", "secret-detail-should-not-leak", f.srv.URL, "1000000000000001"} {
		if strings.Contains(msg, bad) {
			t.Errorf("error leaks %q: %v", bad, err)
		}
	}
}

func TestFetchLibraryReusesCompleteArtwork(t *testing.T) {
	f := newFake(t)
	ref := acct
	ref.KnownArtwork = map[string]stores.Artwork{
		"1001": {CoverURL: "https://example.com/cover.jpg", HeroURL: "https://example.com/hero.jpg"},
		"1002": {HeroURL: "https://example.com/fallback.jpg"},
	}
	blob := credsBlob(t, "fake-access-1", "fake-refresh-0", testNow.Add(30*time.Minute))
	res, err := f.connector().FetchLibrary(t.Context(), ref, blob)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(res.Items) != 2 || res.Items[0].CoverURL != ref.KnownArtwork["1001"].CoverURL || res.Items[0].HeroURL != ref.KnownArtwork["1001"].HeroURL || !slices.Equal(f.gamesDBCalls, []string{"1002"}) {
		t.Fatalf("GamesDB calls: %v", f.gamesDBCalls)
	}
}

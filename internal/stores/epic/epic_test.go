// SPDX-License-Identifier: AGPL-3.0-or-later

package epic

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

const (
	testAccountID = "0123456789abcdef0123456789abcdef"
	testCode      = "0f1e2d3c4b5a69788796a5b4c3d2e1f0"
)

// fake stands in for the Epic OAuth, library and catalog hosts. Fixtures
// are hand-written and anonymized.
type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex
	// token endpoint: status 0 = 200 with the fixture; body overrides the
	// error body.
	exchangeStatus int
	exchangeBody   string
	refreshStatus  int
	refreshBody    string
	grants         []string
	codes          []string
	tokenQueries   []string
	// account lookup
	accountStatus int
	// library: cursor -> fixture ("" = first page)
	pages     map[string]string
	pageFail  map[string]int
	cursors   []string
	libBearer []string
	valid     map[string]bool
	// catalog
	catalogFail   int
	catalogBatch  []int
	catalogBearer []string
	catalogExtra  map[string]map[string]any // namespace -> id -> item
	// playtime
	playtimePaths  []string
	playtimeBearer []string
	playtime       http.HandlerFunc
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{
		t:        t,
		pages:    map[string]string{"": "library_page1.json", "cursor-2": "library_page2.json"},
		pageFail: map[string]int{},
		valid:    map[string]bool{"fake-access-1": true, "fake-access-2": true},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/account/api/oauth/token", f.handleToken)
	mux.HandleFunc("/account/api/public/account/{id}", f.handleAccount)
	mux.HandleFunc("/library/api/public/items", f.handleLibrary)
	mux.HandleFunc("/library/api/public/playtime/", f.handlePlaytime)
	mux.HandleFunc("/catalog/api/shared/namespace/{ns}/bulk/items", f.handleCatalog)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) connector() *Connector {
	return New(Options{
		HTTPClient:     f.srv.Client(),
		OAuthBaseURL:   f.srv.URL,
		LibraryBaseURL: f.srv.URL,
		CatalogBaseURL: f.srv.URL,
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
	user, pass, ok := r.BasicAuth()
	if !ok || user != clientID || pass != clientSecret {
		f.t.Errorf("token: missing launcher basic auth")
	}
	if err := r.ParseForm(); err != nil {
		f.t.Errorf("token: parse form: %v", err)
	}
	if r.PostForm.Get("token_type") != "eg1" {
		f.t.Errorf("token: token_type = %q", r.PostForm.Get("token_type"))
	}
	grant := r.PostForm.Get("grant_type")
	f.grants = append(f.grants, grant)
	status, body, file := f.exchangeStatus, f.exchangeBody, "token_exchange.json"
	switch grant {
	case "authorization_code":
		f.codes = append(f.codes, r.PostForm.Get("code"))
	case "exchange_code":
		f.codes = append(f.codes, r.PostForm.Get("exchange_code"))
	case "refresh_token":
		status, body, file = f.refreshStatus, f.refreshBody, "token_refresh.json"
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
	if body == "" {
		body = `{"errorCode":"errors.com.epicgames.account.oauth.authorization_code_not_found","errorMessage":"secret-detail-should-not-leak","error":"invalid_grant"}`
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (f *fake) handleAccount(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.PathValue("id") != testAccountID {
		f.t.Errorf("account: id %q", r.PathValue("id"))
	}
	if f.accountStatus != 0 {
		w.WriteHeader(f.accountStatus)
		return
	}
	f.writeJSON(w, "account.json")
}

func bearerOf(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "bearer ")
}

func (f *fake) handleLibrary(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bearer := bearerOf(r)
	f.libBearer = append(f.libBearer, bearer)
	if !f.valid[bearer] {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"errorCode":"errors.com.epicgames.common.authentication.token_verification_failed"}`))
		return
	}
	if r.URL.Query().Get("includeMetadata") != "true" {
		f.t.Errorf("library: includeMetadata missing")
	}
	cursor := r.URL.Query().Get("cursor")
	f.cursors = append(f.cursors, cursor)
	if status := f.pageFail[cursor]; status != 0 {
		w.WriteHeader(status)
		return
	}
	name, ok := f.pages[cursor]
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if strings.HasPrefix(name, "{") {
		_, _ = w.Write([]byte(name))
		return
	}
	f.writeJSON(w, name)
}

func (f *fake) handlePlaytime(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method != http.MethodGet {
		f.t.Errorf("playtime: method %s, want GET", r.Method)
	}
	f.playtimePaths = append(f.playtimePaths, r.URL.RequestURI())
	f.playtimeBearer = append(f.playtimeBearer, r.Header.Get("Authorization"))
	if f.playtime != nil {
		f.playtime(w, r)
		return
	}
	f.writeJSON(w, "playtime.json")
}

func (f *fake) handleCatalog(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.catalogBearer = append(f.catalogBearer, bearerOf(r))
	if f.catalogFail != 0 {
		w.WriteHeader(f.catalogFail)
		return
	}
	q := r.URL.Query()
	if q.Get("includeMainGameDetails") != "true" {
		f.t.Errorf("catalog: includeMainGameDetails missing")
	}
	ids := q["id"]
	f.catalogBatch = append(f.catalogBatch, len(ids))
	var all map[string]map[string]any
	if err := json.Unmarshal(fixture(f.t, "catalog.json"), &all); err != nil {
		f.t.Fatal(err)
	}
	ns := r.PathValue("ns")
	out := map[string]any{}
	for _, id := range ids {
		if it, ok := all[ns][id]; ok {
			out[id] = it
		}
		if it, ok := f.catalogExtra[ns][id]; ok {
			out[id] = it
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func credsBlob(t testing.TB, access, refresh string, accessExpiresAt time.Time) []byte {
	t.Helper()
	b, err := json.Marshal(credentials{
		V: 1, AccessToken: access, RefreshToken: refresh, AccessExpiresAt: accessExpiresAt,
		RefreshExpiresAt: testNow.Add(8 * time.Hour), AccountID: testAccountID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var acct = stores.AccountRef{ID: 7, ExternalID: testAccountID}

func TestBeginLink(t *testing.T) {
	c := New(Options{})
	ls, err := c.BeginLink(context.Background(), stores.BeginLinkRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if ls.Mode != stores.LinkPaste || ls.PasteHint != "epic.authorization_code" || ls.PendingState != nil {
		t.Fatalf("unexpected LinkStart: %+v", ls)
	}
	u, err := url.Parse(ls.URL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "https" || u.Host != "www.epicgames.com" || u.Path != "/id/login" {
		t.Fatalf("login URL = %s", ls.URL)
	}
	r, err := url.Parse(u.Query().Get("redirectUrl"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Host != "www.epicgames.com" || r.Path != "/id/api/redirect" ||
		r.Query().Get("clientId") != "34a02cf8f4414e29b15921876da36f9a" || r.Query().Get("responseType") != "code" {
		t.Fatalf("redirect URL = %s", r)
	}
	if strings.Contains(ls.URL, clientSecret) {
		t.Error("the sign-in URL must not carry the client secret")
	}
	if c.Store() != stores.Epic {
		t.Errorf("Store() = %q", c.Store())
	}
}

func TestCompleteLinkInputs(t *testing.T) {
	tests := []struct {
		name, input, grant string
	}{
		{"bare code", testCode, "authorization_code"},
		{"padded and quoted", "  \"" + testCode + "\"\n", "authorization_code"},
		{"single quoted", "'" + testCode + "'", "authorization_code"},
		{"redirect page JSON", `{"warning":"Do not share this code with any 3rd party service. It allows full access to your Epic account.","redirectUrl":"https://localhost/launcher/authorized?code=` + testCode + `","authorizationCode":"` + testCode + `","exchangeCode":null,"sid":null}`, "authorization_code"},
		{"JSON with redirect only", `{"redirectUrl":"https://localhost/launcher/authorized?code=` + testCode + `","authorizationCode":null}`, "authorization_code"},
		{"JSON exchange code", `{"authorizationCode":null,"exchangeCode":"` + testCode + `"}`, "exchange_code"},
		{"partial JSON line", `"authorizationCode":"` + testCode + `",`, "authorization_code"},
		{"truncated JSON", `{"redirectUrl":"https://localhost/launcher/authorized?code=x","authorizationCode":"` + testCode, "authorization_code"},
		{"URL with code", "https://localhost/launcher/authorized?code=" + testCode, "authorization_code"},
		{"query only", "code=" + testCode, "authorization_code"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			acc, err := f.connector().CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: tc.input})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.codes, []string{testCode}) || !slices.Equal(f.grants, []string{tc.grant}) {
				t.Fatalf("sent %v %v, want [%s] [%s]", f.grants, f.codes, tc.grant, testCode)
			}
			if acc.ExternalID != testAccountID || acc.DisplayName != "example_player" {
				t.Fatalf("account = %q / %q", acc.ExternalID, acc.DisplayName)
			}
			var cr credentials
			if err := json.Unmarshal(acc.Credentials, &cr); err != nil {
				t.Fatal(err)
			}
			if cr.V != 1 || cr.RefreshToken != "fake-refresh-1" || cr.AccessToken != "fake-access-1" ||
				cr.AccountID != testAccountID || !cr.AccessExpiresAt.Equal(testNow.Add(2*time.Hour)) ||
				!cr.RefreshExpiresAt.Equal(testNow.Add(8*time.Hour)) {
				t.Fatalf("credentials = %+v", cr)
			}
			if !acc.CredentialsExpireAt.Equal(testNow.Add(8 * time.Hour)) {
				t.Errorf("CredentialsExpireAt = %v", acc.CredentialsExpireAt)
			}
			// The blob has exactly the documented fields.
			var m map[string]any
			_ = json.Unmarshal(acc.Credentials, &m)
			var keys []string
			for k := range m {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			if want := []string{"access_expires_at", "access_token", "account_id", "refresh_expires_at", "refresh_token", "v"}; !slices.Equal(keys, want) {
				t.Errorf("credential keys = %v, want %v", keys, want)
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
		"0f1e2d3c-4b5a-6978",
		"not a code at all!!",
		`{"foo":"bar"}`,
		`{"authorizationCode":null,"exchangeCode":null,"sid":null}`,
		`{"authorizationCode":"abc"}`,
		`"authorizationCode":"tiny"`,
		"https://localhost/launcher/authorized?code=",
		"https://localhost/launcher/authorized?code=bad code",
		"code=",
		strings.Repeat("a", 200),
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
	tests := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"unknown code", http.StatusBadRequest, "", stores.ErrInvalidInput},
		{"expired code", http.StatusForbidden, `{"errorCode":"errors.com.epicgames.account.oauth.invalid_code"}`, stores.ErrInvalidInput},
		{"unexplained", http.StatusUnauthorized, `{}`, stores.ErrUpstream},
		{"blocked page", http.StatusForbidden, `<html>secret-detail-should-not-leak</html>`, stores.ErrUpstream},
		{"corrective action", http.StatusBadRequest, `{"errorCode":"errors.com.epicgames.oauth.corrective_action_required","continuationUrl":"https://example.com/secret-detail-should-not-leak","error":"invalid_grant"}`, stores.ErrInvalidInput},
		{"rotated client", http.StatusUnauthorized, `{"errorCode":"errors.com.epicgames.account.invalid_client_credentials","error":"invalid_client"}`, stores.ErrUpstream},
		{"server error", http.StatusInternalServerError, `oops`, stores.ErrUpstream},
		{"rate limited", http.StatusTooManyRequests, `{"errorCode":"errors.com.epicgames.common.throttled"}`, stores.ErrRateLimited},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.exchangeStatus, f.exchangeBody = tc.status, tc.body
			_, err := f.connector().CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: testCode})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			assertNoLeak(t, err, f)
		})
	}
}

func TestCompleteLinkDisplayNameFallbacks(t *testing.T) {
	run := func(t *testing.T, accountStatus int, want string) {
		f := newFake(t)
		f.accountStatus = accountStatus
		// Serve a token response without displayName.
		mux := http.NewServeMux()
		mux.HandleFunc("/account/api/oauth/token", func(w http.ResponseWriter, r *http.Request) {
			var m map[string]any
			_ = json.Unmarshal(fixture(t, "token_exchange.json"), &m)
			delete(m, "displayName")
			_ = json.NewEncoder(w).Encode(m)
		})
		mux.HandleFunc("/account/api/public/account/{id}", f.handleAccount)
		srv := httptest.NewServer(mux)
		defer srv.Close()
		c := New(Options{HTTPClient: srv.Client(), OAuthBaseURL: srv.URL, Now: func() time.Time { return testNow }})
		acc, err := c.CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: testCode})
		if err != nil || acc.DisplayName != want {
			t.Fatalf("name = %q, err = %v", acc.DisplayName, err)
		}
	}
	t.Run("account lookup", func(t *testing.T) { run(t, 0, "example_player_lookup") })
	t.Run("generic label", func(t *testing.T) { run(t, http.StatusInternalServerError, "Epic account") })
}

func TestFetchLibraryValidToken(t *testing.T) {
	f := newFake(t)
	blob := credsBlob(t, "fake-access-1", "fake-refresh-0", testNow.Add(time.Hour))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if err != nil {
		t.Fatal(err)
	}
	if res.Credentials != nil || !res.CredentialsExpireAt.IsZero() {
		t.Fatalf("credentials must not be returned when nothing was refreshed")
	}
	if len(f.grants) != 0 {
		t.Fatalf("unexpected token calls: %v", f.grants)
	}
	var got []string
	for _, it := range res.Items {
		got = append(got, it.ProductID)
	}
	want := []string{
		"nsalpha:a0000000000000000000000000000001",
		"nsbeta:b0000000000000000000000000000001",
		"nsgamma:c0000000000000000000000000000002",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("items = %v, want %v", got, want)
	}
	// Only the entry without a catalog item; not the DLC, mod and asset pack.
	if want := []string{"nsbeta:b0000000000000000000000000000009"}; !slices.Equal(res.UnresolvedIDs, want) {
		t.Fatalf("unresolved = %v, want %v", res.UnresolvedIDs, want)
	}

	alpha := res.Items[0]
	if alpha.Title != "Alpha Game" ||
		alpha.CoverURL != "https://cdn1.epicgames.com/fake/alpha-tall.jpg" ||
		alpha.HeroURL != "https://cdn1.epicgames.com/fake/alpha-wide.jpg" ||
		alpha.LaunchRef != "com.epicgames.launcher://apps/nsalpha%3Aa0000000000000000000000000000001%3AAlphaApp?action=launch&silent=true" ||
		alpha.StoreURL != "" || alpha.PlaytimeMinutes == nil || *alpha.PlaytimeMinutes != 12 || alpha.LastPlayedAt != nil {
		t.Fatalf("alpha = %+v", alpha)
	}
	wantIDs := map[string]string{
		"epic_namespace":    "nsalpha",
		"epic_catalog_item": "a0000000000000000000000000000001",
		"epic_app_name":     "AlphaApp",
	}
	if fmt.Sprint(alpha.ExternalIDs) != fmt.Sprint(wantIDs) {
		t.Fatalf("external ids = %v", alpha.ExternalIDs)
	}

	beta := res.Items[1]
	if beta.Title != "Beta Game" ||
		beta.CoverURL != "https://cdn1.epicgames.com/fake/beta-thumb.jpg" ||
		beta.HeroURL != "https://cdn1.epicgames.com/fake/beta-wide.jpg" {
		t.Fatalf("beta artwork fallbacks = %+v", beta)
	}
	gamma := res.Items[2]
	if gamma.Title != "Gamma Game" || gamma.CoverURL != "" || gamma.HeroURL != "" {
		t.Fatalf("gamma = %+v", gamma)
	}
	if beta.PlaytimeMinutes == nil || *beta.PlaytimeMinutes != 0 || gamma.PlaytimeMinutes != nil {
		t.Fatal("expected explicit zero for Beta and unknown playtime for Gamma")
	}
	if !slices.Equal(f.playtimePaths, []string{"/library/api/public/playtime/account/" + testAccountID + "/all"}) ||
		!slices.Equal(f.playtimeBearer, []string{"bearer fake-access-1"}) {
		t.Fatal("expected one authenticated playtime request for the linked account")
	}

	for _, b := range append(f.libBearer, f.catalogBearer...) {
		if b != "fake-access-1" {
			t.Errorf("request used bearer %q", b)
		}
	}
}

func TestFetchPlaytimeRejectsNonArray(t *testing.T) {
	for _, body := range []string{`null`, `{"message":"secret-detail-should-not-leak"}`} {
		f := newFake(t)
		f.playtime = func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(body))
		}
		_, err := f.connector().fetchPlaytime(t.Context(), "fake-access-1", "account/id?")
		if !slices.Equal(f.playtimePaths, []string{"/library/api/public/playtime/account/account%2Fid%3F/all"}) {
			t.Fatal("account ID must be escaped as one path segment")
		}
		if !errors.Is(err, stores.ErrUpstream) {
			t.Fatalf("err = %v, want ErrUpstream for non-array playtime", err)
		}
		assertNoLeak(t, err, f)
	}
}

func TestFetchLibraryPlaytimeBestEffort(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"unavailable", http.StatusInternalServerError, "secret-detail-should-not-leak"},
		{"unauthorized", http.StatusUnauthorized, ""},
		{"forbidden", http.StatusForbidden, ""},
		{"not found", http.StatusNotFound, ""},
		{"rate limited", http.StatusTooManyRequests, ""},
		{"malformed", http.StatusOK, `[{"artifactId":"AlphaApp","totalTime":60},`},
		{"empty", http.StatusOK, `[]`},
		{"invalid entries", http.StatusOK, `[null,42,{"artifactId":"AlphaApp"},{"artifactId":"BetaApp","totalTime":null},
			{"artifactId":"GammaApp","totalTime":-1},{"artifactId":"AlphaApp","totalTime":1e999},
			{"artifactId":"BetaApp","totalTime":1e30}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.playtime = func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}
			blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(time.Hour))
			res, err := f.connector().FetchLibrary(t.Context(), acct, blob)
			if err != nil || len(res.Items) != 3 || len(f.playtimePaths) != 1 || len(f.grants) != 0 {
				t.Fatalf("err = %v, items = %d, playtime calls = %d, grants = %v", err, len(res.Items), len(f.playtimePaths), f.grants)
			}
			for _, it := range res.Items {
				if it.PlaytimeMinutes != nil || it.LastPlayedAt != nil {
					t.Errorf("unexpected play history for %s", it.ProductID)
				}
			}
		})
	}
}

func TestFetchLibrarySkipsPlaytimeWithoutAccountID(t *testing.T) {
	f := newFake(t)
	blob, err := (credentials{AccessToken: "fake-access-1", RefreshToken: "fake-refresh-1", AccessExpiresAt: testNow.Add(time.Hour)}).marshal()
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.connector().FetchLibrary(t.Context(), acct, blob)
	if err != nil || len(res.Items) != 3 || len(f.playtimePaths) != 0 {
		t.Fatalf("err = %v, items = %d, playtime calls = %d", err, len(res.Items), len(f.playtimePaths))
	}
	for _, it := range res.Items {
		if it.PlaytimeMinutes != nil {
			t.Errorf("unexpected playtime for %s", it.ProductID)
		}
	}
}

func TestFetchLibraryCanceledDuringPlaytime(t *testing.T) {
	f := newFake(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.playtime = func(http.ResponseWriter, *http.Request) { cancel() }
	blob := credsBlob(t, "", "fake-refresh-1", time.Time{})
	res, err := f.connector().FetchLibrary(ctx, acct, blob)
	if !errors.Is(err, context.Canceled) || len(res.Items) != 0 || res.Credentials == nil {
		t.Fatalf("err = %v, items = %d, rotated = %v", err, len(res.Items), res.Credentials != nil)
	}
	assertNoLeak(t, err, f)
}

func TestFetchLibraryRefreshesNearExpiry(t *testing.T) {
	f := newFake(t)
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(2*time.Minute))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.grants, []string{"refresh_token"}) {
		t.Fatalf("grants = %v", f.grants)
	}
	var cr credentials
	if err := json.Unmarshal(res.Credentials, &cr); err != nil {
		t.Fatal(err)
	}
	if cr.RefreshToken != "fake-refresh-2" || cr.AccessToken != "fake-access-2" || cr.AccountID != testAccountID ||
		!cr.AccessExpiresAt.Equal(testNow.Add(2*time.Hour)) {
		t.Fatalf("rotated credentials = %+v", cr)
	}
	if !res.CredentialsExpireAt.Equal(testNow.Add(8 * time.Hour)) {
		t.Errorf("CredentialsExpireAt = %v", res.CredentialsExpireAt)
	}
	for _, b := range f.libBearer {
		if b != "fake-access-2" {
			t.Errorf("library used bearer %q after refresh", b)
		}
	}
	if !slices.Equal(f.playtimeBearer, []string{"bearer fake-access-2"}) {
		t.Error("playtime did not use the refreshed token")
	}
	if len(res.Items) != 3 {
		t.Fatalf("items = %d", len(res.Items))
	}
}

func TestFetchLibraryRefreshInvalidGrant(t *testing.T) {
	f := newFake(t)
	f.refreshStatus = http.StatusBadRequest
	f.refreshBody = `{"errorCode":"errors.com.epicgames.account.auth_token.invalid_refresh_token","errorMessage":"secret-detail-should-not-leak","numericErrorCode":18036,"error":"invalid_grant"}`
	blob := credsBlob(t, "", "fake-refresh-1", time.Time{})
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if !errors.Is(err, stores.ErrNeedsReauth) {
		t.Fatalf("err = %v, want ErrNeedsReauth", err)
	}
	if res.Credentials != nil || len(res.Items) != 0 {
		t.Fatalf("res = %+v", res)
	}
	assertNoLeak(t, err, f)
}

// Only Epic saying that the token is bad disconnects the account; a firewall
// page or another refusal is Epic's problem.
func TestFetchLibraryRefreshErrorClasses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"html 403", http.StatusForbidden, `<html>invalid_grant</html>`, stores.ErrUpstream},
		{"html 400", http.StatusBadRequest, `<html></html>`, stores.ErrUpstream},
		{"other code", http.StatusBadRequest, `{"errorCode":"errors.com.epicgames.common.unsupported_grant_type","error":"unsupported_grant_type"}`, stores.ErrUpstream},
		{"invalid client", http.StatusBadRequest, `{"error":"invalid_client"}`, stores.ErrUpstream},
		{"invalid grant", http.StatusUnauthorized, `{"error":"invalid_grant"}`, stores.ErrNeedsReauth},
		{"refresh token code", http.StatusBadRequest, `{"errorCode":"errors.com.epicgames.account.auth_token.invalid_refresh_token"}`, stores.ErrNeedsReauth},
		{"token code", http.StatusForbidden, `{"errorCode":"errors.com.epicgames.common.oauth.invalid_token"}`, stores.ErrNeedsReauth},
		{"inactive token", http.StatusBadRequest, `{"errorCode":"errors.com.epicgames.account.token_not_active"}`, stores.ErrNeedsReauth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.refreshStatus, f.refreshBody = tc.status, tc.body
			_, err := f.connector().FetchLibrary(context.Background(), acct, credsBlob(t, "", "fake-refresh-0", time.Time{}))
			if !errors.Is(err, tc.want) || errors.Is(err, stores.ErrNeedsReauth) != errors.Is(tc.want, stores.ErrNeedsReauth) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestFetchLibraryRefreshClientRejectedIsNotReauth(t *testing.T) {
	f := newFake(t)
	f.refreshStatus = http.StatusUnauthorized
	f.refreshBody = `{"errorCode":"errors.com.epicgames.account.invalid_client_credentials","error":"invalid_client"}`
	blob := credsBlob(t, "", "fake-refresh-1", time.Time{})
	_, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if !errors.Is(err, stores.ErrUpstream) || errors.Is(err, stores.ErrNeedsReauth) {
		t.Fatalf("err = %v, want ErrUpstream only", err)
	}
}

func TestFetchLibraryUnauthorizedRetriesOnce(t *testing.T) {
	t.Run("refresh fixes it", func(t *testing.T) {
		f := newFake(t)
		blob := credsBlob(t, "fake-access-revoked", "fake-refresh-1", testNow.Add(time.Hour))
		res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
		if err != nil {
			t.Fatal(err)
		}
		if res.Credentials == nil || len(res.Items) != 3 {
			t.Fatalf("res = %+v", res)
		}
	})
	t.Run("still unauthorized", func(t *testing.T) {
		f := newFake(t)
		f.valid = map[string]bool{}
		blob := credsBlob(t, "fake-access-revoked", "fake-refresh-1", testNow.Add(time.Hour))
		res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
		if !errors.Is(err, stores.ErrNeedsReauth) {
			t.Fatalf("err = %v, want ErrNeedsReauth", err)
		}
		if res.Credentials == nil {
			t.Fatal("rotated credentials must be returned with the error")
		}
		if !slices.Equal(f.grants, []string{"refresh_token"}) {
			t.Fatalf("grants = %v, want one refresh", f.grants)
		}
	})
}

func TestFetchLibraryPagination(t *testing.T) {
	f := newFake(t)
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(time.Hour))
	if _, err := f.connector().FetchLibrary(context.Background(), acct, blob); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.cursors, []string{"", "cursor-2"}) {
		t.Fatalf("cursors = %q", f.cursors)
	}
}

func TestFetchLibraryFailingMiddlePageReturnsNoPartialResult(t *testing.T) {
	f := newFake(t)
	f.pages["cursor-2"] = `{"responseMetadata":{"nextCursor":"cursor-3"},"records":[]}`
	f.pages["cursor-3"] = "library_page2.json"
	f.pageFail["cursor-2"] = http.StatusBadGateway
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(time.Hour))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if !errors.Is(err, stores.ErrUpstream) {
		t.Fatalf("err = %v, want ErrUpstream", err)
	}
	if len(res.Items) != 0 {
		t.Fatalf("partial result returned: %+v", res.Items)
	}
	assertNoLeak(t, err, f)
}

func TestFetchLibraryPaginationLoop(t *testing.T) {
	f := newFake(t)
	f.pages[""] = `{"responseMetadata":{"nextCursor":"loop"},"records":[]}`
	f.pages["loop"] = `{"responseMetadata":{"nextCursor":"loop"},"records":[]}`
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(time.Hour))
	_, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if !errors.Is(err, stores.ErrUpstream) {
		t.Fatalf("err = %v, want ErrUpstream", err)
	}
}

func TestFetchLibraryRateLimited(t *testing.T) {
	f := newFake(t)
	f.pageFail[""] = http.StatusTooManyRequests
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(time.Hour))
	_, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if !errors.Is(err, stores.ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
}

func TestFetchLibraryCatalogFailureFailsFetch(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusTooManyRequests, http.StatusUnauthorized} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			f := newFake(t)
			f.catalogFail = status
			blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(time.Hour))
			res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
			if err == nil || len(res.Items) != 0 {
				t.Fatalf("res = %+v, err = %v", res, err)
			}
			if errors.Is(err, stores.ErrNeedsReauth) {
				t.Fatalf("a catalog failure must not ask for relinking: %v", err)
			}
			assertNoLeak(t, err, f)
		})
	}
}

func TestFetchLibraryRotatedCredentialsSurviveLaterFailure(t *testing.T) {
	f := newFake(t)
	f.catalogFail = http.StatusBadGateway
	blob := credsBlob(t, "fake-access-stale", "fake-refresh-1", testNow.Add(-time.Hour))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if !errors.Is(err, stores.ErrUpstream) {
		t.Fatalf("err = %v, want ErrUpstream", err)
	}
	var cr credentials
	if jerr := json.Unmarshal(res.Credentials, &cr); jerr != nil || cr.RefreshToken != "fake-refresh-2" {
		t.Fatalf("rotated credentials not returned with the error: %v", jerr)
	}
	if len(res.Items) != 0 {
		t.Fatalf("partial result returned")
	}
}

func TestFetchLibraryArtworkMissingKeepsItems(t *testing.T) {
	f := newFake(t)
	f.pages[""] = `{"responseMetadata":{},"records":[{"namespace":"nsdelta","catalogItemId":"d0000000000000000000000000000001","appName":"DeltaApp","sandboxType":"PUBLIC"}]}`
	f.catalogExtra = map[string]map[string]any{"nsdelta": {"d0000000000000000000000000000001": map[string]any{
		"id": "d0000000000000000000000000000001", "title": "", "categories": []any{map[string]any{"path": "games"}},
		"keyImages": []any{map[string]any{"type": "DieselGameBoxTall", "url": "/relative.jpg"}},
	}}}
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(time.Hour))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if err != nil {
		t.Fatalf("missing artwork must not fail the fetch: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].Title != "DeltaApp" || res.Items[0].CoverURL != "" || res.Items[0].HeroURL != "" {
		t.Fatalf("items = %+v", res.Items)
	}
}

func TestFetchLibraryBatchesCatalog(t *testing.T) {
	f := newFake(t)
	var recs []string
	extra := map[string]any{}
	for i := range 120 {
		id := fmt.Sprintf("%032d", i)
		recs = append(recs, fmt.Sprintf(`{"namespace":"nsbig","catalogItemId":"%s","appName":"App%d","sandboxType":"PUBLIC"}`, id, i))
		extra[id] = map[string]any{"id": id, "title": "Generated " + id, "categories": []any{map[string]any{"path": "applications"}}}
	}
	f.pages[""] = `{"responseMetadata":{},"records":[` + strings.Join(recs, ",") + `]}`
	f.catalogExtra = map[string]map[string]any{"nsbig": extra}
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(time.Hour))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 120 {
		t.Fatalf("items = %d, want 120", len(res.Items))
	}
	if res.Items[0].ProductID != "nsbig:"+fmt.Sprintf("%032d", 0) || res.Items[119].Title != "Generated "+fmt.Sprintf("%032d", 119) {
		t.Fatalf("library order not kept")
	}
	sizes := slices.Clone(f.catalogBatch)
	slices.Sort(sizes)
	if fmt.Sprint(sizes) != "[20 50 50]" {
		t.Fatalf("batch sizes = %v, want 50, 50, 20", f.catalogBatch)
	}
}

func TestFetchLibraryEmptyLibrary(t *testing.T) {
	f := newFake(t)
	f.pages[""] = `{"responseMetadata":{},"records":[]}`
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(time.Hour))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if err != nil || len(res.Items) != 0 || len(f.catalogBatch) != 0 {
		t.Fatalf("res = %+v, err = %v, catalog calls = %v", res, err, f.catalogBatch)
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
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(time.Hour))
	_, err := f.connector().FetchLibrary(ctx, acct, blob)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestIsGame(t *testing.T) {
	cat := func(paths ...string) catalogItem {
		var ci catalogItem
		for _, p := range paths {
			ci.Categories = append(ci.Categories, struct {
				Path string `json:"path"`
			}{p})
		}
		return ci
	}
	dlc := cat("applications")
	dlc.MainGameItem = &struct {
		ID string `json:"id"`
	}{"x"}
	tests := []struct {
		name string
		ci   catalogItem
		want bool
	}{
		{"game", cat("games", "applications"), true},
		{"applications only", cat("applications"), true},
		{"edition", cat("games/edition/base"), true},
		{"dlc", dlc, false},
		{"launchable addon", cat("addons/launchable", "addons", "applications"), false},
		{"mod", cat("mods", "applications"), false},
		{"digital extra", cat("digitalextras", "applications"), false},
		{"engine plugin", cat("plugins/engine", "applications"), false},
		{"asset", cat("assets"), false},
		{"no categories", cat(), false},
	}
	for _, tc := range tests {
		if got := isGame(tc.ci); got != tc.want {
			t.Errorf("%s: isGame = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestKeepRecord(t *testing.T) {
	ok := libraryRecord{Namespace: "ns", CatalogItemID: "id", AppName: "App", SandboxType: "PUBLIC"}
	if !keepRecord(ok) {
		t.Fatal("public record dropped")
	}
	for name, r := range map[string]libraryRecord{
		"ue":         {Namespace: "ue", CatalogItemID: "id", AppName: "App"},
		"private":    {Namespace: "ns", CatalogItemID: "id", AppName: "App", SandboxType: "private"},
		"no app":     {Namespace: "ns", CatalogItemID: "id", AppName: " "},
		"no catalog": {Namespace: "ns", AppName: "App"},
	} {
		if keepRecord(r) {
			t.Errorf("%s: record kept", name)
		}
	}
}

func TestPickImage(t *testing.T) {
	imgs := []keyImage{
		{Type: "DieselGameBoxLogo", URL: "https://x.example.com/logo.png", Width: 900, Height: 300},
		{Type: "Screenshot", URL: "https://x.example.com/shot.png", Width: 1920, Height: 1080},
		{Type: "Thumbnail", URL: "https://x.example.com/thumb.png", Width: 1920, Height: 1080},
		{Type: "AndroidIcon", URL: "https://x.example.com/icon.png", Width: 200, Height: 300},
	}
	if got := pickImage(imgs, heroTypes, false); got != "https://x.example.com/thumb.png" {
		t.Errorf("hero = %q", got)
	}
	if got := pickImage(imgs, coverTypes, true); got != "" {
		t.Errorf("cover = %q, want none", got)
	}
	imgs = append(imgs, keyImage{Type: "OfferImageTall", URL: "//x.example.com/tall.png"})
	if got := pickImage(imgs, coverTypes, true); got != "https://x.example.com/tall.png" {
		t.Errorf("cover = %q", got)
	}
}

func TestLaunchRef(t *testing.T) {
	got := launchRef(owned{"ns", "cat", "App Name"})
	if want := "com.epicgames.launcher://apps/ns%3Acat%3AApp%20Name?action=launch&silent=true"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// assertNoLeak checks that an error never contains tokens, secrets, the fake
// server address or upstream body text.
func assertNoLeak(t *testing.T, err error, f *fake) {
	t.Helper()
	msg := err.Error()
	for _, bad := range []string{clientSecret, "fake-access", "fake-refresh", "secret-detail-should-not-leak", f.srv.URL, testAccountID, testCode} {
		if strings.Contains(msg, bad) {
			t.Errorf("error leaks %q: %v", bad, err)
		}
	}
}

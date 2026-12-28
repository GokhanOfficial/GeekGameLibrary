// SPDX-License-Identifier: AGPL-3.0-or-later

package steam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

const (
	testSteamID     = "76561190000000001"
	testInstanceKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	testOwnKey      = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	testCallback    = "https://ggl.example.com/api/link/steam/callback?state=tok123"
	testRealm       = "https://ggl.example.com"
)

var testNow = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fakeSteam stands in for steamcommunity.com and api.steampowered.com.
type fakeSteam struct {
	srv *httptest.Server

	mu           sync.Mutex
	isValid      bool
	checkForm    url.Values
	ownedStatus  int
	ownedBody    string
	ownedKeys    []string // x-webapi-key header per owned-games request
	ownedQueries []string
	itemsStatus  int
	itemsBody    string
	itemsCalls   [][]int64
	itemsKeys    []string
	summaryBody  string
	summaryCalls int
}

func newFake(t *testing.T) *fakeSteam {
	t.Helper()
	f := &fakeSteam{
		isValid:     true,
		ownedStatus: http.StatusOK,
		ownedBody:   fixture(t, "owned_games.json"),
		itemsStatus: http.StatusOK,
		itemsBody:   fixture(t, "store_items.json"),
		summaryBody: fixture(t, "player_summaries.json"),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/openid/login", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method != http.MethodPost {
			http.Error(w, "post only", http.StatusMethodNotAllowed)
			return
		}
		_ = r.ParseForm()
		f.checkForm = r.PostForm
		fmt.Fprintf(w, "ns:http://specs.openid.net/auth/2.0\nis_valid:%t\n", f.isValid)
	})
	mux.HandleFunc("/IPlayerService/GetOwnedGames/v1/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.ownedKeys = append(f.ownedKeys, r.Header.Get("x-webapi-key"))
		f.ownedQueries = append(f.ownedQueries, r.URL.RawQuery)
		w.WriteHeader(f.ownedStatus)
		if f.ownedStatus == http.StatusOK {
			fmt.Fprint(w, f.ownedBody)
		}
	})
	mux.HandleFunc("/IStoreBrowseService/GetItems/v1/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.itemsKeys = append(f.itemsKeys, r.Header.Get("x-webapi-key"))
		var in struct {
			IDs []struct {
				AppID int64 `json:"appid"`
			} `json:"ids"`
		}
		_ = json.Unmarshal([]byte(r.URL.Query().Get("input_json")), &in)
		ids := make([]int64, len(in.IDs))
		for i, id := range in.IDs {
			ids[i] = id.AppID
		}
		f.itemsCalls = append(f.itemsCalls, ids)
		w.WriteHeader(f.itemsStatus)
		if f.itemsStatus == http.StatusOK {
			fmt.Fprint(w, f.itemsBody)
		}
	})
	mux.HandleFunc("/ISteamUser/GetPlayerSummaries/v2/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.summaryCalls++
		fmt.Fprint(w, f.summaryBody)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSteam) connector(apiKey string) *Connector {
	return New(Options{
		HTTPClient:       f.srv.Client(),
		APIKey:           apiKey,
		Realm:            testRealm,
		CommunityBaseURL: f.srv.URL,
		APIBaseURL:       f.srv.URL,
		StoreBaseURL:     "https://store.example.com",
		AssetBaseURL:     "https://assets.example.com/store_item_assets",
		Now:              func() time.Time { return testNow },
	})
}

func credsWithKey(t *testing.T, key string) []byte {
	t.Helper()
	b, err := WithAPIKey(nil, key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestStoreAndInterface(t *testing.T) {
	var c stores.Connector = New(Options{})
	if c.Store() != stores.Steam {
		t.Fatalf("Store() = %q", c.Store())
	}
}

func TestBeginLink(t *testing.T) {
	f := newFake(t)
	c := f.connector("")
	start, err := c.BeginLink(context.Background(), stores.BeginLinkRequest{CallbackURL: testCallback})
	if err != nil {
		t.Fatal(err)
	}
	if start.Mode != stores.LinkRedirect || start.PendingState != nil || start.PasteHint != "" {
		t.Fatalf("unexpected start: %+v", start)
	}
	u, err := url.Parse(start.URL)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Scheme + "://" + u.Host + u.Path; got != f.srv.URL+"/openid/login" {
		t.Errorf("endpoint = %q", got)
	}
	want := map[string]string{
		"openid.ns":         "http://specs.openid.net/auth/2.0",
		"openid.mode":       "checkid_setup",
		"openid.return_to":  testCallback,
		"openid.realm":      testRealm,
		"openid.identity":   "http://specs.openid.net/auth/2.0/identifier_select",
		"openid.claimed_id": "http://specs.openid.net/auth/2.0/identifier_select",
	}
	q := u.Query()
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
}

func TestBeginLinkDefaults(t *testing.T) {
	c := New(Options{})
	start, err := c.BeginLink(context.Background(), stores.BeginLinkRequest{CallbackURL: testCallback})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(start.URL, "https://steamcommunity.com/openid/login?") {
		t.Errorf("default endpoint wrong: %s", start.URL)
	}
	// Realm falls back to the callback origin.
	u, _ := url.Parse(start.URL)
	if got := u.Query().Get("openid.realm"); got != testRealm {
		t.Errorf("realm = %q", got)
	}
	if _, err := c.BeginLink(context.Background(), stores.BeginLinkRequest{CallbackURL: "/relative"}); !errors.Is(err, stores.ErrInvalidInput) {
		t.Errorf("relative callback: %v", err)
	}
}

// assertion builds the query Steam would append to the callback.
func assertion(base string, mutate func(url.Values)) url.Values {
	q := url.Values{}
	q.Set("state", "tok123")
	q.Set("openid.ns", "http://specs.openid.net/auth/2.0")
	q.Set("openid.mode", "id_res")
	q.Set("openid.op_endpoint", base+"/openid/login")
	q.Set("openid.claimed_id", base+"/openid/id/"+testSteamID)
	q.Set("openid.identity", base+"/openid/id/"+testSteamID)
	q.Set("openid.return_to", testCallback)
	q.Set("openid.response_nonce", testNow.Add(-30*time.Second).Format(nonceLayout)+"abcDEF123")
	q.Set("openid.assoc_handle", "1234567890")
	q.Set("openid.signed", "signed,op_endpoint,claimed_id,identity,return_to,response_nonce,assoc_handle")
	q.Set("openid.sig", "c2lnbmF0dXJl")
	if mutate != nil {
		mutate(q)
	}
	return q
}

func TestCompleteLink(t *testing.T) {
	tests := []struct {
		name      string
		mutate    func(url.Values)
		isValid   bool
		callback  string
		wantErr   error
		wantCheck bool // should the verification POST have happened
	}{
		{name: "success", isValid: true, wantCheck: true},
		// An OpenID provider may validate another copy than the one read here.
		{name: "duplicate identity", isValid: true, wantErr: stores.ErrInvalidInput,
			mutate: func(q url.Values) {
				other := strings.Replace(q.Get("openid.claimed_id"), "0001", "0002", 1)
				q["openid.claimed_id"] = []string{q.Get("openid.claimed_id"), other}
				q["openid.identity"] = []string{q.Get("openid.identity"), other}
			}},
		{name: "duplicate signature", isValid: true, wantErr: stores.ErrInvalidInput,
			mutate: func(q url.Values) { q.Add("openid.sig", "b3RoZXI=") }},
		{name: "return_to carries extra openid params", isValid: true, wantCheck: true,
			mutate: func(q url.Values) { q.Set("openid.return_to", testCallback+"&openid.junk=1") }},
		{name: "bad claimed_id host", isValid: true, wantErr: stores.ErrInvalidInput,
			mutate: func(q url.Values) {
				q.Set("openid.claimed_id", "https://evil.example.com/openid/id/"+testSteamID)
				q.Set("openid.identity", "https://evil.example.com/openid/id/"+testSteamID)
			}},
		{name: "bad claimed_id not a steamid", isValid: true, wantErr: stores.ErrInvalidInput,
			mutate: func(q url.Values) {
				q.Set("openid.claimed_id", q.Get("openid.op_endpoint")[:len(q.Get("openid.op_endpoint"))-len("/openid/login")]+"/openid/id/12345")
				q.Set("openid.identity", q.Get("openid.claimed_id"))
			}},
		{name: "identity differs from claimed_id", isValid: true, wantErr: stores.ErrInvalidInput,
			mutate: func(q url.Values) {
				q.Set("openid.identity", strings.Replace(q.Get("openid.identity"), "0001", "0002", 1))
			}},
		{name: "mismatched return_to path", isValid: true, wantErr: stores.ErrInvalidInput,
			mutate: func(q url.Values) {
				q.Set("openid.return_to", "https://ggl.example.com/other/callback?state=tok123")
			}},
		{name: "mismatched return_to state", isValid: true, wantErr: stores.ErrInvalidInput,
			mutate: func(q url.Values) {
				q.Set("openid.return_to", "https://ggl.example.com/api/link/steam/callback?state=other")
			}},
		{name: "mismatched return_to host", isValid: true, wantErr: stores.ErrInvalidInput,
			mutate: func(q url.Values) {
				q.Set("openid.return_to", "https://evil.example.com/api/link/steam/callback?state=tok123")
			}},
		{name: "wrong op_endpoint", isValid: true, wantErr: stores.ErrInvalidInput,
			mutate: func(q url.Values) { q.Set("openid.op_endpoint", "https://evil.example.com/openid/login") }},
		{name: "is_valid false", isValid: false, wantErr: stores.ErrInvalidInput, wantCheck: true},
		{name: "stale nonce", isValid: true, wantErr: stores.ErrLinkExpired,
			mutate: func(q url.Values) {
				q.Set("openid.response_nonce", testNow.Add(-6*time.Minute).Format(nonceLayout)+"x")
			}},
		{name: "future nonce", isValid: true, wantErr: stores.ErrLinkExpired,
			mutate: func(q url.Values) {
				q.Set("openid.response_nonce", testNow.Add(10*time.Minute).Format(nonceLayout)+"x")
			}},
		{name: "garbage nonce", isValid: true, wantErr: stores.ErrInvalidInput,
			mutate: func(q url.Values) { q.Set("openid.response_nonce", "nope") }},
		{name: "mode cancel", isValid: true, wantErr: stores.ErrInvalidInput,
			mutate: func(q url.Values) { q.Set("openid.mode", "cancel") }},
		{name: "claimed_id not signed", isValid: true, wantErr: stores.ErrInvalidInput,
			mutate: func(q url.Values) { q.Set("openid.signed", "signed,op_endpoint,return_to,response_nonce") }},
		{name: "wrong namespace", isValid: true, wantErr: stores.ErrInvalidInput,
			mutate: func(q url.Values) { q.Set("openid.ns", "http://example.com/other") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.isValid = tt.isValid
			c := f.connector(testInstanceKey)
			acct, err := c.CompleteLink(context.Background(), stores.CompleteLinkRequest{
				CallbackURL:   testCallback,
				CallbackQuery: assertion(f.srv.URL, tt.mutate),
			})
			f.mu.Lock()
			checked := f.checkForm != nil
			f.mu.Unlock()
			if checked != tt.wantCheck {
				t.Errorf("check_authentication called = %v, want %v", checked, tt.wantCheck)
			}
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				if acct.ExternalID != "" {
					t.Errorf("account returned despite error: %+v", acct)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if acct.ExternalID != testSteamID {
				t.Errorf("ExternalID = %q", acct.ExternalID)
			}
			if acct.DisplayName != "Fixture Player" {
				t.Errorf("DisplayName = %q", acct.DisplayName)
			}
			if string(acct.Credentials) != `{"v":1}` {
				t.Errorf("Credentials = %s", acct.Credentials)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.checkForm.Get("openid.mode") != "check_authentication" {
				t.Errorf("verification mode = %q", f.checkForm.Get("openid.mode"))
			}
			if f.checkForm.Get("openid.sig") != "c2lnbmF0dXJl" || f.checkForm.Get("openid.assoc_handle") != "1234567890" {
				t.Errorf("verification POST lost assertion params: %v", f.checkForm)
			}
			if f.checkForm.Has("state") {
				t.Errorf("non-openid params must not be forwarded: %v", f.checkForm)
			}
		})
	}
}

func TestCompleteLinkDisplayNameFallback(t *testing.T) {
	t.Run("no instance key", func(t *testing.T) {
		f := newFake(t)
		acct, err := f.connector("").CompleteLink(context.Background(), stores.CompleteLinkRequest{
			CallbackURL: testCallback, CallbackQuery: assertion(f.srv.URL, nil),
		})
		if err != nil || acct.DisplayName != testSteamID {
			t.Fatalf("acct=%+v err=%v", acct, err)
		}
		if f.summaryCalls != 0 {
			t.Error("summaries requested without a key")
		}
	})
	t.Run("malformed summary", func(t *testing.T) {
		f := newFake(t)
		f.summaryBody = `{"response":{"players":[]}}`
		acct, err := f.connector(testInstanceKey).CompleteLink(context.Background(), stores.CompleteLinkRequest{
			CallbackURL: testCallback, CallbackQuery: assertion(f.srv.URL, nil),
		})
		if err != nil || acct.DisplayName != testSteamID {
			t.Fatalf("acct=%+v err=%v", acct, err)
		}
	})
}

func TestWithAPIKey(t *testing.T) {
	base := []byte(`{"v":1}`)
	with, err := WithAPIKey(base, "  "+testOwnKey+" ")
	if err != nil {
		t.Fatal(err)
	}
	var cr credentials
	if err := json.Unmarshal(with, &cr); err != nil || cr.V != 1 || cr.APIKey != testOwnKey {
		t.Fatalf("round trip: %s %v", with, err)
	}
	// Replacing and removing.
	again, _ := WithAPIKey(with, testInstanceKey)
	if !strings.Contains(string(again), testInstanceKey) || strings.Contains(string(again), testOwnKey) {
		t.Errorf("key not replaced: %s", again)
	}
	cleared, err := WithAPIKey(again, "")
	if err != nil || string(cleared) != `{"v":1}` {
		t.Errorf("cleared = %s, %v", cleared, err)
	}
	fromNil, err := WithAPIKey(nil, testOwnKey)
	if err != nil || !strings.Contains(string(fromNil), `"api_key"`) {
		t.Errorf("nil creds: %s %v", fromNil, err)
	}
	if _, err := WithAPIKey([]byte("not json"), testOwnKey); !errors.Is(err, stores.ErrNeedsReauth) {
		t.Errorf("garbage creds: %v", err)
	}
}

func TestFetchLibrary(t *testing.T) {
	f := newFake(t)
	c := f.connector(testInstanceKey)
	res, err := c.FetchLibrary(context.Background(), stores.AccountRef{ID: 7, ExternalID: testSteamID}, []byte(`{"v":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 3 {
		t.Fatalf("items = %d", len(res.Items))
	}
	if res.Credentials != nil {
		t.Errorf("credentials must not be rotated: %s", res.Credentials)
	}

	one := res.Items[0]
	if one.ProductID != "10001" || one.Title != "Fixture Game One" {
		t.Errorf("item one: %+v", one)
	}
	if one.PlaytimeMinutes == nil || *one.PlaytimeMinutes != 125 {
		t.Errorf("playtime = %v", one.PlaytimeMinutes)
	}
	if one.LastPlayedAt == nil || !one.LastPlayedAt.Equal(time.Unix(1700000000, 0)) || one.LastPlayedAt.Location() != time.UTC {
		t.Errorf("last played = %v", one.LastPlayedAt)
	}
	if one.LaunchRef != "steam://rungameid/10001" {
		t.Errorf("launch = %q", one.LaunchRef)
	}
	if one.StoreURL != "https://store.example.com/app/10001" {
		t.Errorf("store url = %q", one.StoreURL)
	}
	if one.ExternalIDs["steam"] != "10001" {
		t.Errorf("external ids = %v", one.ExternalIDs)
	}
	if want := "https://assets.example.com/store_item_assets/steam/apps/10001/library_600x900.jpg?t=1700000001"; one.CoverURL != want {
		t.Errorf("cover = %q, want %q", one.CoverURL, want)
	}
	if want := "https://assets.example.com/store_item_assets/steam/apps/10001/0123456789abcdef0123456789abcdef01234567/header.jpg?t=1700000001"; one.HeroURL != want {
		t.Errorf("hero = %q, want %q", one.HeroURL, want)
	}

	two := res.Items[1]
	if two.LastPlayedAt != nil {
		t.Errorf("never played must be nil, got %v", two.LastPlayedAt)
	}
	if two.PlaytimeMinutes == nil || *two.PlaytimeMinutes != 0 {
		t.Errorf("playtime two = %v", two.PlaytimeMinutes)
	}
	// No library_capsule in the assets: cover falls back to the header.
	if want := "https://assets.example.com/store_item_assets/steam/apps/10002/fedcba9876543210fedcba9876543210fedcba98/header.jpg?t=1700000002"; two.CoverURL != want {
		t.Errorf("cover two = %q", two.CoverURL)
	}
	if want := "https://assets.example.com/store_item_assets/steam/apps/10002/fedcba9876543210fedcba9876543210fedcba98/header.jpg?t=1700000002"; two.HeroURL != want {
		t.Errorf("hero two = %q", two.HeroURL)
	}

	// App the store lookup could not resolve: classic URLs.
	three := res.Items[2]
	if want := "https://assets.example.com/store_item_assets/steam/apps/10003/library_600x900.jpg"; three.CoverURL != want {
		t.Errorf("cover three = %q", three.CoverURL)
	}
	if want := "https://assets.example.com/store_item_assets/steam/apps/10003/header.jpg"; three.HeroURL != want {
		t.Errorf("hero three = %q", three.HeroURL)
	}

	// Request hygiene: key in the header only, never in a URL.
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.ownedKeys) != 1 || f.ownedKeys[0] != testInstanceKey {
		t.Errorf("owned-games key header = %v", f.ownedKeys)
	}
	q, _ := url.ParseQuery(f.ownedQueries[0])
	if q.Has("key") || strings.Contains(f.ownedQueries[0], testInstanceKey) {
		t.Errorf("API key leaked into the query: %s", f.ownedQueries[0])
	}
	for k, want := range map[string]string{"steamid": testSteamID, "include_appinfo": "1", "include_played_free_games": "1", "skip_unvetted_apps": "0"} {
		if q.Get(k) != want {
			t.Errorf("query %s = %q, want %q", k, q.Get(k), want)
		}
	}
	if len(f.itemsCalls) != 1 || len(f.itemsCalls[0]) != 3 || f.itemsKeys[0] != "" {
		t.Errorf("artwork calls = %v keys=%v", f.itemsCalls, f.itemsKeys)
	}
}

func TestFetchLibraryUsesAccountKey(t *testing.T) {
	f := newFake(t)
	c := f.connector(testInstanceKey)
	if _, err := c.FetchLibrary(context.Background(), stores.AccountRef{ExternalID: testSteamID}, credsWithKey(t, testOwnKey)); err != nil {
		t.Fatal(err)
	}
	if len(f.ownedKeys) != 1 || f.ownedKeys[0] != testOwnKey {
		t.Errorf("used key %v, want the account key", f.ownedKeys)
	}
}

func TestFetchLibraryBatchesArtwork(t *testing.T) {
	f := newFake(t)
	var games []string
	for i := 1; i <= 250; i++ {
		games = append(games, fmt.Sprintf(`{"appid":%d,"name":"G%d","playtime_forever":1}`, 20000+i, i))
	}
	f.ownedBody = fmt.Sprintf(`{"response":{"game_count":250,"games":[%s]}}`, strings.Join(games, ","))
	res, err := f.connector(testInstanceKey).FetchLibrary(context.Background(), stores.AccountRef{ExternalID: testSteamID}, nil)
	if err != nil || len(res.Items) != 250 {
		t.Fatalf("items=%d err=%v", len(res.Items), err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var sizes []int
	for _, ids := range f.itemsCalls {
		sizes = append(sizes, len(ids))
	}
	slices.Sort(sizes)
	if !slices.Equal(sizes, []int{50, 100, 100}) {
		t.Errorf("batches = %d", len(f.itemsCalls))
	}
}

func TestFetchLibraryErrors(t *testing.T) {
	tests := []struct {
		name      string
		ownedBody string
		status    int
		creds     []byte
		apiKey    string
		wantErr   error
		wantItems bool // empty, non-nil Items
	}{
		{name: "private profile", ownedBody: "owned_private.json", status: 200, apiKey: testInstanceKey, wantErr: stores.ErrPrivateProfile},
		{name: "empty library", ownedBody: "owned_empty.json", status: 200, apiKey: testInstanceKey, wantItems: true},
		{name: "rate limited", status: 429, apiKey: testInstanceKey, wantErr: stores.ErrRateLimited},
		{name: "invalid account key 403", status: 403, apiKey: testInstanceKey, creds: []byte(`{"v":1,"api_key":"` + testOwnKey + `"}`), wantErr: ErrInvalidAPIKey},
		{name: "invalid account key 401 is needs-reauth", status: 401, apiKey: testInstanceKey, creds: []byte(`{"v":1,"api_key":"` + testOwnKey + `"}`), wantErr: stores.ErrNeedsReauth},
		{name: "instance key rejected is upstream", status: 403, apiKey: testInstanceKey, wantErr: stores.ErrUpstream},
		{name: "server error", status: 500, apiKey: testInstanceKey, wantErr: stores.ErrUpstream},
		{name: "unparseable body", ownedBody: "garbage", status: 200, apiKey: testInstanceKey, wantErr: stores.ErrUpstream},
		{name: "count without games", ownedBody: `{"response":{"game_count":5}}`, status: 200, apiKey: testInstanceKey, wantErr: stores.ErrUpstream},
		{name: "no key at all", status: 200, wantErr: ErrNoAPIKey},
		{name: "unreadable credentials", status: 200, apiKey: testInstanceKey, creds: []byte("junk"), wantErr: stores.ErrNeedsReauth},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			if tt.status != 0 {
				f.ownedStatus = tt.status
			}
			switch {
			case strings.HasSuffix(tt.ownedBody, ".json"):
				f.ownedBody = fixture(t, tt.ownedBody)
			case tt.ownedBody != "":
				f.ownedBody = tt.ownedBody
			}
			res, err := f.connector(tt.apiKey).FetchLibrary(context.Background(), stores.AccountRef{ExternalID: testSteamID}, tt.creds)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				if len(res.Items) != 0 {
					t.Errorf("items returned with error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantItems && (res.Items == nil || len(res.Items) != 0) {
				t.Errorf("want empty non-nil items, got %#v", res.Items)
			}
		})
	}
}

func TestFetchLibraryInvalidKeyIsBothClasses(t *testing.T) {
	f := newFake(t)
	f.ownedStatus = http.StatusForbidden
	_, err := f.connector("").FetchLibrary(context.Background(), stores.AccountRef{ExternalID: testSteamID}, credsWithKey(t, testOwnKey))
	if !errors.Is(err, ErrInvalidAPIKey) || !errors.Is(err, stores.ErrNeedsReauth) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), testOwnKey) {
		t.Error("error text contains the key")
	}
}

func TestFetchLibraryBadSteamID(t *testing.T) {
	f := newFake(t)
	_, err := f.connector(testInstanceKey).FetchLibrary(context.Background(), stores.AccountRef{ExternalID: "abc"}, nil)
	if !errors.Is(err, stores.ErrInvalidInput) {
		t.Fatalf("err = %v", err)
	}
}

func TestArtworkFailureNeverFailsFetch(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		classic bool // the answer proves there are no hashed assets
	}{
		{"server error", http.StatusInternalServerError, "", false},
		{"rate limited", http.StatusTooManyRequests, "", false},
		{"garbage body", http.StatusOK, "not json", false},
		{"apps left out", http.StatusOK, `{"response":{"store_items":[]}}`, true},
		{"hostile asset paths", http.StatusOK, `{"response":{"store_items":[{"id":10001,"success":1,"assets":{"asset_url_format":"https://evil.example.com/${FILENAME}","library_capsule":"x.jpg"}},{"id":10002,"success":1,"assets":{"asset_url_format":"steam/apps/10002/${FILENAME}","library_capsule":"../../evil.jpg","library_hero":"/abs.jpg"}}]}}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.itemsStatus = tt.status
			if tt.body != "" {
				f.itemsBody = tt.body
			}
			res, err := f.connector(testInstanceKey).FetchLibrary(context.Background(), stores.AccountRef{ExternalID: testSteamID}, nil)
			if err != nil {
				t.Fatalf("artwork failure failed the fetch: %v", err)
			}
			if len(res.Items) != 3 {
				t.Fatalf("items = %d", len(res.Items))
			}
			for _, it := range res.Items {
				// Without an answer the caller keeps the artwork it has.
				wantCover, wantHero := "", ""
				if tt.classic {
					base := "https://assets.example.com/store_item_assets/steam/apps/" + it.ProductID
					wantCover, wantHero = base+"/library_600x900.jpg", base+"/header.jpg"
				}
				if it.CoverURL != wantCover || it.HeroURL != wantHero {
					t.Errorf("%s artwork = %q, %q; want %q, %q", it.ProductID, it.CoverURL, it.HeroURL, wantCover, wantHero)
				}
			}
		})
	}
}

func TestFetchLibraryContextCancelled(t *testing.T) {
	f := newFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := f.connector(testInstanceKey).FetchLibrary(ctx, stores.AccountRef{ExternalID: testSteamID}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestValidateAPIKey(t *testing.T) {
	tests := []struct {
		name    string
		key     string
		steamID string
		status  int
		body    string
		wantErr error
	}{
		{name: "valid", key: testOwnKey, steamID: testSteamID, status: 200, body: "owned_games.json"},
		{name: "valid empty library", key: testOwnKey, steamID: testSteamID, status: 200, body: "owned_empty.json"},
		{name: "malformed key", key: "short", steamID: testSteamID, wantErr: ErrInvalidAPIKey},
		{name: "rejected 403", key: testOwnKey, steamID: testSteamID, status: 403, wantErr: stores.ErrNeedsReauth},
		{name: "rejected 401", key: testOwnKey, steamID: testSteamID, status: 401, wantErr: ErrInvalidAPIKey},
		{name: "key cannot read private library", key: testOwnKey, steamID: testSteamID, status: 200, body: "owned_private.json", wantErr: ErrKeyCannotReadLibrary},
		{name: "private maps to ErrPrivateProfile", key: testOwnKey, steamID: testSteamID, status: 200, body: "owned_private.json", wantErr: stores.ErrPrivateProfile},
		{name: "rate limited", key: testOwnKey, steamID: testSteamID, status: 429, wantErr: stores.ErrRateLimited},
		{name: "upstream error", key: testOwnKey, steamID: testSteamID, status: 502, wantErr: stores.ErrUpstream},
		{name: "bad steam id", key: testOwnKey, steamID: "x", wantErr: stores.ErrInvalidInput},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			if tt.status != 0 {
				f.ownedStatus = tt.status
			}
			if tt.body != "" {
				f.ownedBody = fixture(t, tt.body)
			}
			err := f.connector(testInstanceKey).ValidateAPIKey(context.Background(), tt.key, tt.steamID)
			if tt.wantErr == nil {
				if err != nil {
					t.Fatal(err)
				}
				if len(f.ownedKeys) != 1 || f.ownedKeys[0] != tt.key {
					t.Errorf("validated with key %v", f.ownedKeys)
				}
				return
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestAssetURL(t *testing.T) {
	c := New(Options{})
	tests := []struct {
		format, file, want string
	}{
		{"steam/apps/620/${FILENAME}?t=5", "library_600x900.jpg", "https://shared.steamstatic.com/store_item_assets/steam/apps/620/library_600x900.jpg?t=5"},
		{"steam/apps/620/${FILENAME}", "abc/library_hero.jpg", "https://shared.steamstatic.com/store_item_assets/steam/apps/620/abc/library_hero.jpg"},
		{"steam/apps/620/${FILENAME}", "", ""},
		{"", "x.jpg", ""},
		{"steam/apps/620/nofilename", "x.jpg", ""},
		{"other/620/${FILENAME}", "x.jpg", ""},
		{"steam/apps/620/${FILENAME}", "../x.jpg", ""},
		{"steam/apps/620/${FILENAME}", "x.jpg?evil=1", ""},
		{"steam/apps/../../x/${FILENAME}", "x.jpg", ""},
		{"steam/apps/620/${FILENAME}", `a\b.jpg`, ""},
	}
	for _, tt := range tests {
		if got := c.assetURL(tt.format, tt.file); got != tt.want {
			t.Errorf("assetURL(%q,%q) = %q, want %q", tt.format, tt.file, got, tt.want)
		}
	}
}

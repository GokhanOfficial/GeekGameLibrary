// SPDX-License-Identifier: AGPL-3.0-or-later

package amazon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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
	testSerial  = "0123456789ABCDEF0123456789ABCDEF"
	testCode    = "ANfakeAuthCode0001"
	testAccount = "amzn1.account.FAKEACCOUNT0000000000000001"
)

// fake stands in for api.amazon.com and gaming.amazon.com. Fixtures are
// hand-written and anonymized.
type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex
	// registration
	registerStatus int
	registerBody   string // overrides the fixture
	registered     []map[string]any
	// token refresh
	refreshStatus int
	refreshes     int
	refreshError  string // body of a failing refresh; "" = InvalidValue
	// deregistration
	deregisterStatus int
	deregistered     []string
	// entitlements: nextToken -> fixture ("" = first page)
	pages      map[string]string
	pageFail   map[string]int
	tokensSent []any
	bearers    []string
	valid      map[string]bool
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{
		t:        t,
		pages:    map[string]string{"": "entitlements_page1.json", "fake-next-token-2": "entitlements_page2.json"},
		pageFail: map[string]int{},
		valid:    map[string]bool{"Atna|fake-access-1": true, "Atna|fake-access-2": true},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /auth/register", f.handleRegister)
	mux.HandleFunc("POST /auth/token", f.handleToken)
	mux.HandleFunc("POST /auth/deregister", f.handleDeregister)
	mux.HandleFunc("POST /api/distribution/entitlements", f.handleEntitlements)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) connector() *Connector {
	return New(Options{
		HTTPClient:    f.srv.Client(),
		APIBaseURL:    f.srv.URL,
		GamingBaseURL: f.srv.URL,
		Now:           func() time.Time { return testNow },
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

func decodeBody(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	if ct := r.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("content type %q", ct)
	}
	var m map[string]any
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		t.Errorf("decode body: %v", err)
	}
	return m
}

func (f *fake) handleRegister(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body := decodeBody(f.t, r)
	f.registered = append(f.registered, body)
	if f.registerStatus != 0 {
		w.WriteHeader(f.registerStatus)
		_, _ = w.Write([]byte(`{"response":{"error":{"code":"InvalidValue","message":"secret-detail-should-not-leak"}}}`))
		return
	}
	reg, _ := body["registration_data"].(map[string]any)
	serial, _ := reg["device_serial"].(string)
	out := f.registerBody
	if out == "" {
		out = string(fixture(f.t, "register.json"))
	}
	_, _ = w.Write([]byte(strings.ReplaceAll(out, "SERIAL_PLACEHOLDER", serial)))
}

func (f *fake) handleToken(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body := decodeBody(f.t, r)
	f.refreshes++
	if body["source_token"] != "Atnr|fake-refresh-1" || body["source_token_type"] != "refresh_token" ||
		body["requested_token_type"] != "access_token" || body["app_name"] != appName {
		f.t.Errorf("token: unexpected body fields")
	}
	if f.refreshStatus != 0 {
		w.WriteHeader(f.refreshStatus)
		body := f.refreshError
		if body == "" {
			body = `{"error":"InvalidValue","error_description":"secret-detail-should-not-leak"}`
		}
		_, _ = w.Write([]byte(body))
		return
	}
	_, _ = w.Write(fixture(f.t, "token_refresh.json"))
}

func (f *fake) handleDeregister(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deregistered = append(f.deregistered, r.Header.Get("Authorization"))
	if f.deregisterStatus != 0 {
		w.WriteHeader(f.deregisterStatus)
		return
	}
	_, _ = w.Write([]byte(`{"response":{"success":{}}}`))
}

func (f *fake) handleEntitlements(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("X-Amz-Target") != entitlementsTarget || r.Header.Get("Content-Encoding") != "amz-1.0" {
		f.t.Errorf("entitlements: launcher headers missing")
	}
	if r.Header.Get("Authorization") != "" {
		f.t.Errorf("entitlements: token must go in x-amzn-token only")
	}
	token := r.Header.Get("x-amzn-token")
	f.bearers = append(f.bearers, token)
	body := decodeBody(f.t, r)
	if body["keyId"] != entitlementsKeyID || body["hardwareHash"] != hardwareHash(testSerial) ||
		body["Operation"] != "GetEntitlements" || body["syncPoint"] != nil || body["maxResults"] != float64(50) {
		f.t.Errorf("entitlements: unexpected body %v", body)
	}
	if !f.valid[token] {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`Unauthorized`))
		return
	}
	f.tokensSent = append(f.tokensSent, body["nextToken"])
	next, _ := body["nextToken"].(string)
	if status := f.pageFail[next]; status != 0 {
		w.WriteHeader(status)
		return
	}
	name, ok := f.pages[next]
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if strings.HasPrefix(name, "{") {
		_, _ = w.Write([]byte(name))
		return
	}
	_, _ = w.Write(fixture(f.t, name))
}

func credsBlob(t testing.TB, access string, expiresAt time.Time) []byte {
	t.Helper()
	b, err := json.Marshal(credentials{V: 1, RefreshToken: "Atnr|fake-refresh-1", AccessToken: access, AccessExpiresAt: expiresAt, DeviceSerial: testSerial})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func pendingBlob(t testing.TB) []byte {
	t.Helper()
	b, err := json.Marshal(pendingState{V: 1, CodeVerifier: "fake-verifier-0000000000000000000000000000", Serial: testSerial, ClientID: clientIDFor(testSerial)})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var acct = stores.AccountRef{ID: 9, ExternalID: testAccount}

func TestBeginLink(t *testing.T) {
	c := New(Options{})
	ls, err := c.BeginLink(context.Background(), stores.BeginLinkRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if ls.Mode != stores.LinkPaste || ls.PasteHint != "amazon.redirect_url" {
		t.Fatalf("unexpected LinkStart: %+v", ls)
	}
	var p pendingState
	if err := json.Unmarshal(ls.PendingState, &p); err != nil {
		t.Fatal(err)
	}
	if p.V != 1 || !validSerial(p.Serial) || len(p.CodeVerifier) != 43 {
		t.Fatalf("pending state = %+v", p)
	}
	if want := hex.EncodeToString([]byte(p.Serial + "#A2UMVHOX7UP4V7")); p.ClientID != want {
		t.Fatalf("client id = %q, want %q", p.ClientID, want)
	}
	u, err := url.Parse(ls.URL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "https" || u.Host != "amazon.com" || u.Path != "/ap/signin" {
		t.Fatalf("sign-in URL = %s", ls.URL)
	}
	q := u.Query()
	sum := sha256.Sum256([]byte(p.CodeVerifier))
	want := map[string]string{
		"openid.oa2.client_id":             "device:" + p.ClientID,
		"openid.oa2.scope":                 "device_auth_access",
		"openid.oa2.response_type":         "code",
		"openid.oa2.code_challenge_method": "S256",
		"openid.oa2.code_challenge":        base64.RawURLEncoding.EncodeToString(sum[:]),
		"openid.assoc_handle":              "amzn_sonic_games_launcher",
		"pageId":                           "amzn_sonic_games_launcher",
		"openid.mode":                      "checkid_setup",
		"openid.return_to":                 "https://www.amazon.com",
		"marketPlaceId":                    "ATVPDKIKX0DER",
		"openid.pape.max_auth_age":         "0",
	}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	if strings.Contains(ls.URL, p.CodeVerifier) {
		t.Error("the sign-in URL must not carry the code verifier")
	}
	ls2, _ := c.BeginLink(context.Background(), stores.BeginLinkRequest{})
	if bytes.Equal(ls.PendingState, ls2.PendingState) {
		t.Error("pending state must be random per flow")
	}
	if c.Store() != stores.Amazon {
		t.Errorf("Store() = %q", c.Store())
	}
}

func TestCompleteLinkInputs(t *testing.T) {
	tests := []struct{ name, input string }{
		{"full redirect URL", "https://www.amazon.com/?openid.assoc_handle=amzn_sonic_games_launcher&openid.oa2.authorization_code=" + testCode + "&openid.mode=id_res"},
		{"code first", "https://www.amazon.com/?openid.oa2.authorization_code=" + testCode},
		{"fragment", "https://www.amazon.com/#openid.oa2.authorization_code=" + testCode},
		{"query only", "openid.oa2.authorization_code=" + testCode + "&openid.mode=id_res"},
		{"bare code", testCode},
		{"padded and quoted", "  \"" + testCode + "\"\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			acc, err := f.connector().CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: tc.input, PendingState: pendingBlob(t)})
			if err != nil {
				t.Fatal(err)
			}
			if len(f.registered) != 1 {
				t.Fatalf("registrations = %d", len(f.registered))
			}
			auth := f.registered[0]["auth_data"].(map[string]any)
			reg := f.registered[0]["registration_data"].(map[string]any)
			if auth["authorization_code"] != testCode || auth["client_id"] != clientIDFor(testSerial) ||
				auth["code_verifier"] != "fake-verifier-0000000000000000000000000000" || auth["code_algorithm"] != "SHA-256" ||
				auth["client_domain"] != "DeviceLegacy" || reg["device_serial"] != testSerial || reg["device_type"] != "A2UMVHOX7UP4V7" {
				t.Fatalf("register body = %v", f.registered[0])
			}
			if acc.ExternalID != testAccount || acc.DisplayName != "Example" || !acc.CredentialsExpireAt.IsZero() {
				t.Fatalf("account = %q / %q / %v", acc.ExternalID, acc.DisplayName, acc.CredentialsExpireAt)
			}
			var cr credentials
			if err := json.Unmarshal(acc.Credentials, &cr); err != nil {
				t.Fatal(err)
			}
			if cr.V != 1 || cr.RefreshToken != "Atnr|fake-refresh-1" || cr.AccessToken != "Atna|fake-access-1" ||
				cr.DeviceSerial != testSerial || !cr.AccessExpiresAt.Equal(testNow.Add(time.Hour)) {
				t.Fatalf("credentials = %+v", cr)
			}
			for _, bad := range []string{"private-key", "adp", "cookie", "Example Player"} {
				if strings.Contains(string(acc.Credentials), bad) {
					t.Errorf("credentials keep %q", bad)
				}
			}
		})
	}
}

func TestCompleteLinkGarbage(t *testing.T) {
	for _, in := range []string{
		"",
		"   ",
		"short",
		"hello world",
		"https://www.amazon.com/",
		"https://www.amazon.com/?openid.mode=cancel",
		"https://www.amazon.com/?openid.oa2.authorization_code=",
		"https://www.amazon.com/?openid.oa2.authorization_code=bad code",
		"openid.oa2.authorization_code=",
		`{"code":"ANfakeAuthCode0001"}`,
		strings.Repeat("a", 600),
	} {
		t.Run(in, func(t *testing.T) {
			f := newFake(t)
			_, err := f.connector().CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: in, PendingState: pendingBlob(t)})
			if !errors.Is(err, stores.ErrInvalidInput) {
				t.Fatalf("err = %v, want ErrInvalidInput", err)
			}
			if len(f.registered) != 0 {
				t.Fatal("registration was attempted for garbage input")
			}
		})
	}
}

func TestCompleteLinkBadPendingState(t *testing.T) {
	mismatch, _ := json.Marshal(pendingState{V: 1, CodeVerifier: "v", Serial: testSerial, ClientID: "deadbeef"})
	lower, _ := json.Marshal(pendingState{V: 1, CodeVerifier: "v", Serial: strings.ToLower(testSerial), ClientID: clientIDFor(strings.ToLower(testSerial))})
	for name, ps := range map[string][]byte{
		"nil":             nil,
		"garbage":         []byte("nope"),
		"wrong version":   []byte(`{"v":2}`),
		"client mismatch": mismatch,
		"bad serial":      lower,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			_, err := f.connector().CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: testCode, PendingState: ps})
			if !errors.Is(err, stores.ErrLinkExpired) {
				t.Fatalf("err = %v, want ErrLinkExpired", err)
			}
			if len(f.registered) != 0 {
				t.Fatal("registration was attempted")
			}
		})
	}
}

func TestCompleteLinkRegisterFailure(t *testing.T) {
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
			f.registerStatus = tc.status
			_, err := f.connector().CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: testCode, PendingState: pendingBlob(t)})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			assertNoLeak(t, err, f)
		})
	}
	t.Run("incomplete success", func(t *testing.T) {
		f := newFake(t)
		f.registerBody = `{"response":{"success":{"tokens":{"bearer":{"access_token":"Atna|fake-access-1"}}}}}`
		_, err := f.connector().CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: testCode, PendingState: pendingBlob(t)})
		if !errors.Is(err, stores.ErrUpstream) {
			t.Fatalf("err = %v, want ErrUpstream", err)
		}
	})
	t.Run("serial mismatch", func(t *testing.T) {
		f := newFake(t)
		f.registerBody = strings.ReplaceAll(string(fixture(t, "register.json")), "SERIAL_PLACEHOLDER", "FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF")
		_, err := f.connector().CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: testCode, PendingState: pendingBlob(t)})
		if !errors.Is(err, stores.ErrUpstream) {
			t.Fatalf("err = %v, want ErrUpstream", err)
		}
	})
}

func TestCompleteLinkIdentityFallbacks(t *testing.T) {
	base := string(fixture(t, "register.json"))
	tests := []struct {
		name, body, wantID, wantName string
	}{
		{"full name", strings.Replace(base, `"given_name": "Example"`, `"given_name": ""`, 1), testAccount, "Example Player"},
		{"generic name", strings.NewReplacer(`"given_name": "Example"`, `"given_name": ""`, `"name": "Example Player"`, `"name": ""`).Replace(base), testAccount, "Amazon account"},
		{"customer id", strings.Replace(base, `"user_id": "amzn1.account.FAKEACCOUNT0000000000000001"`, `"user_id": ""`, 1), testAccount, "Example"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.registerBody = tc.body
			acc, err := f.connector().CompleteLink(context.Background(), stores.CompleteLinkRequest{Input: testCode, PendingState: pendingBlob(t)})
			if err != nil || acc.ExternalID != tc.wantID || acc.DisplayName != tc.wantName {
				t.Fatalf("account = %q / %q, err = %v", acc.ExternalID, acc.DisplayName, err)
			}
		})
	}
}

func TestFetchLibraryValidToken(t *testing.T) {
	f := newFake(t)
	res, err := f.connector().FetchLibrary(context.Background(), acct, credsBlob(t, "Atna|fake-access-1", testNow.Add(30*time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	if res.Credentials != nil || f.refreshes != 0 {
		t.Fatalf("nothing should have been refreshed")
	}
	if fmt.Sprint(f.tokensSent) != "[<nil> fake-next-token-2]" {
		t.Fatalf("nextToken sequence = %v", f.tokensSent)
	}
	var ids []string
	for _, it := range res.Items {
		ids = append(ids, it.ProductID)
	}
	want := []string{
		"amzn1.adg.product.00000000-0000-0000-0000-00000000a001",
		"amzn1.adg.product.00000000-0000-0000-0000-00000000c003",
		"amzn1.adg.product.00000000-0000-0000-0000-00000000d004",
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("items = %v, want %v", ids, want)
	}
	quest := res.Items[0]
	if quest.Title != "Example Quest" ||
		quest.CoverURL != "https://m.media-amazon.com/images/I/fake-quest-icon.jpg" ||
		quest.HeroURL != "https://m.media-amazon.com/images/I/fake-quest-bg2.jpg" ||
		quest.LaunchRef != "amazon-games://play/amzn1.adg.product.00000000-0000-0000-0000-00000000a001" ||
		quest.StoreURL != "" || quest.PlaytimeMinutes != nil {
		t.Fatalf("quest = %+v", quest)
	}
	if quest.ExternalIDs["amazon_product"] != want[0] || quest.ExternalIDs["amazon_asin"] != "B000FAKE01" || len(quest.ExternalIDs) != 2 {
		t.Fatalf("external ids = %v", quest.ExternalIDs)
	}
	racer := res.Items[1]
	if racer.Title != "Example Racer" || racer.CoverURL != "" ||
		racer.HeroURL != "https://m.media-amazon.com/images/I/fake-racer-bg1.jpg" || len(racer.ExternalIDs) != 1 {
		t.Fatalf("racer = %+v", racer)
	}
	bare := res.Items[2]
	if bare.Title != "Amazon "+want[2] || bare.CoverURL != "" || bare.HeroURL != "" {
		t.Fatalf("item without details = %+v", bare)
	}
}

func TestFetchLibraryRefreshesNearExpiry(t *testing.T) {
	f := newFake(t)
	res, err := f.connector().FetchLibrary(context.Background(), acct, credsBlob(t, "Atna|fake-access-1", testNow.Add(time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	if f.refreshes != 1 {
		t.Fatalf("refreshes = %d", f.refreshes)
	}
	var cr credentials
	if err := json.Unmarshal(res.Credentials, &cr); err != nil {
		t.Fatal(err)
	}
	if cr.AccessToken != "Atna|fake-access-2" || cr.RefreshToken != "Atnr|fake-refresh-1" || cr.DeviceSerial != testSerial ||
		!cr.AccessExpiresAt.Equal(testNow.Add(time.Hour)) {
		t.Fatalf("credentials = %+v", cr)
	}
	for _, b := range f.bearers {
		if b != "Atna|fake-access-2" {
			t.Errorf("entitlements used token %q after refresh", b)
		}
	}
	if len(res.Items) != 3 {
		t.Fatalf("items = %d", len(res.Items))
	}
}

func TestFetchLibraryRefreshRejected(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			f := newFake(t)
			f.refreshStatus = status
			res, err := f.connector().FetchLibrary(context.Background(), acct, credsBlob(t, "", time.Time{}))
			if !errors.Is(err, stores.ErrNeedsReauth) || res.Credentials != nil {
				t.Fatalf("res = %+v, err = %v", res, err)
			}
			assertNoLeak(t, err, f)
		})
	}
	t.Run("server error is not reauth", func(t *testing.T) {
		f := newFake(t)
		f.refreshStatus = http.StatusServiceUnavailable
		_, err := f.connector().FetchLibrary(context.Background(), acct, credsBlob(t, "", time.Time{}))
		if !errors.Is(err, stores.ErrUpstream) {
			t.Fatalf("err = %v, want ErrUpstream", err)
		}
	})
}

// Only Amazon saying that the token is bad disconnects the account.
func TestFetchLibraryRefreshErrorClasses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"html 403", http.StatusForbidden, `<html>InvalidToken</html>`, stores.ErrUpstream},
		{"html 400", http.StatusBadRequest, `<html></html>`, stores.ErrUpstream},
		{"no code", http.StatusUnauthorized, `{}`, stores.ErrUpstream},
		{"invalid client", http.StatusBadRequest, `{"error":"invalid_client"}`, stores.ErrUpstream},
		{"other code", http.StatusBadRequest, `{"response":{"error":{"code":"MissingValue"}}}`, stores.ErrUpstream},
		{"invalid token", http.StatusUnauthorized, `{"error":"InvalidToken"}`, stores.ErrNeedsReauth},
		{"invalid token, OAuth spelling", http.StatusBadRequest, `{"error":"invalid_token"}`, stores.ErrNeedsReauth},
		{"invalid grant", http.StatusBadRequest, `{"error":"invalid_grant"}`, stores.ErrNeedsReauth},
		{"nested", http.StatusForbidden, `{"response":{"error":{"code":"InvalidToken","message":"x"}}}`, stores.ErrNeedsReauth},
		{"nested unauthorized", http.StatusUnauthorized, `{"response":{"error":{"code":"Unauthorized"}}}`, stores.ErrNeedsReauth},
		{"rate limited", http.StatusTooManyRequests, `{"error":"InvalidToken"}`, stores.ErrRateLimited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.refreshStatus, f.refreshError = tc.status, tc.body
			_, err := f.connector().FetchLibrary(context.Background(), acct, credsBlob(t, "", time.Time{}))
			if !errors.Is(err, tc.want) || errors.Is(err, stores.ErrNeedsReauth) != errors.Is(tc.want, stores.ErrNeedsReauth) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestFetchLibraryRefreshedCredentialsSurviveLaterFailure(t *testing.T) {
	f := newFake(t)
	f.pageFail["fake-next-token-2"] = http.StatusBadGateway
	res, err := f.connector().FetchLibrary(context.Background(), acct, credsBlob(t, "Atna|stale", testNow.Add(-time.Hour)))
	if !errors.Is(err, stores.ErrUpstream) {
		t.Fatalf("err = %v, want ErrUpstream", err)
	}
	var cr credentials
	if jerr := json.Unmarshal(res.Credentials, &cr); jerr != nil || cr.AccessToken != "Atna|fake-access-2" {
		t.Fatalf("refreshed credentials not returned with the error: %v", jerr)
	}
	if len(res.Items) != 0 {
		t.Fatal("partial result returned")
	}
}

func TestFetchLibraryUnauthorizedRetriesOnce(t *testing.T) {
	t.Run("refresh fixes it", func(t *testing.T) {
		f := newFake(t)
		res, err := f.connector().FetchLibrary(context.Background(), acct, credsBlob(t, "Atna|revoked", testNow.Add(time.Hour)))
		if err != nil || res.Credentials == nil || len(res.Items) != 3 {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
	})
	t.Run("still unauthorized", func(t *testing.T) {
		f := newFake(t)
		f.valid = map[string]bool{}
		res, err := f.connector().FetchLibrary(context.Background(), acct, credsBlob(t, "Atna|revoked", testNow.Add(time.Hour)))
		if !errors.Is(err, stores.ErrNeedsReauth) || res.Credentials == nil || f.refreshes != 1 {
			t.Fatalf("res = %+v, err = %v, refreshes = %d", res, err, f.refreshes)
		}
	})
}

func TestFetchLibraryFailingMiddlePageReturnsNoPartialResult(t *testing.T) {
	f := newFake(t)
	f.pages["fake-next-token-2"] = `{"entitlements":[],"nextToken":"fake-next-token-3"}`
	f.pages["fake-next-token-3"] = "entitlements_page2.json"
	f.pageFail["fake-next-token-2"] = http.StatusInternalServerError
	res, err := f.connector().FetchLibrary(context.Background(), acct, credsBlob(t, "Atna|fake-access-1", testNow.Add(time.Hour)))
	if !errors.Is(err, stores.ErrUpstream) || len(res.Items) != 0 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	assertNoLeak(t, err, f)
}

func TestFetchLibraryPaginationLoop(t *testing.T) {
	f := newFake(t)
	f.pages[""] = `{"entitlements":[],"nextToken":"loop"}`
	f.pages["loop"] = `{"entitlements":[],"nextToken":"loop"}`
	_, err := f.connector().FetchLibrary(context.Background(), acct, credsBlob(t, "Atna|fake-access-1", testNow.Add(time.Hour)))
	if !errors.Is(err, stores.ErrUpstream) {
		t.Fatalf("err = %v, want ErrUpstream", err)
	}
}

func TestFetchLibraryRateLimited(t *testing.T) {
	f := newFake(t)
	f.pageFail[""] = http.StatusTooManyRequests
	_, err := f.connector().FetchLibrary(context.Background(), acct, credsBlob(t, "Atna|fake-access-1", testNow.Add(time.Hour)))
	if !errors.Is(err, stores.ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
}

func TestFetchLibraryBadCredentials(t *testing.T) {
	f := newFake(t)
	for name, blob := range map[string][]byte{
		"not json":      []byte("nope"),
		"wrong version": []byte(`{"v":2,"refresh_token":"x","device_serial":"` + testSerial + `"}`),
		"no refresh":    []byte(`{"v":1,"access_token":"x","device_serial":"` + testSerial + `"}`),
		"no serial":     []byte(`{"v":1,"refresh_token":"x"}`),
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
	_, err := f.connector().FetchLibrary(ctx, acct, credsBlob(t, "Atna|fake-access-1", testNow.Add(time.Hour)))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestDeregister(t *testing.T) {
	f := newFake(t)
	if err := f.connector().Deregister(context.Background(), credsBlob(t, "Atna|fake-access-1", testNow.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.deregistered, []string{"bearer Atna|fake-access-1"}) {
		t.Fatalf("deregister calls = %v", f.deregistered)
	}
	f.deregisterStatus = http.StatusUnauthorized
	if err := f.connector().Deregister(context.Background(), credsBlob(t, "Atna|fake-access-1", testNow.Add(time.Hour))); !errors.Is(err, stores.ErrNeedsReauth) {
		t.Fatalf("err = %v, want ErrNeedsReauth", err)
	}
}

func TestDeviceDerivations(t *testing.T) {
	if got, want := clientIDFor("AB"), hex.EncodeToString([]byte("AB#A2UMVHOX7UP4V7")); got != want {
		t.Errorf("clientIDFor = %q, want %q", got, want)
	}
	sum := sha256.Sum256([]byte(testSerial))
	if got := hardwareHash(testSerial); got != strings.ToUpper(hex.EncodeToString(sum[:])) || len(got) != 64 {
		t.Errorf("hardwareHash = %q", got)
	}
}

// assertNoLeak checks that an error never contains tokens, codes, the fake
// server address or upstream body text.
func assertNoLeak(t *testing.T, err error, f *fake) {
	t.Helper()
	msg := err.Error()
	for _, bad := range []string{"fake-access", "fake-refresh", "secret-detail-should-not-leak", f.srv.URL, testCode, testSerial, testAccount} {
		if strings.Contains(msg, bad) {
			t.Errorf("error leaks %q: %v", bad, err)
		}
	}
}

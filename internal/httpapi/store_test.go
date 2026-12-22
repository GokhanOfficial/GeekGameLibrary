// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/accounts"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/config"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/crypto"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/devseed"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/giveaways"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/imgproxy"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/invites"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/itad"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos/kratostest"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/library"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/matching"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
	syncsvc "github.com/GokhanOfficial/GeekGameLibrary/internal/sync"
)

// fakeEpic stands in for the Epic connector: paste flow, one-game library.
type fakeEpic struct{ externalID string }

func (fakeEpic) Store() stores.Store { return stores.Epic }
func (fakeEpic) BeginLink(context.Context, stores.BeginLinkRequest) (stores.LinkStart, error) {
	return stores.LinkStart{Mode: stores.LinkPaste, URL: "https://signin.example.com/epic", PasteHint: "epic.authorization_code"}, nil
}
func (f fakeEpic) CompleteLink(_ context.Context, r stores.CompleteLinkRequest) (stores.LinkedAccount, error) {
	if strings.TrimSpace(r.Input) == "" {
		return stores.LinkedAccount{}, stores.ErrInvalidInput
	}
	return stores.LinkedAccount{ExternalID: f.externalID, DisplayName: "Epic Person", Credentials: []byte(`{"refresh":"sekret-token"}`)}, nil
}
func (fakeEpic) FetchLibrary(context.Context, stores.AccountRef, []byte) (stores.LibraryResult, error) {
	return stores.LibraryResult{Items: []stores.OwnedItem{{
		ProductID: "ns:item", Title: "Epic Game", LaunchRef: "com.epicgames.launcher://apps/ns%3Aitem?action=launch",
		StoreURL: "https://store.example.com/epic-game", CoverURL: "https://cdn1.epicgames.com/cover.jpg",
	}}}, nil
}

type storeEnv struct {
	srv   *httptest.Server
	db    *sql.DB
	sync  *syncsvc.Service
	keys  crypto.Keys
	admin *client
	bob   *client
	adminID,
	bobID int64
}

func newStoreEnv(t *testing.T) *storeEnv {
	t.Helper()
	return newStoreEnvWithITAD(t, nil)
}

func newStoreEnvWithITAD(t *testing.T, client *itad.Client) *storeEnv {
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
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	keys, err := crypto.DeriveKeys(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealer, _ := crypto.NewSealer(keys.TokenEncryption)
	reg := syncsvc.NewRegistry(syncsvc.RegistryConfig{BaseURL: "https://ggl.example.com", SteamAPIKey: "0123456789ABCDEF0123456789ABCDEF"})
	reg.Register(fakeEpic{externalID: "epic-acct-1"})
	syncSvc := syncsvc.New(syncsvc.Options{DB: conn, Sealer: sealer, Registry: reg, Log: log})
	t.Cleanup(syncSvc.Wait)
	signer := imgproxy.NewSigner(keys.ImageSigning)
	authSvc := auth.NewService(auth.ServiceDeps{DB: conn, Log: log})
	lib := library.New(conn, signer, nil)
	k := kratostest.New(t)
	kratosClient := kratos.NewClient(k.URL, nil)
	srv := httptest.NewServer(NewHandler(Deps{
		DB: conn, Log: log, BaseURL: "", Auth: authSvc,
		Sessions: auth.NewSessions(authSvc, kratos.NewValidator(kratosClient, 0, nil), keys.CSRF, auth.SessionOptions{Log: log}),
		Kratos:   config.KratosConfig{PublicURL: "/_auth", InternalURL: k.URL}, LoginLimiter: auth.NewLoginLimiter(auth.DefaultLimiterConfig),
		Invites:  invites.New(invites.Deps{DB: conn, Auth: authSvc, Limiter: auth.NewLoginLimiter(auth.DefaultInviteLimiterConfig)}),
		ClientIP: auth.NewClientIP(nil, false),
		Store: StoreDeps{
			Library:   lib,
			Giveaways: giveaways.New(giveaways.Options{DB: conn, Client: client, Library: lib, Signer: signer, Log: log}),
			Accounts:  accounts.New(accounts.Options{DB: conn, Registry: reg, Sync: syncSvc, Sealer: sealer, BaseURL: "https://ggl.example.com", Log: log}),
			Sync:      syncSvc,
			Matching:  matching.NewService(matching.Options{DB: conn, Signer: signer, Log: log}),
			Images:    imgproxy.NewHandler(imgproxy.Options{Signer: signer, Log: log}),
		},
	}))
	t.Cleanup(srv.Close)

	e := &storeEnv{srv: srv, db: conn, sync: syncSvc, keys: keys}
	e.admin = newSignedIn(t, srv, k, adminIdentity())
	e.adminID = e.userID(t, "admin")
	e.bob = newSignedIn(t, srv, k, kratostest.Identity{Username: "bob", Name: "Bob", Email: "bob@example.com"})
	e.bobID = e.userID(t, "bob")
	return e
}

func (e *storeEnv) userID(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	if err := e.db.QueryRow(`SELECT id FROM users WHERE username = ?`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// raw performs a request and returns status, headers and the undecoded body.
// Redirects are not followed and compression is left to the caller.
func (c *client) raw(method, path string, body any, hdr ...string) (int, http.Header, []byte) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != "GET" {
		if tok := c.csrfToken(); tok != "" {
			req.Header.Set(auth.CSRFHeader, tok)
		}
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	hc := &http.Client{
		Jar:           c.hc.Jar,
		Transport:     &http.Transport{DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, raw
}

func (c *client) list(path string) (int, []map[string]any) {
	c.t.Helper()
	st, _, raw := c.raw("GET", path, nil)
	var out []map[string]any
	if st == 200 {
		if err := json.Unmarshal(raw, &out); err != nil {
			c.t.Fatalf("%s: %v in %q", path, err, raw)
		}
	}
	return st, out
}

func TestStoreRoutesRequireAuth(t *testing.T) {
	e := newStoreEnv(t)
	anon := newClient(t, e.srv)
	for _, r := range [][2]string{
		{"GET", "/api/v1/libraries"}, {"GET", "/api/v1/libraries/me"}, {"GET", "/api/v1/libraries/me/recent"},
		{"GET", "/api/v1/games/1"}, {"PUT", "/api/v1/games/1/hidden"}, {"DELETE", "/api/v1/games/1/hidden"},
		{"GET", "/api/v1/accounts"}, {"POST", "/api/v1/accounts/link/gog"}, {"POST", "/api/v1/accounts/1/sync"},
		{"DELETE", "/api/v1/accounts/1"}, {"GET", "/api/v1/admin/sync"},
	} {
		st, body, _ := anon.call(r[0], r[1], nil)
		if st != 401 || errCode(body) != "unauthenticated" {
			t.Errorf("%s %s anonymous: %d %v", r[0], r[1], st, body)
		}
	}
	if st, body, _ := e.bob.call("GET", "/api/v1/admin/sync", nil); st != 403 {
		t.Errorf("non-admin /admin/sync: %d %v", st, body)
	}
	st, list := e.admin.list("/api/v1/admin/sync")
	if st != 200 || list == nil && st != 200 {
		t.Errorf("admin /admin/sync: %d", st)
	}
}

func TestLinkAndSyncFlow(t *testing.T) {
	e := newStoreEnv(t)
	c := e.admin
	if st, list := c.list("/api/v1/accounts"); st != 200 || len(list) != 0 {
		t.Fatalf("accounts %d %v", st, list)
	}
	if st, raw := rawBody(c, "GET", "/api/v1/accounts"); st != 200 || strings.TrimSpace(raw) != "[]" {
		t.Errorf("empty list must be [], got %q", raw)
	}

	// GOG: a garbage paste is rejected cleanly and keeps the flow.
	st, begin, _ := c.call("POST", "/api/v1/accounts/link/gog", nil)
	if st != 200 || begin["mode"] != "paste" || begin["flowId"] == "" || !strings.HasPrefix(begin["url"].(string), "https://auth.gog.com/") || begin["pasteHint"] != "gog.redirect_url" {
		t.Fatalf("gog begin %d %v", st, begin)
	}
	st, body, _ := c.call("POST", "/api/v1/accounts/link/gog/complete", map[string]string{"flowId": begin["flowId"].(string), "input": "%% not a code %%"})
	if st != 400 || errCode(body) != "invalid_input" {
		t.Errorf("garbage paste: %d %v", st, body)
	}
	st, body, _ = c.call("POST", "/api/v1/accounts/link/gog/complete", map[string]string{"flowId": "nope", "input": "x"})
	if st != 400 || errCode(body) != "link_expired" {
		t.Errorf("unknown flow: %d %v", st, body)
	}
	if st, body, _ = c.call("POST", "/api/v1/accounts/link/nope", nil); st != 400 || errCode(body) != "invalid_store" {
		t.Errorf("unknown store: %d %v", st, body)
	}
	if st, body, _ = c.call("POST", "/api/v1/accounts/link/steam/complete", map[string]string{"flowId": "x", "input": "y"}); st != 400 || errCode(body) != "wrong_flow" {
		t.Errorf("steam paste: %d %v", st, body)
	}
	if st, _, _ = c.call("POST", "/api/v1/accounts/link/gog/complete", map[string]string{"flowId": "x", "input": "y"}, auth.CSRFHeader, ""); st != 403 {
		t.Errorf("missing CSRF: %d", st)
	}

	// Steam: a redirect to Steam's OpenID endpoint that returns to our callback.
	st, begin, _ = c.call("POST", "/api/v1/accounts/link/steam", nil)
	if st != 200 || begin["mode"] != "redirect" {
		t.Fatalf("steam begin %d %v", st, begin)
	}
	u, _ := url.Parse(begin["url"].(string))
	flow := begin["flowId"].(string)
	if u.Host != "steamcommunity.com" || u.Path != "/openid/login" ||
		u.Query().Get("openid.return_to") != "https://ggl.example.com/api/v1/accounts/link/steam/callback?flow="+flow ||
		u.Query().Get("openid.realm") != "https://ggl.example.com" {
		t.Errorf("steam redirect %s", u)
	}
	// Callback without a session, then with a forged assertion.
	anon := newClient(t, e.srv)
	if st, h, _ := anon.raw("GET", "/api/v1/accounts/link/steam/callback?flow="+flow, nil); st != 303 || h.Get("Location") != "/accounts?error=session_required" {
		t.Errorf("anonymous callback: %d %q", st, h.Get("Location"))
	}
	if st, h, _ := c.raw("GET", "/api/v1/accounts/link/steam/callback?flow="+flow+"&openid.mode=id_res", nil); st != 303 || h.Get("Location") != "/accounts?error=invalid_input" {
		t.Errorf("forged callback: %d %q", st, h.Get("Location"))
	}
	if st, h, _ := c.raw("GET", "/api/v1/accounts/link/steam/callback?flow="+flow+"&openid.mode=id_res", nil); st != 303 || h.Get("Location") != "/accounts?error=link_expired" {
		t.Errorf("replayed callback: %d %q (the flow is single-use)", st, h.Get("Location"))
	}
	if st, h, _ := bobRaw(e, "GET", "/api/v1/accounts/link/steam/callback?flow=bogus"); st != 303 || h.Get("Location") != "/accounts?error=link_expired" {
		t.Errorf("bogus flow: %d %q", st, h.Get("Location"))
	}

	// Epic (fake): link, first sync runs, no secrets in the response.
	st, begin, _ = c.call("POST", "/api/v1/accounts/link/epic", nil)
	if st != 200 {
		t.Fatalf("epic begin %d %v", st, begin)
	}
	st, acct, _ := c.call("POST", "/api/v1/accounts/link/epic/complete", map[string]string{"flowId": begin["flowId"].(string), "input": "the-code"})
	if st != 200 || acct["store"] != "epic" || acct["displayName"] != "Epic Person" || acct["hasOwnApiKey"] != false {
		t.Fatalf("epic complete %d %v", st, acct)
	}
	id := int64(acct["id"].(float64))
	e.sync.Wait()
	_, raw := rawBody(c, "GET", "/api/v1/accounts")
	if strings.Contains(raw, "sekret") || strings.Contains(raw, "ciphertext") {
		t.Errorf("credentials leaked in %s", raw)
	}
	_, list := c.list("/api/v1/accounts")
	if len(list) != 1 || list[0]["status"] != "ok" || list[0]["itemCount"] != float64(1) || list[0]["syncing"] != false || list[0]["lastSuccessAt"] == nil {
		t.Errorf("account after first sync: %v", list)
	}

	// Someone else cannot link the same account, and cannot touch it.
	st, begin, _ = e.bob.call("POST", "/api/v1/accounts/link/epic", nil)
	st2, body2, _ := e.bob.call("POST", "/api/v1/accounts/link/epic/complete", map[string]string{"flowId": begin["flowId"].(string), "input": "the-code"})
	if st != 200 || st2 != 409 || errCode(body2) != "account_linked_elsewhere" {
		t.Errorf("bob linking alice's account: %d %d %v", st, st2, body2)
	}
	for _, r := range [][2]string{{"POST", "/sync"}, {"DELETE", ""}, {"PUT", "/steam-api-key"}, {"DELETE", "/steam-api-key"}} {
		st, _, _ := e.bob.call(r[0], fmt.Sprintf("/api/v1/accounts/%d%s", id, r[1]), map[string]string{"apiKey": "0123456789ABCDEF0123456789ABCDEF"})
		if st != 404 {
			t.Errorf("bob %s %s: %d, want 404", r[0], r[1], st)
		}
	}
	if st, body, _ := c.call("PUT", fmt.Sprintf("/api/v1/accounts/%d/steam-api-key", id), map[string]string{"apiKey": "0123456789ABCDEF0123456789ABCDEF"}); st != 400 || errCode(body) != "not_steam_account" {
		t.Errorf("api key on epic: %d %v", st, body)
	}

	// Manual sync: 202, then the 5-minute cooldown.
	st, acct, _ = c.call("POST", fmt.Sprintf("/api/v1/accounts/%d/sync", id), nil)
	if st != 202 || acct["manualSyncAvailableAt"] == nil {
		t.Errorf("manual sync: %d %v", st, acct)
	}
	e.sync.Wait()
	st, body, h := c.call("POST", fmt.Sprintf("/api/v1/accounts/%d/sync", id), nil)
	ra, _ := body["retryAfter"].(float64)
	if st != 429 || errCode(body) != "sync_cooldown" || ra < 200 || ra > 300 || h.Get("Retry-After") == "" {
		t.Errorf("cooldown: %d %v %q", st, body, h.Get("Retry-After"))
	}
	if st, _, _ := c.call("POST", "/api/v1/accounts/999999/sync", nil); st != 404 {
		t.Errorf("unknown account sync: %d", st)
	}

	// The admin overview shows it.
	_, ov := c.list("/api/v1/admin/sync")
	if len(ov) != 1 || ov[0]["username"] != "admin" || ov[0]["store"] != "epic" || ov[0]["nextSyncAt"] == nil {
		t.Errorf("admin overview %v", ov)
	}

	// Delete.
	if st, _, _ := c.call("DELETE", fmt.Sprintf("/api/v1/accounts/%d", id), nil); st != 204 {
		t.Errorf("delete: %d", st)
	}
	if _, list := c.list("/api/v1/accounts"); len(list) != 0 {
		t.Errorf("accounts after delete: %v", list)
	}
	var creds, owns int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM store_credentials`).Scan(&creds)
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM ownerships`).Scan(&owns)
	if creds != 0 || owns != 0 {
		t.Errorf("leftovers: %d credentials, %d ownerships", creds, owns)
	}
}

func rawBody(c *client, method, path string) (int, string) {
	st, _, b := c.raw(method, path, nil)
	return st, string(b)
}

func bobRaw(e *storeEnv, method, path string) (int, http.Header, []byte) {
	return e.bob.raw(method, path, nil)
}

func TestLibraryEndpoints(t *testing.T) {
	e := newStoreEnv(t)
	ctx := context.Background()
	res, err := devseed.Seed(ctx, e.db, devseed.Options{Users: 3, Games: 400, Seed: 7, BaseUserID: e.adminID, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	// Bob is outside the seeded group.
	c := e.admin
	groupScope := fmt.Sprintf("group-%d", res.GroupID)

	st, libs := c.list("/api/v1/libraries")
	if st != 200 || len(libs) != 2 || libs[0]["scope"] != "me" || libs[0]["kind"] != "personal" || libs[1]["scope"] != groupScope || libs[1]["groupId"] != float64(res.GroupID) {
		t.Fatalf("libraries %d %v", st, libs)
	}
	if st, bl := e.bob.list("/api/v1/libraries"); st != 200 || len(bl) != 1 {
		t.Errorf("bob's libraries %d %v", st, bl)
	}

	// Snapshot, ETag, 304, gzip.
	st, h, raw := c.raw("GET", "/api/v1/libraries/"+groupScope, nil)
	if st != 200 || h.Get("ETag") == "" || h.Get("Cache-Control") != "private, no-cache" || !strings.Contains(h.Get("Vary"), "Cookie") {
		t.Fatalf("snapshot %d %v", st, h)
	}
	var snap struct {
		Summary map[string]any   `json:"summary"`
		Games   []map[string]any `json:"games"`
	}
	if err := json.Unmarshal(raw, &snap); err != nil || len(snap.Games) < 300 || snap.Summary["gameCount"] != float64(len(snap.Games)) {
		t.Fatalf("snapshot body: %v, %d games", err, len(snap.Games))
	}
	g0 := snap.Games[0]
	if cover, _ := g0["coverUrl"].(string); !strings.HasPrefix(cover, "/img/") {
		t.Errorf("cover %v is not a proxy URL", g0["coverUrl"])
	}
	if strings.Contains(string(raw), "images.igdb.com") {
		t.Error("raw source URLs leaked into the snapshot")
	}
	etag := h.Get("ETag")
	if st, h2, b2 := c.raw("GET", "/api/v1/libraries/"+groupScope, nil, "If-None-Match", etag); st != 304 || len(b2) != 0 || h2.Get("ETag") != etag {
		t.Errorf("revalidation: %d %d bytes", st, len(b2))
	}
	if st, _, _ := c.raw("GET", "/api/v1/libraries/"+groupScope, nil, "If-None-Match", `"other", `+etag); st != 304 {
		t.Errorf("list of validators: %d", st)
	}
	if st, _, _ := c.raw("GET", "/api/v1/libraries/"+groupScope, nil, "If-None-Match", `W/"stale"`); st != 200 {
		t.Errorf("stale validator: %d", st)
	}
	st, hz, zraw := c.raw("GET", "/api/v1/libraries/"+groupScope, nil, "Accept-Encoding", "gzip")
	if st != 200 || hz.Get("Content-Encoding") != "gzip" || len(zraw) >= len(raw)/2 {
		t.Fatalf("gzip: %d %q %d vs %d bytes", st, hz.Get("Content-Encoding"), len(zraw), len(raw))
	}
	zr, err := gzip.NewReader(bytes.NewReader(zraw))
	if err != nil {
		t.Fatal(err)
	}
	// generatedAt differs between requests; everything else must match.
	var zsnap struct {
		Games []map[string]any `json:"games"`
	}
	plain, _ := io.ReadAll(zr)
	if err := json.Unmarshal(plain, &zsnap); err != nil || len(zsnap.Games) != len(snap.Games) || zsnap.Games[0]["id"] != snap.Games[0]["id"] {
		t.Error("gzip body differs")
	}

	// Scope errors.
	for _, p := range []string{"/api/v1/libraries/" + groupScope, "/api/v1/libraries/" + groupScope + "/recent", "/api/v1/games/1?scope=" + groupScope} {
		if st, body, _ := e.bob.call("GET", p, nil); st != 404 || errCode(body) != "not_found" {
			t.Errorf("bob (non-member) %s: %d %v", p, st, body)
		}
	}
	for _, p := range []string{"/api/v1/libraries/group-999", "/api/v1/libraries/nonsense", "/api/v1/libraries/group-0", "/api/v1/games/abc", "/api/v1/games/1?scope=zzz"} {
		if st, _, _ := c.call("GET", p, nil); st != 404 {
			t.Errorf("%s: %d, want 404", p, st)
		}
	}

	// Recent, detail, hide, unhide.
	if st, recent := c.list("/api/v1/libraries/" + groupScope + "/recent"); st != 200 || len(recent) == 0 || len(recent) > 20 {
		t.Errorf("recent %d, %d entries", st, len(recent))
	}
	var mineID float64
	for _, g := range snap.Games {
		if g["mine"] == true {
			mineID = g["id"].(float64)
			break
		}
	}
	gp := fmt.Sprintf("/api/v1/games/%d", int64(mineID))
	st, d, _ := c.call("GET", gp+"?scope="+groupScope, nil)
	if st != 200 || d["hiddenByMe"] != false || d["owners"] == nil || d["storeLinks"] == nil {
		t.Fatalf("detail %d %v", st, d)
	}
	var sawLaunch bool
	for _, o := range d["owners"].([]any) {
		for _, en := range o.(map[string]any)["entries"].([]any) {
			en := en.(map[string]any)
			if o.(map[string]any)["userId"] == float64(e.adminID) {
				sawLaunch = sawLaunch || en["launchUrl"] != nil
			} else if en["launchUrl"] != nil || en["accountName"] != nil {
				t.Errorf("another member's private fields leaked: %v", en)
			}
		}
	}
	if !sawLaunch {
		t.Error("my own entries should carry a launch URL")
	}
	if st, _, _ := c.call("PUT", gp+"/hidden", nil, auth.CSRFHeader, ""); st != 403 {
		t.Errorf("hide without CSRF: %d", st)
	}
	if st, _, _ := c.call("PUT", gp+"/hidden", nil); st != 204 {
		t.Errorf("hide: %d", st)
	}
	if _, d2, _ := c.call("GET", gp+"?scope=me", nil); d2["hiddenByMe"] != true {
		t.Errorf("hiddenByMe not set: %v", d2)
	}
	if st, _, _ := c.call("DELETE", gp+"/hidden", nil); st != 204 {
		t.Errorf("unhide: %d", st)
	}
	if st, body, _ := e.bob.call("PUT", gp+"/hidden", nil); st != 404 {
		t.Errorf("bob hiding a game he does not own: %d %v", st, body)
	}
}

func TestImageProxyRoute(t *testing.T) {
	e := newStoreEnv(t)
	c := newClient(t, e.srv)
	signer := imgproxy.NewSigner(e.keys.ImageSigning)

	// No session needed: a forged signature is simply not found.
	good := signer.URL("https://images.igdb.com/igdb/image/upload/t_cover_big/x.jpg")
	parts := strings.Split(good, "/")
	forged := "/img/AAAAAAAAAAAAAAAAAAAAAA/" + parts[3]
	if st, _, _ := c.raw("GET", forged, nil); st != 404 {
		t.Errorf("forged signature: %d", st)
	}
	if st, _, _ := c.raw("GET", signer.URL("https://evil.example.com/x.jpg"), nil); st != 404 {
		t.Errorf("signed but disallowed host: %d", st)
	}
	if st, _, _ := c.raw("GET", signer.URL("http://images.igdb.com/x.jpg"), nil); st != 404 {
		t.Errorf("plain http source: %d", st)
	}
	// The route exists and is not the SPA fallback.
	if st, _, _ := c.raw("GET", "/img/", nil); st != 404 {
		t.Errorf("/img/: %d", st)
	}
}

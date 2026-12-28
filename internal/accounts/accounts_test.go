// SPDX-License-Identifier: AGPL-3.0-or-later

package accounts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	stdsync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/crypto"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/dbtest"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores/steam"
	syncsvc "github.com/GokhanOfficial/GeekGameLibrary/internal/sync"
)

// linkConn is a scriptable connector that also implements Unlinker.
type linkConn struct {
	mu        stdsync.Mutex
	store     stores.Store
	mode      stores.LinkMode
	state     []byte
	account   stores.LinkedAccount
	completeE error
	unlinkE   error

	fetch func(context.Context, stores.AccountRef, []byte) (stores.LibraryResult, error) // nil: one game

	gotState    []byte
	gotInput    string
	gotCallback string
	gotQuery    url.Values
	gotBegin    stores.BeginLinkRequest
	unlinked    [][]byte
	fetches     int
}

func (c *linkConn) Store() stores.Store { return c.store }
func (c *linkConn) BeginLink(_ context.Context, r stores.BeginLinkRequest) (stores.LinkStart, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gotBegin = r
	u := "https://signin.example.com/start"
	if c.mode == stores.LinkRedirect {
		u += "?return_to=" + url.QueryEscape(r.CallbackURL)
	}
	return stores.LinkStart{Mode: c.mode, URL: u, PendingState: c.state, PasteHint: "fake.hint"}, nil
}
func (c *linkConn) CompleteLink(_ context.Context, r stores.CompleteLinkRequest) (stores.LinkedAccount, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gotState, c.gotInput, c.gotCallback, c.gotQuery = r.PendingState, r.Input, r.CallbackURL, r.CallbackQuery
	if c.completeE != nil {
		return stores.LinkedAccount{}, c.completeE
	}
	return c.account, nil
}
func (c *linkConn) FetchLibrary(ctx context.Context, ref stores.AccountRef, creds []byte) (stores.LibraryResult, error) {
	c.mu.Lock()
	c.fetches++
	c.mu.Unlock()
	if c.fetch != nil {
		return c.fetch(ctx, ref, creds)
	}
	return stores.LibraryResult{Items: []stores.OwnedItem{{ProductID: "p1", Title: "Game"}}}, nil
}
func (c *linkConn) Unlink(_ context.Context, creds []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.unlinked = append(c.unlinked, creds)
	return c.unlinkE
}

type env struct {
	db     *sql.DB
	q      *sqlc.Queries
	svc    *Service
	sync   *syncsvc.Service
	conn   *linkConn
	sealer *crypto.Sealer
	now    time.Time
}

func newEnv(t *testing.T, store stores.Store, mode stores.LinkMode) *env {
	t.Helper()
	conn := dbtest.Open(t)
	for _, u := range []string{"alice", "bob"} {
		if _, err := conn.Exec(`INSERT INTO users (username, display_name, created_at) VALUES (?, ?, 1)`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	sealer, _ := crypto.NewSealer(bytes.Repeat([]byte{4}, 32))
	lc := &linkConn{store: store, mode: mode, account: stores.LinkedAccount{
		ExternalID: "ext-1", DisplayName: "Alice Account", Credentials: []byte(`{"v":1,"refresh":"r1"}`),
	}}
	reg := syncsvc.NewRegistry(syncsvc.RegistryConfig{})
	reg.Register(lc)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := &env{db: conn, q: sqlc.New(conn), conn: lc, sealer: sealer, now: time.Unix(1_800_000_000, 0)}
	e.sync = syncsvc.New(syncsvc.Options{DB: conn, Sealer: sealer, Registry: reg, Log: log, Now: func() time.Time { return e.now }})
	t.Cleanup(e.sync.Wait)
	e.svc = New(Options{DB: conn, Registry: reg, Sync: e.sync, Sealer: sealer, BaseURL: "https://ggl.example.com", Log: log, Now: func() time.Time { return e.now }})
	return e
}

const alice, bob = int64(1), int64(2)

func (e *env) pendingCount(t *testing.T) int {
	t.Helper()
	var n int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM pending_auth`).Scan(&n)
	return n
}

func TestBeginStoresOnlyTheTokenHashAndSealsState(t *testing.T) {
	e := newEnv(t, stores.GOG, stores.LinkPaste)
	e.conn.state = []byte("pkce-verifier-secret")
	ls, err := e.svc.Begin(context.Background(), alice, stores.GOG)
	if err != nil {
		t.Fatal(err)
	}
	if ls.Mode != stores.LinkPaste || ls.URL == "" || ls.PasteHint != "fake.hint" || len(ls.FlowID) != 43 {
		t.Errorf("link start %+v", ls)
	}
	var row sqlc.PendingAuth
	if err := e.db.QueryRow(`SELECT id, token_hash, user_id, store, ciphertext, expires_at, created_at FROM pending_auth`).
		Scan(&row.ID, &row.TokenHash, &row.UserID, &row.Store, &row.Ciphertext, &row.ExpiresAt, &row.CreatedAt); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(ls.FlowID))
	if !bytes.Equal(row.TokenHash, sum[:]) {
		t.Error("token_hash is not SHA-256 of the flow id")
	}
	if bytes.Contains(row.Ciphertext, []byte("pkce")) || bytes.Contains(row.TokenHash, []byte(ls.FlowID)) {
		t.Error("secrets stored in the clear")
	}
	if row.ExpiresAt-row.CreatedAt != int64((15 * time.Minute).Seconds()) {
		t.Errorf("flow lifetime %ds", row.ExpiresAt-row.CreatedAt)
	}
	if _, err := e.sealer.Open(row.Ciphertext, crypto.AAD("pending_auth", row.ID+1)); err == nil {
		t.Error("pending state must be bound to its row")
	}
	if got, err := e.sealer.Open(row.Ciphertext, crypto.AAD("pending_auth", row.ID)); err != nil || string(got) != "pkce-verifier-secret" {
		t.Errorf("state %q err %v", got, err)
	}

	// Starting again replaces the open flow of that store.
	ls2, _ := e.svc.Begin(context.Background(), alice, stores.GOG)
	if n := e.pendingCount(t); n != 1 {
		t.Errorf("%d pending rows, want 1", n)
	}
	if _, err := e.svc.CompletePaste(context.Background(), alice, stores.GOG, ls.FlowID, "code"); !errors.Is(err, ErrFlowExpired) {
		t.Errorf("replaced flow still works: %v", err)
	}
	if _, err := e.svc.CompletePaste(context.Background(), alice, stores.GOG, ls2.FlowID, "code"); err != nil {
		t.Errorf("current flow: %v", err)
	}
	if _, err := e.svc.Begin(context.Background(), alice, stores.Epic); !errors.Is(err, ErrStoreUnavailable) {
		// Epic is registered by NewRegistry; Steam without a base URL is the unavailable one.
		if err != nil {
			t.Errorf("begin epic: %v", err)
		}
	}
}

func TestPasteFlowCreatesAccountWithSealedCredentials(t *testing.T) {
	e := newEnv(t, stores.GOG, stores.LinkPaste)
	e.conn.state = []byte("state")
	ctx := context.Background()
	ls, _ := e.svc.Begin(ctx, alice, stores.GOG)
	v, err := e.svc.CompletePaste(ctx, alice, stores.GOG, ls.FlowID, "  pasted-code  ")
	if err != nil {
		t.Fatal(err)
	}
	if v.Store != "gog" || v.DisplayName != "Alice Account" || v.Status != "ok" || v.HasOwnAPIKey {
		t.Errorf("view %+v", v)
	}
	if string(e.conn.gotState) != "state" || e.conn.gotInput != "  pasted-code  " {
		t.Errorf("connector got state %q input %q", e.conn.gotState, e.conn.gotInput)
	}
	if n := e.pendingCount(t); n != 0 {
		t.Errorf("%d pending rows left", n)
	}
	cred, err := e.q.CredGet(ctx, v.ID)
	if err != nil || bytes.Contains(cred.Ciphertext, []byte("refresh")) {
		t.Fatalf("credentials row %v err %v", cred, err)
	}
	got, err := e.sealer.Open(cred.Ciphertext, crypto.AAD("store_credentials", v.ID))
	if err != nil || string(got) != `{"v":1,"refresh":"r1"}` {
		t.Errorf("credentials %q err %v", got, err)
	}
	// An immediate first sync was started.
	e.sync.Wait()
	e.conn.mu.Lock()
	defer e.conn.mu.Unlock()
	if e.conn.fetches != 1 {
		t.Errorf("first sync ran %d times, want 1", e.conn.fetches)
	}
	// The flow was single-use.
	if _, err := e.svc.CompletePaste(ctx, alice, stores.GOG, ls.FlowID, "x"); !errors.Is(err, ErrFlowExpired) {
		t.Errorf("reuse: %v", err)
	}
}

func TestFlowIsBoundToUserStoreAndTime(t *testing.T) {
	e := newEnv(t, stores.GOG, stores.LinkPaste)
	ctx := context.Background()
	ls, _ := e.svc.Begin(ctx, alice, stores.GOG)

	if _, err := e.svc.CompletePaste(ctx, bob, stores.GOG, ls.FlowID, "x"); !errors.Is(err, ErrFlowExpired) {
		t.Errorf("other user: %v", err)
	}
	if _, err := e.svc.CompletePaste(ctx, alice, stores.Epic, ls.FlowID, "x"); !errors.Is(err, ErrFlowExpired) {
		t.Errorf("other store: %v", err)
	}
	for _, bad := range []string{"", "short", ls.FlowID + "x", "!!!!"} {
		if _, err := e.svc.CompletePaste(ctx, alice, stores.GOG, bad, "x"); !errors.Is(err, ErrFlowExpired) {
			t.Errorf("token %q: %v", bad, err)
		}
	}
	if e.conn.gotInput != "" {
		t.Error("connector must not be called for an invalid flow")
	}
	e.now = e.now.Add(16 * time.Minute)
	if _, err := e.svc.CompletePaste(ctx, alice, stores.GOG, ls.FlowID, "x"); !errors.Is(err, ErrFlowExpired) {
		t.Errorf("expired: %v", err)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM store_accounts`); n != 0 {
		t.Errorf("%d accounts created by rejected flows", n)
	}
}

func (e *env) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := e.db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestInvalidInputKeepsTheFlowOtherErrorsEndIt(t *testing.T) {
	e := newEnv(t, stores.GOG, stores.LinkPaste)
	ctx := context.Background()
	ls, _ := e.svc.Begin(ctx, alice, stores.GOG)
	e.conn.completeE = stores.ErrInvalidInput
	if _, err := e.svc.CompletePaste(ctx, alice, stores.GOG, ls.FlowID, "garbage"); !errors.Is(err, stores.ErrInvalidInput) {
		t.Fatalf("got %v", err)
	}
	if e.pendingCount(t) != 1 {
		t.Fatal("a typo must not burn the flow")
	}
	e.conn.completeE = stores.ErrUpstream
	if _, err := e.svc.CompletePaste(ctx, alice, stores.GOG, ls.FlowID, "code"); !errors.Is(err, stores.ErrUpstream) {
		t.Fatalf("got %v", err)
	}
	if e.pendingCount(t) != 0 {
		t.Error("an upstream failure must end the flow")
	}
}

func TestLinkedElsewhereAndRelink(t *testing.T) {
	e := newEnv(t, stores.GOG, stores.LinkPaste)
	ctx := context.Background()
	ls, _ := e.svc.Begin(ctx, alice, stores.GOG)
	first, err := e.svc.CompletePaste(ctx, alice, stores.GOG, ls.FlowID, "c")
	if err != nil {
		t.Fatal(err)
	}
	e.sync.Wait()

	// Bob tries to link the same store account.
	e.conn.account.Credentials = []byte(`{"v":1,"refresh":"bobs-attempt"}`)
	lb, _ := e.svc.Begin(ctx, bob, stores.GOG)
	if _, err := e.svc.CompletePaste(ctx, bob, stores.GOG, lb.FlowID, "c"); !errors.Is(err, ErrLinkedElsewhere) {
		t.Fatalf("bob: %v", err)
	}
	blob, _ := e.sync.OpenCredentials(ctx, e.q, first.ID)
	if string(blob) != `{"v":1,"refresh":"r1"}` {
		t.Errorf("alice's credentials were changed by bob's attempt: %q", blob)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM store_accounts`); n != 1 {
		t.Errorf("%d accounts", n)
	}

	// Alice links it again: credentials and name refresh, no duplicate.
	e.conn.account.DisplayName = "Alice Renamed"
	e.conn.account.Credentials = []byte(`{"v":1,"refresh":"r2"}`)
	_, _ = e.db.Exec(`UPDATE store_accounts SET status = 'needs_reauth', status_code = 'needs_reauth', last_error = 'x'`)
	la, _ := e.svc.Begin(ctx, alice, stores.GOG)
	again, err := e.svc.CompletePaste(ctx, alice, stores.GOG, la.FlowID, "c")
	if err != nil {
		t.Fatal(err)
	}
	e.sync.Wait()
	if again.ID != first.ID || again.DisplayName != "Alice Renamed" || again.Status != "ok" {
		t.Errorf("relink view %+v", again)
	}
	blob, _ = e.sync.OpenCredentials(ctx, e.q, first.ID)
	if string(blob) != `{"v":1,"refresh":"r2"}` {
		t.Errorf("credentials %q", blob)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM store_accounts`); n != 1 {
		t.Errorf("%d accounts after relink", n)
	}
}

func TestSteamRedirectFlow(t *testing.T) {
	e := newEnv(t, stores.Steam, stores.LinkRedirect)
	e.conn.account = stores.LinkedAccount{ExternalID: "76561198000000001", DisplayName: "Steamer", Credentials: []byte(`{"v":1}`)}
	ctx := context.Background()
	ls, err := e.svc.Begin(ctx, alice, stores.Steam)
	if err != nil {
		t.Fatal(err)
	}
	wantCB := "https://ggl.example.com/api/v1/accounts/link/steam/callback?flow=" + ls.FlowID
	if e.conn.gotBegin.CallbackURL != wantCB {
		t.Errorf("callback URL %q, want %q", e.conn.gotBegin.CallbackURL, wantCB)
	}
	if ls.Mode != stores.LinkRedirect || ls.URL == "" {
		t.Errorf("start %+v", ls)
	}

	q := url.Values{"flow": {ls.FlowID}, "openid.mode": {"id_res"}}
	// Another user cannot complete it; and doing so burns nothing for them.
	if _, err := e.svc.CompleteSteam(ctx, bob, ls.FlowID, q); !errors.Is(err, ErrFlowExpired) {
		t.Errorf("bob: %v", err)
	}
	// ...but the single-use claim already consumed it, so alice must restart.
	ls, _ = e.svc.Begin(ctx, alice, stores.Steam)
	wantCB = "https://ggl.example.com/api/v1/accounts/link/steam/callback?flow=" + ls.FlowID
	q.Set("flow", ls.FlowID)
	v, err := e.svc.CompleteSteam(ctx, alice, ls.FlowID, q)
	if err != nil {
		t.Fatal(err)
	}
	if e.conn.gotCallback != wantCB || e.conn.gotQuery.Get("openid.mode") != "id_res" {
		t.Errorf("connector got callback %q query %v", e.conn.gotCallback, e.conn.gotQuery)
	}
	if v.Store != "steam" || v.DisplayName != "Steamer" {
		t.Errorf("view %+v", v)
	}
	e.sync.Wait()
	if _, err := e.svc.CompleteSteam(ctx, alice, ls.FlowID, q); !errors.Is(err, ErrFlowExpired) {
		t.Errorf("replayed callback: %v", err)
	}
	if n := e.pendingCount(t); n != 0 {
		t.Errorf("%d pending rows", n)
	}
}

func TestSteamRelinkKeepsOwnAPIKey(t *testing.T) {
	e := newEnv(t, stores.Steam, stores.LinkRedirect)
	e.conn.account = stores.LinkedAccount{ExternalID: "76561198000000001", DisplayName: "S", Credentials: []byte(`{"v":1}`)}
	ctx := context.Background()
	ls, _ := e.svc.Begin(ctx, alice, stores.Steam)
	v, err := e.svc.CompleteSteam(ctx, alice, ls.FlowID, url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	e.sync.Wait()
	if v.HasOwnAPIKey {
		t.Fatal("fresh account must not report an own key")
	}
	acct, _ := e.q.AcctGet(ctx, v.ID)
	blob, err := steam.WithAPIKey([]byte(`{"v":1}`), "0123456789ABCDEF0123456789ABCDEF")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.sync.PersistCredentials(ctx, e.q, acct.ID, blob, time.Time{}); err != nil {
		t.Fatal(err)
	}
	list, _ := e.svc.List(ctx, alice)
	if len(list) != 1 || !list[0].HasOwnAPIKey {
		t.Fatalf("hasOwnApiKey not detected from the steam credentials format: %+v", list)
	}

	ls, _ = e.svc.Begin(ctx, alice, stores.Steam)
	if _, err := e.svc.CompleteSteam(ctx, alice, ls.FlowID, url.Values{}); err != nil {
		t.Fatal(err)
	}
	e.sync.Wait()
	list, _ = e.svc.List(ctx, alice)
	if !list[0].HasOwnAPIKey {
		t.Error("re-linking dropped the account's own API key")
	}
}

// A key Steam rejected must not survive the reconnect that is meant to fix it:
// the next sync would only fail with it again.
func TestSteamRelinkDropsRejectedOwnAPIKey(t *testing.T) {
	const ownKey = "0123456789ABCDEF0123456789ABCDEF"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-webapi-key") == ownKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"response":{"game_count":1,"games":[{"appid":1,"name":"G"}]}}`))
	}))
	defer api.Close()

	e := newEnv(t, stores.Steam, stores.LinkRedirect)
	e.conn.account = stores.LinkedAccount{ExternalID: "76561198000000001", DisplayName: "S", Credentials: []byte(`{"v":1}`)}
	sc := steam.New(steam.Options{APIKey: "FEDCBA9876543210FEDCBA9876543210", APIBaseURL: api.URL, StoreBaseURL: api.URL, AssetBaseURL: api.URL, Realm: "https://ggl.example.com"})
	e.conn.fetch = sc.FetchLibrary
	ctx := context.Background()
	link := func() int64 {
		t.Helper()
		ls, _ := e.svc.Begin(ctx, alice, stores.Steam)
		v, err := e.svc.CompleteSteam(ctx, alice, ls.FlowID, url.Values{})
		if err != nil {
			t.Fatal(err)
		}
		e.sync.Wait()
		return v.ID
	}
	id := link()
	blob, err := steam.WithAPIKey([]byte(`{"v":1}`), ownKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.sync.PersistCredentials(ctx, e.q, id, blob, time.Time{}); err != nil {
		t.Fatal(err)
	}
	e.sync.RunAccount(ctx, id)
	list, _ := e.svc.List(ctx, alice)
	if list[0].Status != syncsvc.StatusNeedsReauth || !list[0].HasOwnAPIKey {
		t.Fatalf("after the 401: %+v, want needs_reauth with the own key", list[0])
	}

	link()
	list, _ = e.svc.List(ctx, alice)
	if list[0].Status != "ok" || list[0].StatusCode != nil || list[0].HasOwnAPIKey {
		t.Errorf("after the relink: %+v, want ok without an own key", list[0])
	}
}

func TestDeleteUnlinksBestEffortAndCascades(t *testing.T) {
	e := newEnv(t, stores.GOG, stores.LinkPaste)
	ctx := context.Background()
	ls, _ := e.svc.Begin(ctx, alice, stores.GOG)
	v, _ := e.svc.CompletePaste(ctx, alice, stores.GOG, ls.FlowID, "c")
	e.sync.Wait() // first sync stored one product and ownership
	if e.count(t, `SELECT COUNT(*) FROM ownerships`) != 1 {
		t.Fatal("expected a synced ownership")
	}

	if err := e.svc.Delete(ctx, bob, v.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("foreign delete: %v", err)
	}
	if e.count(t, `SELECT COUNT(*) FROM store_accounts`) != 1 {
		t.Fatal("foreign delete removed the account")
	}

	e.conn.unlinkE = errors.New("remote refused")
	if err := e.svc.Delete(ctx, alice, v.ID); err != nil {
		t.Fatalf("a failing Unlink must not block deletion: %v", err)
	}
	if len(e.conn.unlinked) != 1 || string(e.conn.unlinked[0]) != `{"v":1,"refresh":"r1"}` {
		t.Errorf("Unlink got %q", e.conn.unlinked)
	}
	for _, table := range []string{"store_accounts", "store_credentials", "ownerships", "store_products", "games"} {
		if n := e.count(t, `SELECT COUNT(*) FROM `+table); n != 0 {
			t.Errorf("%s still has %d rows", table, n)
		}
	}
}

func TestSteamKeyOperationsRejectOtherStores(t *testing.T) {
	e := newEnv(t, stores.GOG, stores.LinkPaste)
	ctx := context.Background()
	ls, _ := e.svc.Begin(ctx, alice, stores.GOG)
	v, _ := e.svc.CompletePaste(ctx, alice, stores.GOG, ls.FlowID, "c")
	e.sync.Wait()
	if err := e.svc.SetSteamKey(ctx, alice, v.ID, "0123456789ABCDEF0123456789ABCDEF"); !errors.Is(err, ErrNotSteam) {
		t.Errorf("set: %v", err)
	}
	if err := e.svc.ClearSteamKey(ctx, alice, v.ID); !errors.Is(err, ErrNotSteam) {
		t.Errorf("clear: %v", err)
	}
	if err := e.svc.SetSteamKey(ctx, bob, v.ID, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("foreign: %v", err)
	}
}

func TestSetAndClearSteamKey(t *testing.T) {
	const goodKey = "0123456789ABCDEF0123456789ABCDEF"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("x-webapi-key") {
		case goodKey:
			_, _ = w.Write([]byte(`{"response":{"game_count":1,"games":[{"appid":1,"name":"G"}]}}`))
		case "":
			_, _ = w.Write([]byte(`{"response":{}}`))
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer api.Close()

	e := newEnv(t, stores.GOG, stores.LinkPaste)
	reg := syncsvc.NewRegistry(syncsvc.RegistryConfig{BaseURL: "https://ggl.example.com"})
	reg.Register(steam.New(steam.Options{APIBaseURL: api.URL, StoreBaseURL: api.URL, AssetBaseURL: api.URL, Realm: "https://ggl.example.com"}))
	reg.Register(e.conn) // keeps GOG scripted
	e.sync = syncsvc.New(syncsvc.Options{DB: e.db, Sealer: e.sealer, Registry: reg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return e.now }})
	t.Cleanup(e.sync.Wait)
	e.svc = New(Options{DB: e.db, Registry: reg, Sync: e.sync, Sealer: e.sealer, BaseURL: "https://ggl.example.com", Now: func() time.Time { return e.now }})

	ctx := context.Background()
	id, err := e.q.AcctInsert(ctx, sqlc.AcctInsertParams{UserID: alice, Store: "steam", ExternalID: "76561198000000001", DisplayName: "S", NextSyncAt: 1 << 40, CreatedAt: 1})
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := e.sync.SealCredentials(id, []byte(`{"v":1}`))
	_ = e.q.CredInsert(ctx, sqlc.CredInsertParams{AccountID: id, Ciphertext: sealed, KeyVersion: 1, UpdatedAt: 1})

	if err := e.svc.SetSteamKey(ctx, alice, id, "not-a-key"); !errors.Is(err, steam.ErrInvalidAPIKey) {
		t.Errorf("malformed key: %v", err)
	}
	if err := e.svc.SetSteamKey(ctx, alice, id, "FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF"); !errors.Is(err, steam.ErrInvalidAPIKey) {
		t.Errorf("rejected key: %v", err)
	}
	if list, _ := e.svc.List(ctx, alice); list[0].HasOwnAPIKey {
		t.Fatal("an invalid key was stored")
	}
	if err := e.svc.SetSteamKey(ctx, alice, id, " "+goodKey+" "); err != nil {
		t.Fatal(err)
	}
	e.sync.Wait()
	list, _ := e.svc.List(ctx, alice)
	if !list[0].HasOwnAPIKey {
		t.Error("key not stored")
	}
	row, _ := e.q.CredGet(ctx, id)
	if bytes.Contains(row.Ciphertext, []byte(goodKey)) {
		t.Error("API key stored in the clear")
	}
	if err := e.svc.ClearSteamKey(ctx, alice, id); err != nil {
		t.Fatal(err)
	}
	e.sync.Wait()
	if list, _ := e.svc.List(ctx, alice); list[0].HasOwnAPIKey {
		t.Error("key not removed")
	}

	// Both work again after the master key changed.
	e.loseSteamCredentials(t, id)
	if err := e.svc.SetSteamKey(ctx, alice, id, goodKey); err != nil {
		t.Fatalf("set over unreadable credentials: %v", err)
	}
	e.sync.Wait()
	if list, _ := e.svc.List(ctx, alice); !list[0].HasOwnAPIKey {
		t.Error("key not stored over unreadable credentials")
	}
	e.loseSteamCredentials(t, id)
	if err := e.svc.ClearSteamKey(ctx, alice, id); err != nil {
		t.Fatalf("clear over unreadable credentials: %v", err)
	}
	e.sync.Wait()
	if got, err := e.sync.OpenCredentials(ctx, e.q, id); err != nil || string(got) != `{"v":1}` {
		t.Errorf("credentials after clearing = %q, %v", got, err)
	}
}

// Changing the key answers a needs_reauth status at once: the scheduler skips
// such accounts, so a first sync that is rate limited or cut off by a shutdown
// would otherwise leave the account stuck.
func TestSteamKeyChangeClearsNeedsReauth(t *testing.T) {
	const goodKey = "0123456789ABCDEF0123456789ABCDEF"
	for _, code := range []string{syncsvc.CodeNeedsReauth, syncsvc.CodeCredsUnreadable} {
		for _, op := range []string{"set", "clear"} {
			for _, sync := range []string{"rate limited", "shut down"} {
				t.Run(code+"/"+op+"/"+sync, func(t *testing.T) {
					var validated atomic.Bool
					api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						// Only the validation of a new key gets an answer.
						if op == "set" && validated.CompareAndSwap(false, true) {
							_, _ = w.Write([]byte(`{"response":{"game_count":1,"games":[{"appid":1,"name":"G"}]}}`))
							return
						}
						w.WriteHeader(http.StatusTooManyRequests)
					}))
					defer api.Close()

					e := newEnv(t, stores.GOG, stores.LinkPaste)
					log := slog.New(slog.NewTextHandler(io.Discard, nil))
					now := func() time.Time { return e.now }
					reg := syncsvc.NewRegistry(syncsvc.RegistryConfig{BaseURL: "https://ggl.example.com"})
					reg.Register(steam.New(steam.Options{APIKey: "FEDCBA9876543210FEDCBA9876543210", APIBaseURL: api.URL, StoreBaseURL: api.URL, AssetBaseURL: api.URL, Realm: "https://ggl.example.com"}))
					e.sync = syncsvc.New(syncsvc.Options{DB: e.db, Sealer: e.sealer, Registry: reg, Log: log, Now: now})
					e.svc = New(Options{DB: e.db, Registry: reg, Sync: e.sync, Sealer: e.sealer, BaseURL: "https://ggl.example.com", Log: log, Now: now})
					ctx := context.Background()
					due := e.now
					if sync == "shut down" {
						stopped, cancel := context.WithCancel(ctx)
						cancel()
						e.sync.Start(stopped)
					} else {
						due = due.Add(24 * time.Hour) // past the rate limit's retry
					}

					id, err := e.q.AcctInsert(ctx, sqlc.AcctInsertParams{UserID: alice, Store: "steam", ExternalID: "76561198000000001", DisplayName: "S", NextSyncAt: 1 << 40, CreatedAt: 1})
					if err != nil {
						t.Fatal(err)
					}
					sealed, err := e.sync.SealCredentials(id, []byte(`{"v":1,"api_key":"00000000000000000000000000000000"}`))
					if err != nil {
						t.Fatal(err)
					}
					if err := e.q.CredInsert(ctx, sqlc.CredInsertParams{AccountID: id, Ciphertext: sealed, KeyVersion: 1, UpdatedAt: 1}); err != nil {
						t.Fatal(err)
					}
					if code == syncsvc.CodeCredsUnreadable {
						e.loseSteamCredentials(t, id)
					}
					if _, err := e.db.Exec(`UPDATE store_accounts SET status = 'needs_reauth', status_code = ?, last_error = 'x' WHERE id = ?`, code, id); err != nil {
						t.Fatal(err)
					}

					if op == "set" {
						err = e.svc.SetSteamKey(ctx, alice, id, goodKey)
					} else {
						err = e.svc.ClearSteamKey(ctx, alice, id)
					}
					if err != nil {
						t.Fatal(err)
					}
					e.sync.Wait()
					acct, err := e.q.AcctGet(ctx, id)
					if err != nil {
						t.Fatal(err)
					}
					if acct.Status != "ok" || acct.StatusCode.Valid || acct.LastError.Valid {
						t.Errorf("status %q code %v error %v, want a clean ok", acct.Status, acct.StatusCode, acct.LastError)
					}
					ids, err := e.q.SyncListDue(ctx, sqlc.SyncListDueParams{NextSyncAt: due.Unix(), Limit: 10})
					if err != nil || len(ids) != 1 || ids[0] != id {
						t.Errorf("due accounts = %v, %v; want [%d]", ids, err, id)
					}
				})
			}
		}
	}
}

func TestUnlinkAllForUserCallsEveryConnectorBestEffortAndKeepsRows(t *testing.T) {
	e := newEnv(t, stores.GOG, stores.LinkPaste)
	ctx := context.Background()
	ls, _ := e.svc.Begin(ctx, alice, stores.GOG)
	if _, err := e.svc.CompletePaste(ctx, alice, stores.GOG, ls.FlowID, "c"); err != nil {
		t.Fatal(err)
	}
	e.sync.Wait()
	// A second account of the same user and one of another user.
	e.conn.account = stores.LinkedAccount{ExternalID: "ext-2", DisplayName: "Second", Credentials: []byte(`{"v":1,"refresh":"r2"}`)}
	ls, _ = e.svc.Begin(ctx, alice, stores.GOG)
	if _, err := e.svc.CompletePaste(ctx, alice, stores.GOG, ls.FlowID, "c"); err != nil {
		t.Fatal(err)
	}
	e.conn.account = stores.LinkedAccount{ExternalID: "ext-3", DisplayName: "Bobs", Credentials: []byte(`{"v":1,"refresh":"bob"}`)}
	ls, _ = e.svc.Begin(ctx, bob, stores.GOG)
	if _, err := e.svc.CompletePaste(ctx, bob, stores.GOG, ls.FlowID, "c"); err != nil {
		t.Fatal(err)
	}
	e.sync.Wait()

	e.conn.unlinkE = errors.New("remote refused") // failures are logged, not returned
	e.svc.UnlinkAllForUser(ctx, alice)

	got := map[string]bool{}
	for _, c := range e.conn.unlinked {
		got[string(c)] = true
	}
	if len(e.conn.unlinked) != 2 || !got[`{"v":1,"refresh":"r1"}`] || !got[`{"v":1,"refresh":"r2"}`] || got[`{"v":1,"refresh":"bob"}`] {
		t.Fatalf("Unlink calls = %q, want exactly alice's two accounts", e.conn.unlinked)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM store_accounts`); n != 3 {
		t.Fatalf("UnlinkAllForUser must leave row removal to the deletion: %d accounts", n)
	}
}

// loseSteamCredentials replaces the account's credentials with ones sealed
// under another master key.
func (e *env) loseSteamCredentials(t *testing.T, id int64) {
	t.Helper()
	other, err := crypto.NewSealer(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := other.Seal([]byte(`{"v":1}`), crypto.AAD("store_credentials", id))
	if err != nil {
		t.Fatal(err)
	}
	e.setCredentials(t, id, sealed)
}

func (e *env) setCredentials(t *testing.T, id int64, sealed []byte) {
	t.Helper()
	if _, err := e.db.Exec(`UPDATE store_credentials SET ciphertext = ? WHERE account_id = ?`, sealed, id); err != nil {
		t.Fatal(err)
	}
}

func TestSteamRelinkRepairsUnreadableCredentials(t *testing.T) {
	e := newEnv(t, stores.Steam, stores.LinkRedirect)
	e.conn.account = stores.LinkedAccount{ExternalID: "76561198000000001", DisplayName: "S", Credentials: []byte(`{"v":1}`)}
	ctx := context.Background()
	link := func() int64 {
		t.Helper()
		ls, _ := e.svc.Begin(ctx, alice, stores.Steam)
		v, err := e.svc.CompleteSteam(ctx, alice, ls.FlowID, url.Values{})
		if err != nil {
			t.Fatal(err)
		}
		e.sync.Wait()
		return v.ID
	}
	id := link()
	corrupt, err := e.sync.SealCredentials(id, []byte(`not json`))
	if err != nil {
		t.Fatal(err)
	}
	for name, lose := range map[string]func(){
		"other master key": func() { e.loseSteamCredentials(t, id) },
		"corrupt document": func() { e.setCredentials(t, id, corrupt) },
	} {
		lose()
		link()
		if got, err := e.sync.OpenCredentials(ctx, e.q, id); err != nil || string(got) != `{"v":1}` {
			t.Errorf("%s: credentials after the relink = %q, %v", name, got, err)
		}
	}
}

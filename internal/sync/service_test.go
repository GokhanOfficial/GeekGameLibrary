// SPDX-License-Identifier: AGPL-3.0-or-later

package sync

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	stdsync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/crypto"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/dbtest"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

type fakeConn struct {
	mu    stdsync.Mutex
	store stores.Store
	res   stores.LibraryResult
	err   error
	gate  chan struct{} // when set, FetchLibrary blocks until it is closed
	calls int
	creds []byte // credentials the last call received
}

func (f *fakeConn) Store() stores.Store { return f.store }
func (f *fakeConn) BeginLink(context.Context, stores.BeginLinkRequest) (stores.LinkStart, error) {
	return stores.LinkStart{}, nil
}
func (f *fakeConn) CompleteLink(context.Context, stores.CompleteLinkRequest) (stores.LinkedAccount, error) {
	return stores.LinkedAccount{}, nil
}
func (f *fakeConn) FetchLibrary(_ context.Context, _ stores.AccountRef, creds []byte) (stores.LibraryResult, error) {
	f.mu.Lock()
	f.calls++
	f.creds = creds
	gate, res, err := f.gate, f.res, f.err
	f.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return res, err
}

func (f *fakeConn) set(res stores.LibraryResult, err error) {
	f.mu.Lock()
	f.res, f.err = res, err
	f.mu.Unlock()
}

type clock struct {
	mu stdsync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type env struct {
	db       *sql.DB
	q        *sqlc.Queries
	svc      *Service
	conn     *fakeConn
	clock    *clock
	sealer   *crypto.Sealer
	interval atomic.Int64 // the value the IntervalFunc currently reports
	acct     int64
	user     int64
}

func newEnv(t testing.TB) *env {
	t.Helper()
	conn := dbtest.Open(t)
	sealer, err := crypto.NewSealer(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	fc := &fakeConn{store: stores.GOG}
	reg := &Registry{byStore: map[stores.Store]stores.Connector{stores.GOG: fc}}
	clk := &clock{t: time.Unix(1_800_000_000, 0)}
	e := &env{db: conn, q: sqlc.New(conn), conn: fc, clock: clk, sealer: sealer}
	e.setInterval(12 * time.Hour)
	e.svc = New(Options{
		DB: conn, Sealer: sealer, Registry: reg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		IntervalFunc: func(context.Context) time.Duration { return time.Duration(e.interval.Load()) },
		Now:          clk.Now, Jitter: func(time.Duration) time.Duration { return 0 },
	})
	t.Cleanup(e.svc.Wait)

	if _, err := conn.Exec(`INSERT INTO users (id, username, display_name, created_at) VALUES (1, 'alice', 'Alice', 1)`); err != nil {
		t.Fatal(err)
	}
	e.user = 1
	e.acct = e.addAccount(t, 1, "ext-1", []byte(`{"v":1}`))
	return e
}

func (e *env) addAccount(t testing.TB, user int64, ext string, creds []byte) int64 {
	t.Helper()
	ctx := context.Background()
	id, err := e.q.AcctInsert(ctx, sqlc.AcctInsertParams{UserID: user, Store: "gog", ExternalID: ext, DisplayName: ext, NextSyncAt: e.clock.Now().Unix(), CreatedAt: 1})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := e.svc.SealCredentials(id, creds)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.q.CredInsert(ctx, sqlc.CredInsertParams{AccountID: id, Ciphertext: sealed, KeyVersion: 1, UpdatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	return id
}

// setInterval changes what the IntervalFunc reports, as an admin-panel patch
// does in production.
func (e *env) setInterval(d time.Duration) { e.interval.Store(int64(d)) }

func items(n int) []stores.OwnedItem {
	out := make([]stores.OwnedItem, n)
	for i := range out {
		out[i] = stores.OwnedItem{
			ProductID: fmt.Sprint(1000 + i), Title: fmt.Sprintf("Game %d", i),
			CoverURL:  fmt.Sprintf("https://images.example.com/%d/cover.jpg", i),
			HeroURL:   fmt.Sprintf("https://images.example.com/%d/hero.jpg", i),
			LaunchRef: fmt.Sprintf("goggalaxy://openGameView/%d", 1000+i),
		}
	}
	return out
}

func (e *env) sync(t *testing.T) {
	t.Helper()
	if !e.svc.RunAccount(context.Background(), e.acct) {
		t.Fatal("run was refused")
	}
}

func (e *env) account(t testing.TB) sqlc.StoreAccount {
	t.Helper()
	a, err := e.q.AcctGet(context.Background(), e.acct)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (e *env) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := e.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *env) liveOwnerships(t *testing.T) int {
	return e.count(t, `SELECT COUNT(*) FROM ownerships WHERE account_id = ? AND missing_since IS NULL`, e.acct)
}

func TestSuccessfulSyncStoresEverything(t *testing.T) {
	e := newEnv(t)
	it := items(3)
	played := time.Unix(1_700_000_000, 0)
	mins := int64(90)
	it[0].PlaytimeMinutes, it[0].LastPlayedAt = &mins, &played
	e.conn.set(stores.LibraryResult{Items: it}, nil)
	e.sync(t)

	a := e.account(t)
	if a.Status != StatusOK || a.ItemCount != 3 || !a.LastSuccessAt.Valid || a.StatusCode.Valid || a.LastError.Valid {
		t.Errorf("account after success: %+v", a)
	}
	if want := e.clock.Now().Add(12 * time.Hour).Unix(); a.NextSyncAt != want {
		t.Errorf("next_sync_at = %d, want %d", a.NextSyncAt, want)
	}
	if n := e.liveOwnerships(t); n != 3 {
		t.Errorf("%d ownerships", n)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM store_products WHERE game_id IS NOT NULL`); n != 3 {
		t.Errorf("%d matched products, want 3 (matching runs after sync)", n)
	}
	var pm, lp sql.NullInt64
	if err := e.db.QueryRow(`SELECT playtime_minutes, last_played_at FROM ownerships o JOIN store_products p ON p.id = o.product_id WHERE p.store_product_id = '1000'`).Scan(&pm, &lp); err != nil {
		t.Fatal(err)
	}
	if pm.Int64 != 90 || lp.Int64 != played.Unix() {
		t.Errorf("playtime %+v lastPlayed %+v", pm, lp)
	}
}

func TestChangedIntervalAppliesToTheNextRun(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{Items: items(1)}, nil)
	e.sync(t)
	if got, want := e.account(t).NextSyncAt, e.clock.Now().Add(12*time.Hour).Unix(); got != want {
		t.Fatalf("next_sync_at = %d, want %d", got, want)
	}

	// A shorter interval applies to the run that schedules next, without a
	// restart.
	e.setInterval(30 * time.Minute)
	e.clock.Add(time.Hour)
	e.sync(t)
	if got, want := e.account(t).NextSyncAt, e.clock.Now().Add(30*time.Minute).Unix(); got != want {
		t.Fatalf("next_sync_at = %d after the interval changed, want %d", got, want)
	}

	// Failures are retried after the interval too, capped at failureRetryMax.
	e.setInterval(3 * time.Hour)
	e.conn.set(stores.LibraryResult{}, errors.New("boom"))
	e.sync(t)
	a := e.account(t)
	if a.Status != StatusError {
		t.Fatalf("status = %q after a failed run, want %q", a.Status, StatusError)
	}
	if want := e.clock.Now().Add(failureRetryMax).Unix(); a.NextSyncAt != want {
		t.Fatalf("next_sync_at = %d after a failure, want %d (capped)", a.NextSyncAt, want)
	}
}

func TestNonPositiveIntervalFallsBackToDefault(t *testing.T) {
	e := newEnv(t)
	e.setInterval(0) // as when the settings lookup fails
	e.conn.set(stores.LibraryResult{Items: items(1)}, nil)
	e.sync(t)
	if got, want := e.account(t).NextSyncAt, e.clock.Now().Add(DefaultInterval).Unix(); got != want {
		t.Fatalf("next_sync_at = %d, want the default %d", got, want)
	}
}

func TestEmptyFetchKeepsEverything(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{Items: items(5)}, nil)
	e.sync(t)

	e.clock.Add(13 * time.Hour)
	e.conn.set(stores.LibraryResult{}, nil)
	e.sync(t)

	a := e.account(t)
	if a.Status != StatusWarning || a.StatusCode.String != CodeEmptyFetch || a.ItemCount != 5 {
		t.Errorf("account: %+v", a)
	}
	if n := e.liveOwnerships(t); n != 5 {
		t.Errorf("%d live ownerships after an empty fetch, want 5", n)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM ownerships WHERE missing_since IS NOT NULL`); n != 0 {
		t.Errorf("%d rows marked missing by an empty fetch", n)
	}
	if a.LastSuccessAt.Int64 == a.LastSyncAt.Int64 {
		t.Error("an empty fetch must not count as a success")
	}

	// The next good fetch recovers the status.
	e.clock.Add(13 * time.Hour)
	e.conn.set(stores.LibraryResult{Items: items(5)}, nil)
	e.sync(t)
	if a := e.account(t); a.Status != StatusOK || a.StatusCode.Valid {
		t.Errorf("account did not recover: %+v", a)
	}
}

func TestEmptyFetchForEmptyAccountIsASuccess(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{}, nil)
	e.sync(t)
	if a := e.account(t); a.Status != StatusOK || a.ItemCount != 0 || !a.LastSuccessAt.Valid {
		t.Errorf("account: %+v", a)
	}
}

func TestFailedFetchChangesNothingButStatus(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		status     string
		code       string
		rawLeak    string
		wantFuture bool
	}{
		{"upstream", fmt.Errorf("GET https://secret.example.com/token=abc: %w", stores.ErrUpstream), StatusError, CodeSyncFailed, "secret.example.com", true},
		{"generic", errors.New("dial tcp 10.1.2.3:443: refused"), StatusError, CodeSyncFailed, "10.1.2.3", true},
		{"needs reauth", fmt.Errorf("refresh token xyz: %w", stores.ErrNeedsReauth), StatusNeedsReauth, CodeNeedsReauth, "xyz", true},
		{"private", fmt.Errorf("profile 7656: %w", stores.ErrPrivateProfile), StatusWarning, CodePrivateProfile, "7656", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.conn.set(stores.LibraryResult{Items: items(4)}, nil)
			e.sync(t)
			before := e.account(t)

			e.clock.Add(time.Hour)
			e.conn.set(stores.LibraryResult{}, c.err)
			e.sync(t)

			a := e.account(t)
			if a.Status != c.status || a.StatusCode.String != c.code {
				t.Errorf("status %q/%q, want %q/%q", a.Status, a.StatusCode.String, c.status, c.code)
			}
			if a.ItemCount != before.ItemCount || a.LastSuccessAt != before.LastSuccessAt {
				t.Errorf("item_count/last_success changed: %+v", a)
			}
			if !a.LastError.Valid || bytes.Contains([]byte(a.LastError.String), []byte(c.rawLeak)) {
				t.Errorf("last_error %q must be set and must not contain raw error text", a.LastError.String)
			}
			if n := e.liveOwnerships(t); n != 4 {
				t.Errorf("%d live ownerships, want 4", n)
			}
			if n := e.count(t, `SELECT COUNT(*) FROM ownerships WHERE missing_since IS NOT NULL`); n != 0 {
				t.Errorf("%d rows marked missing", n)
			}
			if a.NextSyncAt <= e.clock.Now().Unix() {
				t.Error("next_sync_at must be in the future")
			}
		})
	}
}

func TestRateLimitedKeepsStatusAndRetriesSooner(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{Items: items(2)}, nil)
	e.sync(t)
	before := e.account(t)

	e.clock.Add(13 * time.Hour)
	e.conn.set(stores.LibraryResult{}, fmt.Errorf("slow down: %w", stores.ErrRateLimited))
	e.sync(t)
	a := e.account(t)
	if a.Status != StatusOK || a.LastError.Valid || a.LastSyncAt != before.LastSyncAt {
		t.Errorf("rate limiting must not touch status: %+v", a)
	}
	if want := e.clock.Now().Add(15 * time.Minute).Unix(); a.NextSyncAt != want {
		t.Errorf("next_sync_at = %d, want %d (sooner than the interval)", a.NextSyncAt, want)
	}
}

func TestRotatedCredentialsArePersistedEvenWhenFetchFails(t *testing.T) {
	e := newEnv(t)
	rotated := []byte(`{"v":1,"refresh":"rotated"}`)
	e.conn.set(stores.LibraryResult{Credentials: rotated, CredentialsExpireAt: time.Unix(1_900_000_000, 0)},
		fmt.Errorf("library page failed: %w", stores.ErrUpstream))
	e.sync(t)

	got, err := e.svc.OpenCredentials(context.Background(), e.q, e.acct)
	if err != nil || !bytes.Equal(got, rotated) {
		t.Fatalf("stored credentials %q err %v, want the rotated blob", got, err)
	}
	row, _ := e.q.CredGet(context.Background(), e.acct)
	if !row.ExpiresAt.Valid || row.ExpiresAt.Int64 != 1_900_000_000 {
		t.Errorf("expires_at %+v", row.ExpiresAt)
	}
	if bytes.Contains(row.Ciphertext, []byte("rotated")) {
		t.Error("credentials are stored in plaintext")
	}
	if e.account(t).Status != StatusError {
		t.Error("the failure itself must still be recorded")
	}
	// The next run uses the rotated credentials.
	e.conn.set(stores.LibraryResult{Items: items(1)}, nil)
	e.sync(t)
	if !bytes.Equal(e.conn.creds, rotated) {
		t.Errorf("next fetch got %q", e.conn.creds)
	}
}

func TestCredentialsBoundToTheirAccount(t *testing.T) {
	e := newEnv(t)
	other := e.addAccount(t, 1, "ext-2", []byte(`{"v":1,"x":"other"}`))
	// Swap the ciphertexts: each row now holds a blob sealed for the other.
	a, _ := e.q.CredGet(context.Background(), e.acct)
	b, _ := e.q.CredGet(context.Background(), other)
	_, _ = e.db.Exec(`UPDATE store_credentials SET ciphertext = ? WHERE account_id = ?`, b.Ciphertext, e.acct)
	_, _ = e.db.Exec(`UPDATE store_credentials SET ciphertext = ? WHERE account_id = ?`, a.Ciphertext, other)
	e.conn.set(stores.LibraryResult{Items: items(1)}, nil)
	e.sync(t)
	if acct := e.account(t); acct.Status != StatusNeedsReauth || acct.StatusCode.String != CodeCredsUnreadable {
		t.Errorf("swapped ciphertext must not open: %+v", acct)
	}
	if e.conn.calls != 0 {
		t.Error("connector must not be called with unreadable credentials")
	}
}

func TestMissingGracePeriod(t *testing.T) {
	e := newEnv(t)
	all := items(4)
	e.conn.set(stores.LibraryResult{Items: all}, nil)
	e.sync(t)

	// Game 3 disappears from a non-empty fetch: marked missing, row kept.
	e.clock.Add(13 * time.Hour)
	e.conn.set(stores.LibraryResult{Items: all[:3]}, nil)
	e.sync(t)
	if n := e.liveOwnerships(t); n != 3 {
		t.Fatalf("%d live ownerships, want 3", n)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM ownerships WHERE account_id = ? AND missing_since = ?`, e.acct, e.clock.Now().Unix()); n != 1 {
		t.Fatalf("%d rows marked missing now, want 1", n)
	}
	if a := e.account(t); a.ItemCount != 3 {
		t.Errorf("item_count %d, want 3", a.ItemCount)
	}

	// Still missing after 20 days: not purged, and the mark keeps its date.
	first := e.clock.Now().Unix()
	e.clock.Add(20 * 24 * time.Hour)
	e.sync(t)
	if n := e.count(t, `SELECT COUNT(*) FROM ownerships WHERE missing_since = ?`, first); n != 1 {
		t.Errorf("missing_since must keep its first date, got %d matching rows", n)
	}

	// It returns: the mark is cleared.
	e.clock.Add(time.Hour)
	e.conn.set(stores.LibraryResult{Items: all}, nil)
	e.sync(t)
	if n := e.liveOwnerships(t); n != 4 {
		t.Errorf("%d live ownerships after the item returned, want 4", n)
	}

	// Gone again for more than 30 days: purged, with the orphan product and game.
	e.clock.Add(time.Hour)
	e.conn.set(stores.LibraryResult{Items: all[:3]}, nil)
	e.sync(t)
	e.clock.Add(31 * 24 * time.Hour)
	e.sync(t)
	if n := e.count(t, `SELECT COUNT(*) FROM ownerships WHERE account_id = ?`, e.acct); n != 3 {
		t.Errorf("%d ownership rows, want 3 after the purge", n)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM store_products`); n != 3 {
		t.Errorf("%d products, want 3 (orphan removed)", n)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM games`); n != 3 {
		t.Errorf("%d games, want 3 (orphan removed)", n)
	}
}

func TestPurgeNeverRunsOnFailedFetch(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{Items: items(3)}, nil)
	e.sync(t)
	// Pretend a row has been missing for a year, then fail repeatedly.
	if _, err := e.db.Exec(`UPDATE ownerships SET missing_since = 1 WHERE product_id = (SELECT MIN(product_id) FROM ownerships)`); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(400 * 24 * time.Hour)
	e.conn.set(stores.LibraryResult{}, errors.New("boom"))
	e.sync(t)
	e.conn.set(stores.LibraryResult{}, nil)
	e.sync(t) // empty fetch with item_count > 0
	if n := e.count(t, `SELECT COUNT(*) FROM ownerships`); n != 3 {
		t.Errorf("%d ownership rows, want 3: failed and empty fetches must never purge", n)
	}
}

func TestArtworkIsNeverBlankedAndOtherAccountsAreUntouched(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{Items: items(2)}, nil)
	e.sync(t)

	// A second account of another user owns game 1000 too.
	if _, err := e.db.Exec(`INSERT INTO users (id, username, display_name, created_at) VALUES (2, 'bob', 'Bob', 1)`); err != nil {
		t.Fatal(err)
	}
	bob := e.addAccount(t, 2, "ext-bob", []byte(`{"v":1}`))
	e.conn.set(stores.LibraryResult{Items: items(1)}, nil)
	if !e.svc.RunAccount(context.Background(), bob) {
		t.Fatal("run refused")
	}

	// Alice's next sync has no artwork (lookups failed) and no launch ref.
	e.clock.Add(13 * time.Hour)
	bare := items(2)
	for i := range bare {
		bare[i].CoverURL, bare[i].HeroURL, bare[i].LaunchRef = "", "", ""
	}
	e.conn.set(stores.LibraryResult{Items: bare}, nil)
	e.sync(t)

	var cover, hero, launch sql.NullString
	if err := e.db.QueryRow(`SELECT cover_url, hero_url, launch_ref FROM store_products WHERE store_product_id = '1000'`).Scan(&cover, &hero, &launch); err != nil {
		t.Fatal(err)
	}
	if cover.String != "https://images.example.com/0/cover.jpg" || hero.String != "https://images.example.com/0/hero.jpg" || launch.String == "" {
		t.Errorf("stored artwork was overwritten: %+v %+v %+v", cover, hero, launch)
	}
	var gcover sql.NullString
	_ = e.db.QueryRow(`SELECT g.cover_url FROM games g JOIN store_products p ON p.game_id = g.id WHERE p.store_product_id = '1000'`).Scan(&gcover)
	if gcover.String == "" {
		t.Error("game artwork lost")
	}
	if n := e.count(t, `SELECT COUNT(*) FROM ownerships WHERE account_id = ? AND missing_since IS NULL`, bob); n != 1 {
		t.Errorf("bob has %d live ownerships, want 1 (alice's sync must not touch it)", n)
	}
}

func TestPlaytimeKeptWhenStoreStopsReportingIt(t *testing.T) {
	e := newEnv(t)
	it := items(1)
	m := int64(120)
	it[0].PlaytimeMinutes = &m
	e.conn.set(stores.LibraryResult{Items: it}, nil)
	e.sync(t)
	it[0].PlaytimeMinutes = nil
	e.conn.set(stores.LibraryResult{Items: it}, nil)
	e.clock.Add(time.Hour)
	e.sync(t)
	var pm sql.NullInt64
	_ = e.db.QueryRow(`SELECT playtime_minutes FROM ownerships`).Scan(&pm)
	if pm.Int64 != 120 {
		t.Errorf("playtime %+v, want 120", pm)
	}
}

func TestDuplicateAndBlankItemsAreHandled(t *testing.T) {
	e := newEnv(t)
	it := items(2)
	it = append(it, it[0], stores.OwnedItem{Title: "no id"})
	it[1].Title = "  "
	e.conn.set(stores.LibraryResult{Items: it}, nil)
	e.sync(t)
	if a := e.account(t); a.Status != StatusOK || a.ItemCount != 2 {
		t.Errorf("account %+v", a)
	}
	var title string
	_ = e.db.QueryRow(`SELECT title FROM store_products WHERE store_product_id = '1001'`).Scan(&title)
	if title != "Product 1001" {
		t.Errorf("blank title stored as %q", title)
	}
}

func TestOneRunPerAccountAndManualCooldown(t *testing.T) {
	e := newEnv(t)
	e.conn.gate = make(chan struct{})
	e.conn.set(stores.LibraryResult{Items: items(1)}, nil)

	if !e.svc.Enqueue(e.acct) {
		t.Fatal("first enqueue refused")
	}
	waitFor(t, func() bool { return e.svc.IsSyncing(e.acct) })
	if e.svc.Enqueue(e.acct) || e.svc.RunAccount(context.Background(), e.acct) {
		t.Error("a second run for the same account must be refused")
	}
	close(e.conn.gate)
	e.svc.Wait()
	if e.svc.IsSyncing(e.acct) {
		t.Error("still marked as syncing")
	}
	if e.conn.calls != 1 {
		t.Errorf("connector called %d times, want 1", e.conn.calls)
	}

	ctx := context.Background()
	if err := e.svc.RequestManual(ctx, e.user, e.acct); err != nil {
		t.Fatal(err)
	}
	e.svc.Wait()
	var cd *CooldownError
	if err := e.svc.RequestManual(ctx, e.user, e.acct); !errors.As(err, &cd) || cd.RetryAfter < 4*time.Minute || cd.RetryAfter > 5*time.Minute {
		t.Fatalf("second manual sync: %v, want a cooldown of about 5 minutes", err)
	}
	if err := e.svc.RequestManual(ctx, 999, e.acct); !errors.Is(err, ErrNotFound) {
		t.Errorf("foreign user: %v, want ErrNotFound", err)
	}
	e.clock.Add(5*time.Minute + time.Second)
	if err := e.svc.RequestManual(ctx, e.user, e.acct); err != nil {
		t.Errorf("after the cooldown: %v", err)
	}
	e.svc.Wait()
	if e.conn.calls != 3 {
		t.Errorf("connector called %d times, want 3", e.conn.calls)
	}
}

// The run in progress may have read the library before the user's purchase, so
// asking during it must leave the next manual sync available.
func TestManualSyncDuringARunKeepsTheCooldown(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{Items: items(1)}, nil)
	gate := make(chan struct{})
	e.conn.gate = gate
	if !e.svc.Enqueue(e.acct) {
		t.Fatal("run was refused")
	}
	ctx := t.Context()
	if err := e.svc.RequestManual(ctx, e.user, e.acct); err != nil {
		t.Fatalf("manual sync during a run: %v", err)
	}
	if err := e.svc.RequestManual(ctx, 999, e.acct); !errors.Is(err, ErrNotFound) {
		t.Errorf("foreign user: %v, want ErrNotFound", err)
	}
	close(gate)
	e.svc.Wait()
	if a := e.account(t); a.ManualSyncAfter.Valid {
		t.Errorf("cooldown started without a new run: %+v", a.ManualSyncAfter)
	}
	if err := e.svc.RequestManual(ctx, e.user, e.acct); err != nil {
		t.Fatalf("manual sync after the run: %v", err)
	}
	e.svc.Wait()
	if e.conn.calls != 2 {
		t.Errorf("connector called %d times, want 2", e.conn.calls)
	}
}

func TestSchedulerRunsOnlyDueAccounts(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{Items: items(1)}, nil)
	reauth := e.addAccount(t, 1, "ext-reauth", []byte(`{"v":1}`))
	_, _ = e.db.Exec(`UPDATE store_accounts SET status = 'needs_reauth' WHERE id = ?`, reauth)
	future := e.addAccount(t, 1, "ext-future", []byte(`{"v":1}`))
	_, _ = e.db.Exec(`UPDATE store_accounts SET next_sync_at = ? WHERE id = ?`, e.clock.Now().Add(time.Hour).Unix(), future)

	n, err := e.svc.RunDue(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("queued %d (err %v), want only the due account", n, err)
	}
	e.svc.Wait()
	if e.conn.calls != 1 {
		t.Errorf("connector called %d times", e.conn.calls)
	}
	if n, _ := e.svc.RunDue(context.Background()); n != 0 {
		t.Errorf("second tick queued %d runs; the account is no longer due", n)
	}
}

func TestSchedulerLoopStopsOnShutdown(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{Items: items(1)}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.svc.Run(ctx, 10*time.Millisecond); close(done) }()
	waitFor(t, func() bool { return e.account(t).ItemCount == 1 })
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("scheduler did not stop")
	}
}

func TestShutdownDuringFetchLeavesAccountUntouched(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{Items: items(2)}, nil)
	e.sync(t)
	before := e.account(t)

	ctx, cancel := context.WithCancel(context.Background())
	e.conn.mu.Lock()
	e.conn.err = context.Canceled
	e.conn.mu.Unlock()
	cancel()
	e.svc.RunAccount(ctx, e.acct)
	if a := e.account(t); a.Status != before.Status || a.LastSyncAt != before.LastSyncAt {
		t.Errorf("account changed during shutdown: %+v", a)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

type recordingMatcher struct{ calls atomic.Int32 }

func (m *recordingMatcher) MatchUnmatched(context.Context) (int, error) {
	m.calls.Add(1)
	return 0, nil
}

func TestExternalIDsArePersistedAndKept(t *testing.T) {
	e := newEnv(t)
	m := &recordingMatcher{}
	e.svc.matcher = m
	its := items(2)
	its[0].ExternalIDs = map[string]string{"gog": "1000", "blank": "  "}
	e.conn.set(stores.LibraryResult{Items: its}, nil)
	e.sync(t)

	var ids sql.NullString
	if err := e.db.QueryRow(`SELECT external_ids FROM store_products WHERE store_product_id = '1000'`).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	if !ids.Valid || ids.String != `{"gog":"1000"}` {
		t.Fatalf("external_ids = %v, want only the non-empty id", ids)
	}
	if err := e.db.QueryRow(`SELECT external_ids FROM store_products WHERE store_product_id = '1001'`).Scan(&ids); err != nil || ids.Valid {
		t.Fatalf("a product without ids keeps NULL: %v %v", ids, err)
	}
	if m.calls.Load() != 1 {
		t.Fatalf("matcher calls = %d, want 1 after the sync", m.calls.Load())
	}

	// A later fetch without ids does not erase what is stored.
	its[0].ExternalIDs = nil
	e.conn.set(stores.LibraryResult{Items: its}, nil)
	e.clock.Add(time.Hour)
	e.sync(t)
	if err := e.db.QueryRow(`SELECT external_ids FROM store_products WHERE store_product_id = '1000'`).Scan(&ids); err != nil || ids.String != `{"gog":"1000"}` {
		t.Fatalf("external_ids after a fetch without ids = %v, %v", ids, err)
	}
}

func TestRegistryFromConfig(t *testing.T) {
	r := NewRegistry(RegistryConfig{})
	if r.Steam() != nil {
		t.Error("steam must need a base URL")
	}
	for _, s := range []stores.Store{stores.GOG, stores.Epic, stores.Amazon} {
		if _, ok := r.Connector(s); !ok {
			t.Errorf("%s missing", s)
		}
	}
	r = NewRegistry(RegistryConfig{BaseURL: "https://ggl.example.com", SteamAPIKey: "0123456789ABCDEF0123456789ABCDEF"})
	if r.Steam() == nil || len(r.Stores()) != 4 || r.Stores()[0] != stores.Steam {
		t.Errorf("stores %v", r.Stores())
	}
}

// A product checked at IGDB before its external ids were known (rows from
// before migration 00003, or a connector that starts reporting ids) is queued
// again when ids arrive or change, and stays checked when they do not.
func TestChangedExternalIDsRequeueIGDBLookup(t *testing.T) {
	e := newEnv(t)
	e.svc.matcher = &recordingMatcher{}
	its := items(1)
	e.conn.set(stores.LibraryResult{Items: its}, nil)
	e.sync(t)

	checked := func() sql.NullInt64 {
		t.Helper()
		var v sql.NullInt64
		if err := e.db.QueryRow(`SELECT igdb_checked_at FROM store_products WHERE store_product_id = '1000'`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	markChecked := func() {
		t.Helper()
		if _, err := e.db.Exec(`UPDATE store_products SET igdb_checked_at = 1 WHERE store_product_id = '1000'`); err != nil {
			t.Fatal(err)
		}
	}
	resync := func(ids map[string]string) {
		t.Helper()
		its[0].ExternalIDs = ids
		e.conn.set(stores.LibraryResult{Items: its}, nil)
		e.clock.Add(time.Hour)
		e.sync(t)
	}

	markChecked()
	resync(map[string]string{"gog": "1000"}) // ids arrive
	if v := checked(); v.Valid {
		t.Fatalf("igdb_checked_at = %v after ids arrived, want NULL", v)
	}

	markChecked()
	resync(map[string]string{"gog": "1000"}) // same ids
	if v := checked(); !v.Valid {
		t.Fatal("unchanged ids must keep the product checked")
	}

	resync(nil) // a fetch without ids keeps the stored ones and the check
	if v := checked(); !v.Valid {
		t.Fatal("a fetch without ids must keep the product checked")
	}

	resync(map[string]string{"gog": "2000"}) // ids change
	if v := checked(); v.Valid {
		t.Fatalf("igdb_checked_at = %v after ids changed, want NULL", v)
	}
}

func BenchmarkSyncApply(b *testing.B) {
	e := newEnv(b)
	acct := e.account(b)
	fetched := items(2000)
	if err := e.svc.apply(b.Context(), acct, fetched, nil); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := e.svc.apply(b.Context(), acct, fetched, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func TestIdleRunDueDoesNotWaitForWriter(t *testing.T) {
	e := newEnv(t)
	if _, err := e.db.Exec("UPDATE store_accounts SET next_sync_at=?", e.clock.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	tx, err := e.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	done := make(chan error, 1)
	go func() { _, err := e.svc.RunDue(t.Context()); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("idle tick waited for SQLite writer")
	}
}

// A store can drop the catalog entry of a game the account still owns.
func TestOwnedGameWithoutCatalogEntryStaysOwned(t *testing.T) {
	e := newEnv(t)
	all := items(3)
	e.conn.set(stores.LibraryResult{Items: all}, nil)
	e.sync(t)

	// The third one loses its entry; "999999" was never a known product.
	delisted := stores.LibraryResult{Items: all[:2], UnresolvedIDs: []string{all[2].ProductID, "999999", all[0].ProductID, all[2].ProductID}}
	e.conn.set(delisted, nil)
	for range 2 {
		e.clock.Add(31 * 24 * time.Hour)
		e.sync(t)
		if n := e.liveOwnerships(t); n != 3 {
			t.Fatalf("%d live ownerships, want 3", n)
		}
		if n := e.count(t, `SELECT COUNT(*) FROM ownerships WHERE last_seen_at = ?`, e.clock.Now().Unix()); n != 3 {
			t.Errorf("%d ownerships seen now, want 3", n)
		}
		if a := e.account(t); a.ItemCount != 3 || a.Status != StatusOK {
			t.Errorf("item_count %d status %q, want 3 ok", a.ItemCount, a.Status)
		}
		if n := e.count(t, `SELECT COUNT(*) FROM store_products`); n != 3 {
			t.Errorf("%d products, want 3: an unresolved id must not create one", n)
		}
	}

	// One marked missing earlier comes back.
	if _, err := e.db.Exec(`UPDATE ownerships SET missing_since = 5`); err != nil {
		t.Fatal(err)
	}
	e.sync(t)
	if n := e.liveOwnerships(t); n != 3 {
		t.Fatalf("%d live ownerships after the missing mark, want 3", n)
	}

	// Without any catalog entry the listing still proves the games are owned.
	e.conn.set(stores.LibraryResult{UnresolvedIDs: []string{all[0].ProductID, all[1].ProductID, all[2].ProductID}}, nil)
	e.sync(t)
	if a := e.account(t); e.liveOwnerships(t) != 3 || a.ItemCount != 3 || a.Status != StatusOK {
		t.Fatalf("nothing resolved: %d live, item_count %d, status %q", e.liveOwnerships(t), a.ItemCount, a.Status)
	}

	// A game the listing no longer has is still marked missing.
	e.conn.set(stores.LibraryResult{Items: all[:2]}, nil)
	e.sync(t)
	if n := e.liveOwnerships(t); n != 2 {
		t.Fatalf("%d live ownerships, want 2", n)
	}
}

// Another account's ownership is no proof for this one.
func TestUnresolvedIDDoesNotGrantOwnership(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{Items: items(2)}, nil)
	e.sync(t)
	if _, err := e.db.Exec(`INSERT INTO users (id, username, display_name, created_at) VALUES (2, 'bob', 'Bob', 1)`); err != nil {
		t.Fatal(err)
	}
	bob := e.addAccount(t, 2, "ext-bob", []byte(`{"v":1}`))
	e.conn.set(stores.LibraryResult{Items: items(1), UnresolvedIDs: []string{items(2)[1].ProductID}}, nil)
	if !e.svc.RunAccount(context.Background(), bob) {
		t.Fatal("run refused")
	}
	if n := e.count(t, `SELECT COUNT(*) FROM ownerships WHERE account_id = ?`, bob); n != 1 {
		t.Fatalf("bob owns %d products, want 1", n)
	}
}

// A store artwork lookup that failed when a game was new must not leave the
// game without images once a later sync gets them.
func TestLaterArtworkReachesMatchedGames(t *testing.T) {
	e := newEnv(t)
	bare := items(4)
	for i := range bare {
		bare[i].CoverURL, bare[i].HeroURL = "", ""
	}
	e.conn.set(stores.LibraryResult{Items: bare}, nil)
	e.sync(t)
	set := func(title, stmt string) {
		t.Helper()
		if _, err := e.db.Exec(`UPDATE games SET `+stmt+` WHERE title = ?`, title); err != nil {
			t.Fatal(err)
		}
	}
	set("Game 1", `hero_url = 'https://images.example.com/fallback.jpg', hero_source = 'igdb', cover_url = 'https://images.example.com/kept.jpg'`)
	set("Game 2", `hero_url = 'https://images.example.com/grid.jpg', hero_source = 'steamgriddb', cover_url = ''`)
	set("Game 3", `hero_url = 'https://images.example.com/first.jpg'`)

	e.conn.set(stores.LibraryResult{Items: items(4)}, nil)
	e.sync(t)
	for title, want := range map[string][3]string{
		"Game 0": {"https://images.example.com/0/cover.jpg", "https://images.example.com/0/hero.jpg", "store"},
		"Game 1": {"https://images.example.com/kept.jpg", "https://images.example.com/1/hero.jpg", "store"},
		"Game 2": {"https://images.example.com/2/cover.jpg", "https://images.example.com/grid.jpg", "steamgriddb"},
		"Game 3": {"https://images.example.com/3/cover.jpg", "https://images.example.com/first.jpg", "store"},
	} {
		var cover, hero sql.NullString
		var source string
		if err := e.db.QueryRow(`SELECT cover_url, hero_url, hero_source FROM games WHERE title = ?`, title).Scan(&cover, &hero, &source); err != nil {
			t.Fatal(err)
		}
		if got := [3]string{cover.String, hero.String, source}; got != want {
			t.Errorf("%s = %v, want %v", title, got, want)
		}
	}
}

// D13: ids the account does not own are no proof that the library was read.
func TestOnlyUnownedUnresolvedIDsCountAsAnEmptyFetch(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{Items: items(2)}, nil)
	e.sync(t)
	e.conn.set(stores.LibraryResult{UnresolvedIDs: []string{"unowned-movie-id"}}, nil)
	e.sync(t)
	if n := e.liveOwnerships(t); n != 2 {
		t.Errorf("%d live ownerships, want 2", n)
	}
	if a := e.account(t); a.ItemCount != 2 || a.Status != StatusWarning || a.StatusCode.String != CodeEmptyFetch {
		t.Errorf("account = %+v, want an empty_fetch warning with 2 items", a)
	}
}

// relink stores new credentials the way accounts.Service does.
func (e *env) relink(t *testing.T, creds string) {
	t.Helper()
	if err := e.svc.PersistCredentials(t.Context(), e.q, e.acct, []byte(creds), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := e.q.AcctRelink(t.Context(), sqlc.AcctRelinkParams{DisplayName: "ext-1", NextSyncAt: e.clock.Now().Unix(), ID: e.acct}); err != nil {
		t.Fatal(err)
	}
}

func TestRelinkDuringASyncWins(t *testing.T) {
	const fresh = `{"v":1,"refresh":"fresh"}`
	stale := stores.LibraryResult{Credentials: []byte(`{"v":1,"refresh":"stale"}`)}
	for _, tc := range []struct {
		name string
		res  stores.LibraryResult
		err  error
		// late unblocks the old run between the relink and its notification.
		late bool
	}{
		{"rotated and rejected", stale, stores.ErrNeedsReauth, false},
		{"rejected", stores.LibraryResult{}, stores.ErrNeedsReauth, false},
		{"empty library", stale, nil, false},
		{"notified late", stale, stores.ErrNeedsReauth, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			calls := func() int { e.conn.mu.Lock(); defer e.conn.mu.Unlock(); return e.conn.calls }
			gate := make(chan struct{})
			e.conn.gate = gate
			e.conn.set(tc.res, tc.err)
			e.svc.Enqueue(e.acct)
			waitFor(t, func() bool { return calls() == 1 })

			e.relink(t, fresh)
			e.conn.mu.Lock()
			e.conn.gate, e.conn.res, e.conn.err = nil, stores.LibraryResult{Items: items(1)}, nil
			e.conn.mu.Unlock()
			if tc.late {
				close(gate)
				e.svc.Wait()
				if a := e.account(t); a.Status != StatusOK {
					t.Errorf("status before the notification = %s", a.Status)
				}
				e.svc.NotifyCredentialsChanged(e.acct)
			} else {
				e.svc.NotifyCredentialsChanged(e.acct)
				close(gate)
			}
			e.svc.Wait()

			if got, err := e.svc.OpenCredentials(t.Context(), e.q, e.acct); err != nil || string(got) != fresh {
				t.Errorf("credentials = %s, %v; want the relinked ones", got, err)
			}
			if n := calls(); n != 2 || string(e.conn.creds) != fresh {
				t.Errorf("%d fetches, the last with %s; want 2 with the new credentials", n, e.conn.creds)
			}
			if a := e.account(t); a.Status != StatusOK || a.ItemCount != 1 {
				t.Errorf("account = %+v", a)
			}
			if e.svc.IsSyncing(e.acct) {
				t.Error("the account is still marked as syncing")
			}
		})
	}
}

func TestCredentialChangeWithoutARunStartsOne(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{Items: items(1)}, nil)
	e.svc.NotifyCredentialsChanged(e.acct)
	e.svc.Wait()
	if e.conn.calls != 1 {
		t.Fatalf("%d fetches, want 1", e.conn.calls)
	}
}

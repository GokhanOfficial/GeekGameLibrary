// SPDX-License-Identifier: AGPL-3.0-or-later

package sync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	stdsync "sync"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/crypto"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc/bulk"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/matching"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/safe"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

// Defaults for Options.
const (
	DefaultInterval       = 12 * time.Hour
	DefaultManualCooldown = 5 * time.Minute
	DefaultConcurrency    = 3
	DefaultFetchTimeout   = 15 * time.Minute
	// MissingGrace is how long an item may stay absent before its ownership
	// row is deleted (decision D13).
	MissingGrace = 30 * 24 * time.Hour

	rateLimitedRetry = 15 * time.Minute
	failureRetryMax  = time.Hour
)

// Account status values and machine-readable status codes.
const (
	StatusOK          = "ok"
	StatusWarning     = "warning"
	StatusNeedsReauth = "needs_reauth"
	StatusError       = "error"

	CodePrivateProfile  = "private_profile"
	CodeEmptyFetch      = "empty_fetch"
	CodeNeedsReauth     = "needs_reauth"
	CodeSyncFailed      = "sync_failed"
	CodeStoreMissing    = "store_unavailable"
	CodeCredsUnreadable = "credentials_unreadable"
)

// User-safe messages stored in store_accounts.last_error. Raw error text from
// connectors never reaches the database or the API.
const (
	msgPrivate     = "The library is private. Make game details public on the store, or add your own API key."
	msgEmptyFetch  = "The store returned no games. The existing library was kept."
	msgNeedsReauth = "Sign in again to reconnect this account."
	msgSyncFailed  = "The sync failed. It will be retried automatically."
	msgStoreGone   = "This store is not available on this server."
	msgCredsGone   = "The stored credentials could not be read. Sign in again to reconnect this account." //nolint:gosec // G101: user-facing text
)

// Options configures a Service.
type Options struct {
	DB       *sql.DB
	Sealer   *crypto.Sealer
	Registry *Registry
	Log      *slog.Logger
	// Matcher matches new products onto games after each sync. Nil falls
	// back to title-only matching.
	Matcher Matcher

	// IntervalFunc returns the current interval between automatic syncs of
	// one account (default DefaultInterval). It is called when a run
	// schedules the next one, so an operator change applies without a
	// restart. A nil func, an error or a non-positive result falls back to
	// DefaultInterval.
	IntervalFunc func(context.Context) time.Duration
	// ManualCooldown is the minimum time between manual syncs of one
	// account (default 5 minutes).
	ManualCooldown time.Duration
	// Concurrency bounds simultaneous runs (default 3).
	Concurrency  int
	FetchTimeout time.Duration

	// Now and Jitter are test hooks. Jitter returns the random offset added
	// to a delay (default: up to +-10%).
	Now    func() time.Time
	Jitter func(d time.Duration) time.Duration
}

// Matcher matches products that have no game yet.
type Matcher interface {
	MatchUnmatched(ctx context.Context) (int, error)
}

// Service runs account syncs. It is safe for concurrent use.
type Service struct {
	db       *sql.DB
	q        *sqlc.Queries
	sealer   *crypto.Sealer
	registry *Registry
	log      *slog.Logger
	matcher  Matcher

	interval               func(context.Context) time.Duration
	cooldown, fetchTimeout time.Duration
	now                    func() time.Time
	jitter                 func(time.Duration) time.Duration

	sem chan struct{}

	mu      stdsync.Mutex
	running map[int64]bool   // accounts queued or running
	gen     map[int64]uint64 // counts credential changes per account
	rerun   map[int64]bool   // running with credentials that were replaced since
	base    context.Context
	wg      stdsync.WaitGroup
}

// New returns a Service. Call Start to give background runs a lifetime.
func New(o Options) *Service {
	s := &Service{
		db: o.DB, q: sqlc.New(o.DB), sealer: o.Sealer, registry: o.Registry, log: o.Log, matcher: o.Matcher,
		interval: o.IntervalFunc, cooldown: o.ManualCooldown, fetchTimeout: o.FetchTimeout,
		now: o.Now, jitter: o.Jitter,
		running: map[int64]bool{}, gen: map[int64]uint64{}, rerun: map[int64]bool{},
		base: context.Background(),
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.cooldown <= 0 {
		s.cooldown = DefaultManualCooldown
	}
	if s.fetchTimeout <= 0 {
		s.fetchTimeout = DefaultFetchTimeout
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.jitter == nil {
		s.jitter = func(d time.Duration) time.Duration {
			span := int64(d) / 5 // +-10%
			if span <= 0 {
				return 0
			}
			return time.Duration(rand.Int64N(span) - span/2) //nolint:gosec // G404: scheduling jitter, not security
		}
	}
	n := o.Concurrency
	if n <= 0 {
		n = DefaultConcurrency
	}
	s.sem = make(chan struct{}, n)
	return s
}

// Start sets the context that bounds background runs: when it is canceled,
// in-flight fetches are interrupted. Call Wait after canceling.
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	s.base = ctx
	s.mu.Unlock()
}

// Wait blocks until all background runs have finished.
func (s *Service) Wait() { s.wg.Wait() }

// matchUnmatched gives new products a game, through the configured Matcher or
// by title alone.
func (s *Service) matchUnmatched(ctx context.Context) (int, error) {
	if s.matcher != nil {
		return s.matcher.MatchUnmatched(ctx)
	}
	return matching.MatchUnmatched(ctx, s.db, s.now)
}

// intervalAt reads the current automatic sync interval. A source that fails or
// reports a non-positive value falls back to DefaultInterval.
func (s *Service) intervalAt(ctx context.Context) time.Duration {
	if s.interval == nil {
		return DefaultInterval
	}
	if d := s.interval(ctx); d > 0 {
		return d
	}
	return DefaultInterval
}

// IsSyncing reports whether a run for the account is queued or in progress.
func (s *Service) IsSyncing(accountID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running[accountID]
}

func (s *Service) claim(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[id] {
		return false
	}
	s.running[id] = true
	return true
}

// release ends a claim. When the credentials changed during the run, the
// account stays claimed for one follow-up run.
func (s *Service) release(id int64) {
	s.mu.Lock()
	again := s.rerun[id]
	delete(s.rerun, id)
	if !again {
		delete(s.running, id)
	}
	s.mu.Unlock()
	if again {
		s.start(id)
	}
}

// beginRun returns the credential generation of a run that is about to read the
// account. Earlier changes need no follow-up run: this one sees them.
func (s *Service) beginRun(id int64) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rerun, id)
	return s.gen[id]
}

// superseded reports whether the credentials changed since beginRun returned gen.
func (s *Service) superseded(id int64, gen uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen[id] != gen
}

// Enqueue starts a background run for the account. It returns false when a
// run for that account is already queued or in progress (one run per
// account).
func (s *Service) Enqueue(accountID int64) bool {
	if !s.claim(accountID) {
		return false
	}
	s.start(accountID)
	return true
}

// NotifyCredentialsChanged starts a run after the account's credentials were
// replaced (a new link, a re-link or a new API key). A run already in progress
// used the old ones: its result is dropped and another run follows it. Call it
// after the new credentials are committed.
func (s *Service) NotifyCredentialsChanged(accountID int64) {
	s.mu.Lock()
	s.gen[accountID]++
	busy := s.running[accountID]
	if busy {
		s.rerun[accountID] = true
	} else {
		s.running[accountID] = true
	}
	s.mu.Unlock()
	if !busy {
		s.start(accountID)
	}
}

// start runs a claimed account in the background and releases it afterwards.
func (s *Service) start(accountID int64) {
	s.mu.Lock()
	ctx := s.base
	s.mu.Unlock()
	s.wg.Go(func() {
		defer s.release(accountID)
		select {
		case s.sem <- struct{}{}:
			defer func() { <-s.sem }()
		case <-ctx.Done():
			return
		}
		s.runSafely(ctx, accountID)
	})
}

// RunAccount runs one sync synchronously. It returns false without doing
// anything when a run for the account is already queued or in progress.
func (s *Service) RunAccount(ctx context.Context, accountID int64) bool {
	if !s.claim(accountID) {
		return false
	}
	defer s.release(accountID)
	s.runSafely(ctx, accountID)
	return true
}

// ErrNotFound: the account does not exist or belongs to someone else.
var ErrNotFound = errors.New("sync: account not found")

// CooldownError is returned by RequestManual during the cooldown.
type CooldownError struct{ RetryAfter time.Duration }

func (e *CooldownError) Error() string {
	return fmt.Sprintf("manual sync available in %s", e.RetryAfter.Round(time.Second))
}

// RequestManual starts a manual sync of the user's account in the background.
// The cooldown is claimed atomically, so concurrent requests start at most
// one run. While a run is queued or in progress it does nothing.
func (s *Service) RequestManual(ctx context.Context, userID, accountID int64) error {
	acct, err := s.q.AcctGetForUser(ctx, sqlc.AcctGetForUserParams{ID: accountID, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("sync: load account: %w", err)
	}
	if !s.claim(accountID) {
		// Nothing new would start, so keep the cooldown for a request that
		// does: the current run may have read the library before the user's
		// latest purchase.
		return nil
	}
	started := false
	defer func() {
		if !started {
			s.release(accountID)
		}
	}()
	now := s.now()
	n, err := s.q.AcctStartManualSync(ctx, sqlc.AcctStartManualSyncParams{
		CooldownEnd: sql.NullInt64{Int64: now.Add(s.cooldown).Unix(), Valid: true},
		ID:          accountID,
		UserID:      userID,
		Now:         sql.NullInt64{Int64: now.Unix(), Valid: true},
	})
	if err != nil {
		return fmt.Errorf("sync: start manual sync: %w", err)
	}
	if n == 0 {
		wait := time.Unix(acct.ManualSyncAfter.Int64, 0).Sub(now)
		return &CooldownError{RetryAfter: max(wait, time.Second)}
	}
	started = true
	s.start(accountID)
	return nil
}

// ScheduleNow makes the account due immediately and starts a run after its
// credentials changed. It does not use the manual cooldown.
func (s *Service) ScheduleNow(ctx context.Context, accountID int64) error {
	if err := s.q.AcctScheduleNow(ctx, sqlc.AcctScheduleNowParams{NextSyncAt: s.now().Unix(), ID: accountID}); err != nil {
		return fmt.Errorf("sync: schedule: %w", err)
	}
	s.NotifyCredentialsChanged(accountID)
	return nil
}

// SealCredentials encrypts plaintext for the account's credentials row.
func (s *Service) SealCredentials(accountID int64, plaintext []byte) ([]byte, error) {
	return s.sealer.Seal(plaintext, crypto.AAD("store_credentials", accountID))
}

// OpenCredentials decrypts the account's stored credentials.
func (s *Service) OpenCredentials(ctx context.Context, q *sqlc.Queries, accountID int64) ([]byte, error) {
	plain, _, err := s.openCredentials(ctx, q, accountID)
	return plain, err
}

// openCredentials also returns the ciphertext, which identifies this version of
// the credentials.
func (s *Service) openCredentials(ctx context.Context, q *sqlc.Queries, accountID int64) (plain, sealed []byte, err error) {
	row, err := q.CredGet(ctx, accountID)
	if err != nil {
		return nil, nil, err
	}
	plain, err = s.sealer.Open(row.Ciphertext, crypto.AAD("store_credentials", accountID))
	return plain, row.Ciphertext, err
}

// rotateCredentials stores credentials a store rotated during a run that read
// previous. It returns false when they were replaced or deleted meanwhile.
func (s *Service) rotateCredentials(ctx context.Context, accountID int64, previous []byte, res stores.LibraryResult) (bool, error) {
	sealed, err := s.SealCredentials(accountID, res.Credentials)
	if err != nil {
		return false, err
	}
	n, err := s.q.CredRotate(ctx, sqlc.CredRotateParams{
		Ciphertext: sealed, KeyVersion: int64(s.sealer.Version()), ExpiresAt: nullTime(&res.CredentialsExpireAt),
		UpdatedAt: s.now().Unix(), AccountID: accountID, Previous: previous,
	})
	return n > 0, err
}

// PersistCredentials seals and stores new credentials.
func (s *Service) PersistCredentials(ctx context.Context, q *sqlc.Queries, accountID int64, blob []byte, expires time.Time) error {
	sealed, err := s.SealCredentials(accountID, blob)
	if err != nil {
		return err
	}
	n, err := q.CredUpdate(ctx, sqlc.CredUpdateParams{
		Ciphertext: sealed, KeyVersion: int64(s.sealer.Version()), ExpiresAt: nullTime(&expires),
		UpdatedAt: s.now().Unix(), AccountID: accountID,
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// nextAfter returns now + d with jitter, as Unix seconds.
func (s *Service) nextAfter(d time.Duration) int64 {
	return s.now().Add(d + s.jitter(d)).Unix()
}

// runSafely is run, with a panic recorded as a failed sync so that one
// account cannot take the server down.
func (s *Service) runSafely(ctx context.Context, id int64) {
	err := safe.Call(func() error {
		s.run(ctx, id)
		return nil
	})
	if err != nil {
		s.log.ErrorContext(ctx, "sync: run failed", "account", id, "err", err)
		s.setFailure(ctx, sqlc.StoreAccount{ID: id}, StatusError, CodeSyncFailed, msgSyncFailed, failureRetryMax)
	}
}

// run performs one sync of an account the caller has claimed.
func (s *Service) run(ctx context.Context, id int64) {
	gen := s.beginRun(id)
	acct, err := s.q.AcctGet(ctx, id)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
			s.log.ErrorContext(ctx, "sync: load account", "account", id, "err", err)
		}
		return
	}
	log := s.log.With("account", id, "store", acct.Store)
	// Read the interval now, so a change made while this run was queued or
	// running applies to the next schedule it computes.
	retry := s.intervalAt(ctx)

	conn, ok := s.registry.Connector(stores.Store(acct.Store))
	if !ok {
		s.setFailure(ctx, acct, StatusError, CodeStoreMissing, msgStoreGone, retry)
		return
	}
	creds, sealed, err := s.openCredentials(ctx, s.q, id)
	if err != nil {
		if s.superseded(id, gen) {
			return
		}
		log.WarnContext(ctx, "sync: credentials unreadable")
		s.setFailure(ctx, acct, StatusNeedsReauth, CodeCredsUnreadable, msgCredsGone, retry)
		return
	}

	fetchCtx, cancel := context.WithTimeout(ctx, s.fetchTimeout)
	ref := stores.AccountRef{ID: id, ExternalID: acct.ExternalID}
	if acct.Store == string(stores.GOG) {
		if rows, err := s.q.SyncKnownGOGArtwork(fetchCtx, id); err == nil {
			ref.KnownArtwork = make(map[string]stores.Artwork, len(rows))
			for _, r := range rows {
				ref.KnownArtwork[r.StoreProductID] = stores.Artwork{CoverURL: r.CoverUrl.String, HeroURL: r.HeroUrl.String}
			}
		}
	}
	res, ferr := conn.FetchLibrary(fetchCtx, ref, creds)
	cancel()

	// A re-link during the fetch wins: whatever the old credentials brought must
	// not replace the new ones or their status.
	if s.superseded(id, gen) {
		return
	}
	// Rotated credentials are persisted first, even when the fetch failed:
	// the store has already invalidated the previous refresh token.
	if res.Credentials != nil {
		pctx, pcancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		current, err := s.rotateCredentials(pctx, id, sealed, res)
		pcancel()
		if err != nil {
			log.ErrorContext(ctx, "sync: persist rotated credentials failed", "err", err)
		} else if !current {
			return // re-linked just now, before the notification
		}
	}

	if ferr != nil {
		s.handleFetchError(ctx, log, acct, ferr, retry)
		return
	}
	if err := s.apply(ctx, acct, res.Items, res.UnresolvedIDs); err != nil {
		if ctx.Err() == nil {
			log.ErrorContext(ctx, "sync: applying library failed", "err", err)
			s.setFailure(ctx, acct, StatusError, CodeSyncFailed, msgSyncFailed, min(retry, failureRetryMax))
		}
		return
	}
	if !slices.ContainsFunc(res.Items, func(item stores.OwnedItem) bool { return item.ProductID != "" }) {
		return
	}
	match := s.matchUnmatched
	if m, ok := s.matcher.(interface {
		MatchAfterSync(context.Context) (int, error)
	}); ok {
		match = m.MatchAfterSync
	}
	// The library is stored: a failure here must not mark the sync failed.
	if err := safe.Call(func() error {
		_, err := match(ctx)
		return err
	}); err != nil && ctx.Err() == nil { // interrupted by a shutdown: RunDue resumes it
		log.ErrorContext(ctx, "sync: matching failed", "err", err)
	}
}

func (s *Service) handleFetchError(ctx context.Context, log *slog.Logger, acct sqlc.StoreAccount, err error, interval time.Duration) {
	if ctx.Err() != nil {
		return // shutting down: leave the account as it was
	}
	switch {
	case errors.Is(err, stores.ErrNeedsReauth):
		s.setFailure(ctx, acct, StatusNeedsReauth, CodeNeedsReauth, msgNeedsReauth, interval)
	case errors.Is(err, stores.ErrPrivateProfile):
		s.setFailure(ctx, acct, StatusWarning, CodePrivateProfile, msgPrivate, interval)
	case errors.Is(err, stores.ErrRateLimited):
		// Status stays as it was; only the retry moves up.
		log.InfoContext(ctx, "sync: rate limited by the store")
		sctx, c := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer c()
		if e := s.q.SyncSetNext(sctx, sqlc.SyncSetNextParams{NextSyncAt: s.nextAfter(rateLimitedRetry), ID: acct.ID}); e != nil {
			log.ErrorContext(ctx, "sync: record rate limit", "err", e)
		}
	default:
		// Log the error class only; connector errors are written to be safe
		// but are never shown to the user verbatim.
		log.WarnContext(ctx, "sync: fetch failed", "err", err)
		s.setFailure(ctx, acct, StatusError, CodeSyncFailed, msgSyncFailed, min(interval, failureRetryMax))
	}
}

// setFailure records a status without touching any library data.
func (s *Service) setFailure(ctx context.Context, acct sqlc.StoreAccount, status, code, msg string, retry time.Duration) {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := s.q.SyncSetStatus(sctx, sqlc.SyncSetStatusParams{
		Status:     status,
		StatusCode: sql.NullString{String: code, Valid: true},
		LastError:  sql.NullString{String: msg, Valid: true},
		LastSyncAt: sql.NullInt64{Int64: s.now().Unix(), Valid: true},
		NextSyncAt: s.nextAfter(retry),
		ID:         acct.ID,
	})
	if err != nil {
		s.log.ErrorContext(ctx, "sync: record status", "account", acct.ID, "err", err)
	}
}

// apply writes a successful fetch.
//
// Safety (D13): a fetch that names no product of an account that previously had
// items changes nothing but the status. Any other fetch upserts everything in one
// transaction, marks absent ownerships missing, clears the mark on returning
// ones and purges rows missing for more than MissingGrace. Owned products among
// unresolved, which the store listed without catalog data, count as present.
func (s *Service) apply(ctx context.Context, acct sqlc.StoreAccount, fetched []stores.OwnedItem, unresolved []string) error {
	items := dedupe(fetched)
	interval := s.intervalAt(ctx)
	now := s.now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := sqlc.New(tx)

	existing, err := q.SyncListOwnedProductIDs(ctx, acct.ID)
	if err != nil {
		return fmt.Errorf("list owned: %w", err)
	}
	upserts, err := bulk.Prepare(ctx, tx)
	if err != nil {
		return fmt.Errorf("prepare upserts: %w", err)
	}
	defer func() { _ = upserts.Close() }()
	seen := make(map[int64]struct{}, len(items))
	for _, it := range items {
		pid, err := upserts.SyncUpsertProduct(ctx, bulk.SyncUpsertProductParams{
			Store:          acct.Store,
			StoreProductID: it.ProductID,
			Title:          itemTitle(it),
			CoverUrl:       httpsURL(it.CoverURL),
			HeroUrl:        httpsURL(it.HeroURL),
			LaunchRef:      capped(it.LaunchRef),
			StoreUrl:       capped(it.StoreURL),
			ExternalIds:    externalIDsJSON(it.ExternalIDs),
			CreatedAt:      now.Unix(),
			UpdatedAt:      now.Unix(),
		})
		if err != nil {
			return fmt.Errorf("upsert product: %w", err)
		}
		seen[pid] = struct{}{}
		if err := upserts.SyncUpsertOwnership(ctx, bulk.SyncUpsertOwnershipParams{
			AccountID:       acct.ID,
			ProductID:       pid,
			PlaytimeMinutes: nullInt(it.PlaytimeMinutes),
			LastPlayedAt:    nullTime(it.LastPlayedAt),
			FirstSeenAt:     now.Unix(),
			LastSeenAt:      now.Unix(),
		}); err != nil {
			return fmt.Errorf("upsert ownership: %w", err)
		}
	}
	for _, id := range unresolved {
		pid, err := q.SyncKeepOwned(ctx, sqlc.SyncKeepOwnedParams{
			At: now.Unix(), AccountID: acct.ID, Store: acct.Store, StoreProductID: id,
		})
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("keep owned: %w", err)
		}
		seen[pid] = struct{}{}
	}
	if len(seen) == 0 && (len(existing) > 0 || acct.ItemCount > 0) {
		_ = tx.Rollback() // releases the write lock setFailure needs
		s.setFailure(ctx, acct, StatusWarning, CodeEmptyFetch, msgEmptyFetch, interval)
		return nil
	}
	if err := q.SyncFillGameArtwork(ctx, acct.ID); err != nil {
		return fmt.Errorf("fill artwork: %w", err)
	}
	for _, pid := range existing {
		if _, ok := seen[pid]; ok {
			continue
		}
		if err := q.SyncMarkMissing(ctx, sqlc.SyncMarkMissingParams{
			MissingSince: sql.NullInt64{Int64: now.Unix(), Valid: true}, AccountID: acct.ID, ProductID: pid,
		}); err != nil {
			return fmt.Errorf("mark missing: %w", err)
		}
	}
	purged, err := q.SyncPurgeMissing(ctx, sqlc.SyncPurgeMissingParams{
		AccountID:    acct.ID,
		MissingSince: sql.NullInt64{Int64: now.Add(-MissingGrace).Unix(), Valid: true},
	})
	if err != nil {
		return fmt.Errorf("purge missing: %w", err)
	}
	if purged > 0 {
		if _, err := q.SyncDeleteOrphanProducts(ctx); err != nil {
			return fmt.Errorf("purge products: %w", err)
		}
		if _, err := q.SyncDeleteOrphanGames(ctx); err != nil {
			return fmt.Errorf("purge games: %w", err)
		}
	}
	if err := q.SyncSetSuccess(ctx, sqlc.SyncSetSuccessParams{
		ItemCount: int64(len(seen)), At: sql.NullInt64{Int64: now.Unix(), Valid: true},
		NextSyncAt: s.nextAfter(interval), ID: acct.ID,
	}); err != nil {
		return fmt.Errorf("record success: %w", err)
	}
	return tx.Commit()
}

// dedupe drops items without a product id and keeps the last of duplicates.
func dedupe(in []stores.OwnedItem) []stores.OwnedItem {
	idx := make(map[string]int, len(in))
	out := make([]stores.OwnedItem, 0, len(in))
	for _, it := range in {
		if it.ProductID == "" {
			continue
		}
		if i, ok := idx[it.ProductID]; ok {
			out[i] = it
			continue
		}
		idx[it.ProductID] = len(out)
		out = append(out, it)
	}
	return out
}

func itemTitle(it stores.OwnedItem) string {
	if t := trimSpace(it.Title); t != "" {
		return t
	}
	return "Product " + it.ProductID
}

// maxURL bounds stored link fields.
const maxURL = 2048

// httpsURL keeps only absolute https URLs; anything else is stored as NULL,
// which also means "keep what we have" on update.
func httpsURL(s string) sql.NullString {
	s = trimSpace(s)
	if len(s) > maxURL || len(s) < len("https://x") || s[:8] != "https://" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func capped(s string) sql.NullString {
	s = trimSpace(s)
	if s == "" || len(s) > maxURL {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

// externalIDsJSON stores the connector's cross-store ids (IGDB matching reads
// them). Empty values are dropped; no ids stores NULL, which keeps what is there.
func externalIDsJSON(ids map[string]string) sql.NullString {
	clean := make(map[string]string, len(ids))
	for k, v := range ids {
		if v = trimSpace(v); k != "" && v != "" && len(k) <= 64 && len(v) <= 256 {
			clean[k] = v
		}
	}
	if len(clean) == 0 {
		return sql.NullString{}
	}
	b, err := json.Marshal(clean) // a string map always marshals
	if err != nil || len(b) > 4<<10 {
		return sql.NullString{}
	}
	return sql.NullString{String: string(b), Valid: true}
}

func nullInt(v *int64) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *v, Valid: true}
}

func nullTime(t *time.Time) sql.NullInt64 {
	if t == nil || t.IsZero() {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: t.Unix(), Valid: true}
}

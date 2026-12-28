// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/igdb"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/imgproxy"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/safe"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

// Defaults for Options.
const (
	DefaultBatch    = 100
	DefaultInterval = 15 * time.Minute
	DefaultBackoff  = 15 * time.Minute
	// MetadataMaxAge is how old IGDB metadata may get before it is refreshed.
	MetadataMaxAge = 30 * 24 * time.Hour
	// RecheckAfter is how long a product IGDB did not know waits before it is
	// looked up again.
	RecheckAfter = 30 * 24 * time.Hour
)

// IGDB is the part of the IGDB client the matcher uses.
type IGDB interface {
	Configured() bool
	LookupExternal(ctx context.Context, refs []igdb.ExternalRef) (map[igdb.ExternalRef]int64, error)
	LookupByTitles(ctx context.Context, titles []string, normalize func(string) string, allowSearch bool) (map[string]int64, error)
	Games(ctx context.Context, ids []int64) (map[int64]igdb.Game, error)
	TimeToBeats(ctx context.Context, ids []int64) (map[int64]igdb.TimeToBeat, error)
}

// Options configures a Service.
type Options struct {
	DB *sql.DB
	// IGDB may be nil or unconfigured: matching then uses titles only.
	IGDB IGDB
	// SteamGridDB may be nil or unconfigured: banners then stay on store or
	// IGDB fallback artwork.
	SteamGridDB SteamGridDB
	// Signer signs artwork URLs in admin responses. Optional.
	Signer *imgproxy.Signer
	Log    *slog.Logger
	// Now is a test hook.
	Now func() time.Time
	// Batch is the number of products per lookup (default 100).
	Batch int
	// Interval is the pause between background passes (default 15 minutes)
	// and Backoff the pause after a failed one (default 15 minutes).
	Interval time.Duration
	Backoff  time.Duration
}

// Service matches store products onto canonical games and keeps IGDB
// metadata fresh. It is safe for concurrent use; database batches are applied
// one at a time.
type Service struct {
	db     *sql.DB
	q      *sqlc.Queries
	igdb   IGDB
	sgdb   SteamGridDB
	signer *imgproxy.Signer
	log    *slog.Logger
	now    func() time.Time
	batch  int

	interval, backoff time.Duration

	bannerGeneration uint64     // guarded by mu
	mu               sync.Mutex // one writing batch at a time
	nudge            chan struct{}
}

// NewService returns a Service.
func NewService(o Options) *Service {
	s := &Service{
		db: o.DB, q: sqlc.New(o.DB), igdb: o.IGDB, sgdb: o.SteamGridDB, signer: o.Signer, log: o.Log, now: o.Now,
		batch: o.Batch, interval: o.Interval, backoff: o.Backoff,
		nudge: make(chan struct{}, 1),
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.batch <= 0 {
		s.batch = DefaultBatch
	}
	if s.interval <= 0 {
		s.interval = DefaultInterval
	}
	if s.backoff <= 0 {
		s.backoff = DefaultBackoff
	}
	return s
}

// IGDBEnabled reports whether IGDB credentials are configured.
func (s *Service) IGDBEnabled() bool { return s.igdb != nil && s.igdb.Configured() }

// Nudge asks the background job to run soon. It never blocks.
func (s *Service) Nudge() {
	select {
	case s.nudge <- struct{}{}:
	default:
	}
}

// Run is the background job: it looks up every unlocked product IGDB has not
// seen yet, re-checks products it did not know long ago, and refreshes stale
// metadata and completion times. Progress lives in the database
// (igdb_checked_at, metadata_updated_at, ttb_checked_at), so a restart resumes where it stopped. Without
// credentials it logs one line and returns: title matching happens in
// MatchUnmatched.
func (s *Service) Run(ctx context.Context) {
	if !s.IGDBEnabled() && !s.SteamGridDBEnabled() {
		s.log.InfoContext(ctx, "IGDB and SteamGridDB credentials are not set: products are matched by title only; set GGL_IGDB_CLIENT_ID/GGL_IGDB_CLIENT_SECRET or GGL_STEAMGRIDDB_API_KEY to enable enrichment")
		return
	}
	for {
		wait := s.interval
		if err := safe.Call(func() error { return s.Pass(ctx) }); err != nil {
			if ctx.Err() != nil {
				return
			}
			s.log.WarnContext(ctx, "matching: background pass failed, will retry", "err", err, "retry_in", s.backoff.String())
			wait = s.backoff
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-s.nudge:
			t.Stop()
		}
	}
}

// Pass runs one background pass: IGDB backfill, metadata refresh and duplicate
// reconciliation (when configured), and SteamGridDB banner enrichment (when
// configured). The two services fail independently.
func (s *Service) Pass(ctx context.Context) error {
	var igdbErr, bannerErr error
	if s.IGDBEnabled() {
		igdbErr = s.igdbPass(ctx)
	}
	if s.SteamGridDBEnabled() && ctx.Err() == nil {
		var n int
		n, bannerErr = s.RefreshBanners(ctx)
		if n > 0 {
			s.log.InfoContext(ctx, "matching: refreshed SteamGridDB banners", "games", n)
		}
	}
	return errors.Join(igdbErr, bannerErr)
}

func (s *Service) igdbPass(ctx context.Context) error {
	n, lookupErr := s.Backfill(ctx)
	if n > 0 {
		s.log.InfoContext(ctx, "matching: looked up products at IGDB", "products", n)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Failing lookups must not keep the known games from their metadata.
	reconcileErr := s.reconcileAndLog(ctx)
	m, metadataErr := s.RefreshMetadata(ctx)
	if m > 0 {
		s.log.InfoContext(ctx, "matching: refreshed IGDB metadata", "games", m)
	}
	// Metadata brings titles that can join duplicates, also when it stopped early.
	return errors.Join(lookupErr, reconcileErr, metadataErr, s.reconcileAndLog(ctx))
}

// MatchUnmatched gives every unlocked product without a game one. With IGDB
// configured a failed lookup falls back to titles, and the background job
// looks the product up again later. It returns how many products were
// matched.
func (s *Service) MatchUnmatched(ctx context.Context) (int, error) {
	return s.matchUnmatched(ctx, false)
}

// MatchAfterSync also checks for changed external IDs on existing products.
func (s *Service) MatchAfterSync(ctx context.Context) (int, error) {
	return s.matchUnmatched(ctx, true)
}

func (s *Service) matchUnmatched(ctx context.Context, synced bool) (int, error) {
	total := 0
	for {
		n, listed, err := s.unmatchedBatch(ctx)
		total += n
		if err != nil {
			return total, err
		}
		if listed < s.batch {
			break
		}
	}
	if total == 0 && !synced {
		return 0, nil
	}
	if err := s.reconcileAndLog(ctx); err != nil {
		return total, err
	}
	if s.IGDBEnabled() {
		// New products, products whose external ids a sync just changed and
		// games still without metadata wait for the job; wake it instead of
		// waiting for the next interval.
		if pending, err := s.q.MatchCountIGDBPending(ctx); err == nil && pending > 0 {
			s.Nudge()
		}
		if pending, err := s.q.MatchCountMetadataPending(ctx); err == nil && pending > 0 {
			s.Nudge()
		}
	}
	if s.SteamGridDBEnabled() {
		if pending, err := s.q.MatchCountBannersPending(ctx); err == nil && pending > 0 {
			s.Nudge()
		}
	}
	return total, nil
}

func (s *Service) unmatchedBatch(ctx context.Context) (matched, listed int, err error) {
	products, err := s.q.MatchListUnmatched(ctx, int64(s.batch))
	if err != nil {
		return 0, 0, fmt.Errorf("matching: list unmatched: %w", err)
	}
	if len(products) == 0 {
		return 0, 0, nil
	}
	found, err := s.lookup(ctx, products, false)
	if err != nil {
		return 0, len(products), err
	}
	n, err := s.apply(ctx, products, found, false)
	return n, len(products), err
}

// Backfill looks up products that were never checked at IGDB, then products
// IGDB did not know a long time ago, in batches. A failed lookup stops it
// (nothing is marked checked), so it resumes cleanly on the next call. When only
// title searches fail, those products stay unchecked for the next call, the
// others are stored, and the error is returned at the end.
func (s *Service) Backfill(ctx context.Context) (int, error) {
	if !s.IGDBEnabled() {
		return 0, nil
	}
	total := 0
	var searchErr error
	failed := map[int64]bool{} // still queued, but done for this call
	for {
		before := len(failed)
		listed, failure, err := s.backfillBatch(ctx, failed)
		if failure != nil {
			searchErr = failure
		}
		total += listed - (len(failed) - before)
		if err != nil || listed == 0 {
			return total, errors.Join(searchErr, err)
		}
	}
}

// backfillBatch looks up the next products that are not in failed and returns
// how many there were. Products whose title search failed are added to failed,
// and searchErr says why.
func (s *Service) backfillBatch(ctx context.Context, failed map[int64]bool) (listed int, searchErr, err error) {
	next := func(products []sqlc.StoreProduct) []sqlc.StoreProduct {
		products = slices.DeleteFunc(products, func(p sqlc.StoreProduct) bool { return failed[p.ID] })
		return products[:min(len(products), s.batch)]
	}
	limit := int64(s.batch + len(failed))
	products, err := s.q.MatchListIGDBPending(ctx, limit)
	if err != nil {
		return 0, nil, fmt.Errorf("matching: list pending: %w", err)
	}
	if products = next(products); len(products) == 0 {
		cutoff := s.now().Add(-RecheckAfter).Unix()
		products, err = s.q.MatchListIGDBStale(ctx, sqlc.MatchListIGDBStaleParams{IgdbCheckedAt: sql.NullInt64{Int64: cutoff, Valid: true}, Limit: limit})
		if err != nil {
			return 0, nil, fmt.Errorf("matching: list stale: %w", err)
		}
		products = next(products)
	}
	if len(products) == 0 {
		return 0, nil, nil
	}
	found, err := s.lookup(ctx, products, true)
	if err != nil {
		return 0, nil, err
	}
	if _, err := s.apply(ctx, products, found, true); err != nil {
		return 0, nil, err
	}
	for _, p := range products {
		if found.searchFailed(p) {
			failed[p.ID], searchErr = true, found.unsearched
		}
	}
	return len(products), searchErr, nil
}

// PendingLookups counts unlocked products IGDB has not looked at yet.
func (s *Service) PendingLookups(ctx context.Context) (int64, error) {
	return s.q.MatchCountIGDBPending(ctx)
}

// apply matches a batch of products in one transaction, using what IGDB
// answered for them. The lookup runs before it, outside the lock and any
// transaction, so a slow background search never holds up a sync. searched
// tells that the lookup included the search fallback, so its misses count as
// checked. It returns how many products got (or kept) a game.
func (s *Service) apply(ctx context.Context, products []sqlc.StoreProduct, found lookups, searched bool) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("matching: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := sqlc.New(tx)

	// Record every result before moving anything, so merge decisions see what
	// the whole batch resolved to. Products with an IGDB hit are applied first:
	// their games exist before the others look for a title.
	type item struct{ product, igdbID int64 }
	var hits, misses []item
	for _, listed := range products {
		p, err := q.MatchGetProduct(ctx, listed.ID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("matching: load product: %w", err)
		}
		if p.MatchLocked != 0 {
			continue
		}
		it := item{product: p.ID, igdbID: found.resolve(p)}
		// A sync lookup skips the search fallback, so its misses stay
		// unchecked for the background job.
		if it.igdbID > 0 || searched && !found.searchFailed(p) {
			if _, err := q.MatchMarkProductChecked(ctx, sqlc.MatchMarkProductCheckedParams{
				IgdbID:    sql.NullInt64{Int64: it.igdbID, Valid: it.igdbID > 0},
				CheckedAt: sql.NullInt64{Int64: now.Unix(), Valid: true}, ID: p.ID,
			}); err != nil {
				return 0, fmt.Errorf("matching: mark checked: %w", err)
			}
		}
		if it.igdbID > 0 {
			hits = append(hits, it)
		} else {
			misses = append(misses, it)
		}
	}

	matched := 0
	for _, it := range append(hits, misses...) {
		// Reload: an earlier item may have moved this product.
		p, err := q.MatchGetProduct(ctx, it.product)
		if err != nil {
			return 0, fmt.Errorf("matching: load product: %w", err)
		}
		if p.Store == string(stores.Steam) {
			// A banner lookup under way does not know this AppID.
			s.bannerGeneration++
		}
		switch {
		case it.igdbID > 0:
			if err := attachIGDB(ctx, q, p, it.igdbID, now); err != nil {
				return 0, err
			}
			matched++
		case !p.GameID.Valid:
			res, err := matchProduct(ctx, q, p, now)
			if err != nil {
				return 0, err
			}
			if !res.Skipped {
				matched++
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("matching: commit: %w", err)
	}
	return matched, nil
}

// lookups is what IGDB answered for a batch.
type lookups struct {
	refs   map[igdb.ExternalRef]int64
	titles map[string]int64
	// unsearched reports the titles whose search failed; nil when none did.
	unsearched *igdb.SearchError
}

// searchFailed reports whether p is unresolved only because its title search
// failed.
func (l lookups) searchFailed(p sqlc.StoreProduct) bool {
	return l.unsearched != nil && l.resolve(p) == 0 && slices.Contains(l.unsearched.Titles, p.Title)
}

// resolve returns the IGDB game of a product: its external ids first, tried in
// order of reliability, then its title; 0 when neither resolved.
func (l lookups) resolve(p sqlc.StoreProduct) int64 {
	if id := resolveRefs(l.refs, p); id > 0 {
		return id
	}
	return l.titles[p.Title]
}

// lookup asks IGDB about a batch: external ids first (highest confidence),
// then slugs and names for the products those did not resolve. strict also
// allows the search fallback and returns lookup errors; failed searches are
// part of the result.
func (s *Service) lookup(ctx context.Context, products []sqlc.StoreProduct, strict bool) (lookups, error) {
	var out lookups
	if !s.IGDBEnabled() {
		return out, nil
	}
	var refs []igdb.ExternalRef
	for _, p := range products {
		if p.MatchLocked == 0 {
			refs = append(refs, productRefs(p)...)
		}
	}
	fail := func(err error) (lookups, error) {
		if strict || ctx.Err() != nil {
			return lookups{}, err
		}
		s.log.WarnContext(ctx, "matching: IGDB lookup failed, matching by title", "err", err)
		return out, nil
	}
	if len(refs) > 0 {
		res, err := s.igdb.LookupExternal(ctx, refs)
		if err != nil {
			return fail(err)
		}
		out.refs = res
	}
	var titles []string
	for _, p := range products {
		if p.MatchLocked == 0 && resolveRefs(out.refs, p) == 0 {
			titles = append(titles, p.Title)
		}
	}
	if len(titles) > 0 {
		res, err := s.igdb.LookupByTitles(ctx, titles, Normalize, strict)
		if err != nil && !errors.As(err, &out.unsearched) {
			return fail(err)
		}
		out.titles = res
	}
	return out, nil
}

// productRefs reads the connector's external ids stored on the product.
func productRefs(p sqlc.StoreProduct) []igdb.ExternalRef {
	if !p.ExternalIds.Valid || p.ExternalIds.String == "" {
		return nil
	}
	var ids map[string]string
	if err := json.Unmarshal([]byte(p.ExternalIds.String), &ids); err != nil {
		return nil
	}
	return igdb.RefsFor(ids)
}

// resolveRefs returns the IGDB game a product's references resolved to; 0
// when none did.
func resolveRefs(found map[igdb.ExternalRef]int64, p sqlc.StoreProduct) int64 {
	for _, ref := range productRefs(p) {
		if id := found[ref]; id > 0 {
			return id
		}
	}
	return 0
}

// attachIGDB puts an unlocked product into the game for IGDB game igdbID.
//
//  1. A game with that igdb_id exists: join it.
//  2. Otherwise the product's current game adopts the id when it has none and
//     none of its other products resolved to a different IGDB game.
//  3. Otherwise a game without an id that has the product's title, no locked
//     product and no product resolved elsewhere adopts the id.
//  4. Otherwise the product moves to a new game that carries the id.
//
// Other such same-title games are absorbed into the result. A game left without
// products is deleted, and its hidden-game rows follow the product to its new
// game. Re-running with the same input changes nothing.
func attachIGDB(ctx context.Context, q *sqlc.Queries, p sqlc.StoreProduct, igdbID int64, now time.Time) error {
	key := titleKey(p.Title)
	nid := sql.NullInt64{Int64: igdbID, Valid: true}
	target, err := q.MatchGameByIGDB(ctx, nid)
	switch {
	case err == nil:
		if err := moveProduct(ctx, q, p, target.ID, now); err != nil {
			return err
		}
		return absorbTwins(ctx, q, target.ID, nid, now, key, target.NormalizedTitle)
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("matching: find igdb game: %w", err)
	}

	if p.GameID.Valid {
		cur, err := q.MatchGetGame(ctx, p.GameID.Int64)
		if err != nil {
			return fmt.Errorf("matching: load game: %w", err)
		}
		if !cur.IgdbID.Valid {
			conflicts, err := q.MatchSiblingConflicts(ctx, sqlc.MatchSiblingConflictsParams{
				GameID: p.GameID, ID: p.ID, IgdbID: nid,
			})
			if err != nil {
				return fmt.Errorf("matching: sibling check: %w", err)
			}
			if conflicts == 0 {
				if err := adoptGame(ctx, q, p, cur.ID, nid, now); err != nil {
					return err
				}
				return absorbTwins(ctx, q, cur.ID, nid, now, key, cur.NormalizedTitle)
			}
		}
	}

	twins, err := unclaimedByTitle(ctx, q, key, nid)
	if err != nil {
		return err
	}
	if len(twins) > 0 {
		if err := adoptGame(ctx, q, p, twins[0].ID, nid, now); err != nil {
			return err
		}
		return absorbTwins(ctx, q, twins[0].ID, nid, now, key)
	}

	title := p.Title
	if title == "" {
		title = "Untitled"
	}
	gameID, err := q.MatchInsertIGDBGame(ctx, sqlc.MatchInsertIGDBGameParams{
		Title: title, SortTitle: SortTitle(title), NormalizedTitle: titleKey(title),
		IgdbID:    nid,
		CoverUrl:  nullable(p.CoverUrl),
		HeroUrl:   nullable(p.HeroUrl),
		CreatedAt: now.Unix(),
	})
	if err != nil {
		return fmt.Errorf("matching: create igdb game: %w", err)
	}
	return moveProduct(ctx, q, p, gameID, now)
}

// adoptGame gives gameID the IGDB id and attaches p to it.
func adoptGame(ctx context.Context, q *sqlc.Queries, p sqlc.StoreProduct, gameID int64, igdbID sql.NullInt64, now time.Time) error {
	if _, err := q.MatchSetGameIGDB(ctx, sqlc.MatchSetGameIGDBParams{IgdbID: igdbID, ID: gameID}); err != nil {
		return fmt.Errorf("matching: set igdb id: %w", err)
	}
	return moveProduct(ctx, q, p, gameID, now)
}

// unclaimedByTitle lists the games without an IGDB id that may stand for IGDB
// game igdbID under title key. Symbol-only titles are never compared.
func unclaimedByTitle(ctx context.Context, q *sqlc.Queries, key string, igdbID sql.NullInt64) ([]sqlc.MatchListUnclaimedByTitleRow, error) {
	if strings.HasPrefix(key, "~") {
		return nil, nil
	}
	rows, err := q.MatchListUnclaimedByTitle(ctx, sqlc.MatchListUnclaimedByTitleParams{NormalizedTitle: key, IgdbID: igdbID})
	if err != nil {
		return nil, fmt.Errorf("matching: find unclaimed games: %w", err)
	}
	return rows, nil
}

// absorbTwins merges unclaimed duplicates with one of the title keys into the
// IGDB game target. A title another IGDB game also carries is ambiguous and
// absorbs nothing.
func absorbTwins(ctx context.Context, q *sqlc.Queries, target int64, igdbID sql.NullInt64, now time.Time, keys ...string) error {
	for _, key := range slices.Compact(keys) {
		others, err := q.MatchCountOtherIGDBByTitle(ctx, sqlc.MatchCountOtherIGDBByTitleParams{ID: target, Title: key})
		if err != nil {
			return fmt.Errorf("matching: count same-title games: %w", err)
		}
		if others > 0 {
			continue
		}
		twins, err := unclaimedByTitle(ctx, q, key, igdbID)
		if err != nil {
			return err
		}
		for _, t := range twins {
			if err := absorbGame(ctx, q, t.ID, target, t.CoverUrl, t.HeroUrl, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// absorbGame moves the unlocked products of source into target, fills artwork
// target lacks and deletes source once it is empty.
func absorbGame(ctx context.Context, q *sqlc.Queries, source, target int64, cover, hero sql.NullString, now time.Time) error {
	if err := q.MatchClearAbsorbingGameBannerCheck(ctx, sqlc.MatchClearAbsorbingGameBannerCheckParams{
		TargetID: target, SourceID: sql.NullInt64{Int64: source, Valid: true},
	}); err != nil {
		return fmt.Errorf("matching: requeue banner: %w", err)
	}
	if err := q.MatchMoveUnlockedProducts(ctx, sqlc.MatchMoveUnlockedProductsParams{
		TargetID:  sql.NullInt64{Int64: target, Valid: true},
		MatchedAt: sql.NullInt64{Int64: now.Unix(), Valid: true},
		SourceID:  sql.NullInt64{Int64: source, Valid: true},
	}); err != nil {
		return fmt.Errorf("matching: move products: %w", err)
	}
	if err := fillArtwork(ctx, q, target, cover, hero); err != nil {
		return err
	}
	return dropIfEmpty(ctx, q, source, target)
}

// requeueBanner makes the background job look up the banner of gameID again when
// p, which joins it, brings a Steam AppID.
func requeueBanner(ctx context.Context, q *sqlc.Queries, p sqlc.StoreProduct, gameID int64) error {
	if p.Store != string(stores.Steam) {
		return nil
	}
	if err := q.MatchClearGameBannerCheck(ctx, gameID); err != nil {
		return fmt.Errorf("matching: requeue banner: %w", err)
	}
	return nil
}

// fillArtwork backfills artwork a game lacks. It replaces only an IGDB hero,
// which store artwork outranks (D28).
func fillArtwork(ctx context.Context, q *sqlc.Queries, gameID int64, cover, hero sql.NullString) error {
	cover, hero = nullable(cover), nullable(hero)
	if !cover.Valid && !hero.Valid {
		return nil
	}
	if err := q.MatchFillGameArtwork(ctx, sqlc.MatchFillGameArtworkParams{ID: gameID, CoverUrl: cover, HeroUrl: hero}); err != nil {
		return fmt.Errorf("matching: fill artwork: %w", err)
	}
	return nil
}

// markProduct records match_source igdb for a product already in gameID.
func markProduct(ctx context.Context, q *sqlc.Queries, p sqlc.StoreProduct, gameID int64, now time.Time) error {
	if p.GameID.Valid && p.GameID.Int64 == gameID && p.MatchSource.String == SourceIGDB {
		return nil
	}
	if _, err := q.MatchSetProduct(ctx, sqlc.MatchSetProductParams{
		GameID:      sql.NullInt64{Int64: gameID, Valid: true},
		MatchSource: sql.NullString{String: SourceIGDB, Valid: true},
		MatchedAt:   sql.NullInt64{Int64: now.Unix(), Valid: true},
		ID:          p.ID,
	}); err != nil {
		return fmt.Errorf("matching: attach product: %w", err)
	}
	return nil
}

// moveProduct attaches p to gameID, fills artwork that game lacks and deletes
// the game p left when it is now empty.
func moveProduct(ctx context.Context, q *sqlc.Queries, p sqlc.StoreProduct, gameID int64, now time.Time) error {
	if err := markProduct(ctx, q, p, gameID, now); err != nil {
		return err
	}
	if p.GameID.Int64 != gameID {
		if err := requeueBanner(ctx, q, p, gameID); err != nil {
			return err
		}
	}
	if err := fillArtwork(ctx, q, gameID, p.CoverUrl, p.HeroUrl); err != nil {
		return err
	}
	if p.GameID.Valid && p.GameID.Int64 != gameID {
		if err := copyOwnersHidden(ctx, q, p, gameID); err != nil {
			return err
		}
		return dropIfEmpty(ctx, q, p.GameID.Int64, gameID)
	}
	return nil
}

// copyOwnersHidden hides gameID, which p moves to, for the owners of p who hid
// the game it leaves. Otherwise the move would show them as owners again.
func copyOwnersHidden(ctx context.Context, q *sqlc.Queries, p sqlc.StoreProduct, gameID int64) error {
	if err := q.MatchCopyProductOwnerHidden(ctx, sqlc.MatchCopyProductOwnerHiddenParams{
		TargetID: gameID, SourceID: p.GameID.Int64, ProductID: p.ID,
	}); err != nil {
		return fmt.Errorf("matching: copy hidden rows: %w", err)
	}
	return nil
}

// dropIfEmpty deletes the game when no product is left in it. Hidden-game rows
// of the deleted game move to dest, so a user who hid it keeps it hidden.
func dropIfEmpty(ctx context.Context, q *sqlc.Queries, gameID, dest int64) error {
	n, err := q.MatchGameProductCount(ctx, sql.NullInt64{Int64: gameID, Valid: true})
	if err != nil {
		return fmt.Errorf("matching: count products: %w", err)
	}
	if n > 0 {
		return nil
	}
	if err := q.MatchCopyHidden(ctx, sqlc.MatchCopyHiddenParams{TargetID: dest, SourceID: gameID}); err != nil {
		return fmt.Errorf("matching: move hidden rows: %w", err)
	}
	if err := q.MatchDeleteGame(ctx, gameID); err != nil {
		return fmt.Errorf("matching: delete empty game: %w", err)
	}
	return nil
}

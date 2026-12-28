// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/steamgriddb"
)

const (
	// bannerRetry is how long a game whose lookup failed waits. It leaves the
	// front of the queue meanwhile, so it cannot hold back the others.
	bannerRetry = 6 * time.Hour
	// maxBannerFailures lookups failing in a row count as an outage and end
	// the pass.
	maxBannerFailures = 3
)

// SteamGridDB is the part of the SteamGridDB client the matcher uses to enrich
// horizontal game banners (920x430 / 460x215 static grids).
type SteamGridDB interface {
	Configured() bool
	BannersBySteamIDs(ctx context.Context, appIDs []string) (steamgriddb.SteamBannerResult, error)
	BannerByTitle(ctx context.Context, title string, normalize func(string) string) (string, error)
}

// SteamGridDBEnabled reports whether a SteamGridDB API key is configured.
func (s *Service) SteamGridDBEnabled() bool { return s.sgdb != nil && s.sgdb.Configured() }

// PendingBanners counts games that have not been checked at SteamGridDB yet.
func (s *Service) PendingBanners(ctx context.Context) (int64, error) {
	return s.q.MatchCountBannersPending(ctx)
}

// ResetBanners restores store banners on games that still hold an IGDB hero
// banner, clears every game's SteamGridDB check timestamp so the background
// job re-fetches horizontal banners, and wakes the worker. It returns how many
// games were queued.
func (s *Service) ResetBanners(ctx context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("matching: reset banners begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := sqlc.New(tx)
	if err := q.MatchRestoreStoreHeroesFromIGDB(ctx); err != nil {
		return 0, fmt.Errorf("matching: restore store heroes: %w", err)
	}
	n, err := q.MatchResetAllBanners(ctx)
	if err != nil {
		return 0, fmt.Errorf("matching: reset banners: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("matching: reset banners commit: %w", err)
	}
	s.bannerGeneration++
	if s.SteamGridDBEnabled() {
		s.Nudge()
	}
	return n, nil
}

// RefreshBanners fetches horizontal banners from SteamGridDB for games that
// have not been checked yet or whose check is older than MetadataMaxAge. A
// failed lookup postpones that game only. It returns how many games received a
// SteamGridDB banner, and an error when SteamGridDB seems to be down.
func (s *Service) RefreshBanners(ctx context.Context) (int, error) {
	if !s.SteamGridDBEnabled() {
		return 0, nil
	}
	total := 0
	for {
		n, listed, err := s.bannerBatch(ctx)
		total += n
		if err != nil {
			return total, err
		}
		if listed < s.batch {
			return total, nil
		}
	}
}

// bannerQueue returns the next games to check and the banner generation they
// were listed in.
func (s *Service) bannerQueue(ctx context.Context, now time.Time) (uint64, []sqlc.MatchListGamesNeedingBannersRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.q.MatchListGamesNeedingBanners(ctx, sqlc.MatchListGamesNeedingBannersParams{
		SgdbCheckedAt: sql.NullInt64{Int64: now.Add(-MetadataMaxAge).Unix(), Valid: true},
		Limit:         int64(s.batch),
	})
	return s.bannerGeneration, rows, err
}

func (s *Service) bannerBatch(ctx context.Context) (updated, listed int, err error) {
	now := s.now()
	generation, rows, err := s.bannerQueue(ctx, now)
	if err != nil {
		return 0, 0, fmt.Errorf("matching: list banner queue: %w", err)
	}
	if len(rows) == 0 {
		return 0, 0, nil
	}

	found, outage := s.lookupBanners(ctx, rows)
	if ctx.Err() != nil {
		return 0, 0, ctx.Err()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	// A reset can clear a timestamp that was already NULL.
	if generation != s.bannerGeneration {
		return 0, 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("matching: banners begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := sqlc.New(tx)
	at := sql.NullInt64{Int64: now.Unix(), Valid: true}
	retry := sql.NullInt64{Int64: now.Add(bannerRetry - MetadataMaxAge).Unix(), Valid: true}
	for _, r := range rows {
		res, ok := found[r.ID]
		if !ok {
			continue // not reached before the outage
		}
		if u := res.url; u != "" {
			if err := q.MatchApplySteamGridDBBanner(ctx, sqlc.MatchApplySteamGridDBBannerParams{
				HeroUrl: sql.NullString{String: u, Valid: true},
				At:      at,
				ID:      r.ID,
			}); err != nil {
				return 0, 0, fmt.Errorf("matching: apply banner: %w", err)
			}
			updated++
			continue
		}
		checked := at
		if res.failed {
			checked = retry
		}
		if err := q.MatchTouchGameBanner(ctx, sqlc.MatchTouchGameBannerParams{
			SgdbCheckedAt: checked,
			ID:            r.ID,
		}); err != nil {
			return 0, 0, fmt.Errorf("matching: touch banner: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("matching: banners commit: %w", err)
	}
	s.bannerGeneration++
	return updated, len(rows), outage
}

// bannerResult is the outcome of one game's lookup: a banner, none ("") or a
// failure.
type bannerResult struct {
	url    string
	failed bool
}

// lookupBanners asks SteamGridDB for the games' banners, by Steam AppID where
// there is one and otherwise by title. It gives up after maxBannerFailures
// failures in a row and returns the last error; games it did not reach are
// absent from the result.
func (s *Service) lookupBanners(ctx context.Context, rows []sqlc.MatchListGamesNeedingBannersRow) (map[int64]bannerResult, error) {
	var steamIDs []string
	for _, r := range rows {
		if r.SteamAppID != "" {
			steamIDs = append(steamIDs, r.SteamAppID)
		}
	}
	var bySteam steamgriddb.SteamBannerResult
	var steamErr error
	if len(steamIDs) > 0 {
		if bySteam, steamErr = s.sgdb.BannersBySteamIDs(ctx, steamIDs); steamErr != nil && ctx.Err() == nil {
			s.log.WarnContext(ctx, "matching: banner lookup by Steam id failed, trying titles", "err", steamErr)
		}
	}
	found := make(map[int64]bannerResult, len(rows))
	inARow := 0
	for _, r := range rows {
		if u := bySteam.Found[r.SteamAppID]; u != "" || bySteam.KnownEmpty[r.SteamAppID] {
			// Without a grid for this very game, a title search could only find
			// the banner of another one.
			found[r.ID] = bannerResult{url: u}
			continue
		}
		u, err := s.sgdb.BannerByTitle(ctx, r.Title, Normalize)
		if ctx.Err() != nil {
			return found, ctx.Err()
		}
		// No match by title settles nothing while the Steam id is unanswered.
		unanswered := r.SteamAppID != "" && u == "" && (steamErr != nil || bySteam.Failed[r.SteamAppID])
		found[r.ID] = bannerResult{url: u, failed: err != nil || unanswered}
		if err == nil {
			inARow = 0
			continue
		}
		if inARow++; inARow == maxBannerFailures {
			return found, fmt.Errorf("matching: banner lookups keep failing: %w", err)
		}
	}
	return found, nil
}

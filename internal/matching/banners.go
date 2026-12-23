// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
)

// SteamGridDB is the part of the SteamGridDB client the matcher uses to enrich
// horizontal game banners (920x430 / 460x215 static grids).
type SteamGridDB interface {
	Configured() bool
	BannersBySteamIDs(ctx context.Context, appIDs []string) (map[string]string, error)
	BannerByTitle(ctx context.Context, title string) (string, error)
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
// have not been checked yet or whose check is older than MetadataMaxAge. It
// returns how many games received a SteamGridDB banner.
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

	var steamIDs []string
	for _, r := range rows {
		if r.SteamAppID != "" {
			steamIDs = append(steamIDs, r.SteamAppID)
		}
	}
	bySteam := map[string]string{}
	if len(steamIDs) > 0 {
		bySteam, err = s.sgdb.BannersBySteamIDs(ctx, steamIDs)
		if err != nil {
			return 0, 0, err
		}
	}

	resolved := make(map[int64]string, len(rows))
	for _, r := range rows {
		if r.SteamAppID != "" {
			if u := bySteam[r.SteamAppID]; u != "" {
				resolved[r.ID] = u
				continue
			}
		}
		u, err := s.sgdb.BannerByTitle(ctx, r.Title)
		if err != nil {
			return 0, 0, err
		}
		if u != "" {
			resolved[r.ID] = u
		}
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
	for _, r := range rows {
		if u := resolved[r.ID]; u != "" {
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
		if err := q.MatchTouchGameBanner(ctx, sqlc.MatchTouchGameBannerParams{
			SgdbCheckedAt: at,
			ID:            r.ID,
		}); err != nil {
			return 0, 0, fmt.Errorf("matching: touch banner: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("matching: banners commit: %w", err)
	}
	s.bannerGeneration++
	return updated, len(rows), nil
}

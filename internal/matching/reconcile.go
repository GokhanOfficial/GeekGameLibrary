// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"context"
	"fmt"
	"strings"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
)

// ReconcileDuplicates merges games that stand for the same title and returns
// how many it removed. Only games without an IGDB id, locked product or
// IGDB-resolved product are removed: each joins the single IGDB game known by
// that title (its own or IGDB's name), and otherwise the oldest of them. When
// several IGDB games share the title (a remake, say) none of them is chosen.
// Re-running changes nothing.
func (s *Service) ReconcileDuplicates(ctx context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	has, err := s.q.MatchHasDuplicateCandidates(ctx)
	if err != nil {
		return 0, fmt.Errorf("matching: check duplicates: %w", err)
	}
	if has == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("matching: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := sqlc.New(tx)

	unclaimed, err := q.MatchListUnclaimedGames(ctx)
	if err != nil {
		return 0, fmt.Errorf("matching: list unclaimed games: %w", err)
	}
	if len(unclaimed) == 0 {
		return 0, nil
	}
	backed, err := q.MatchListIGDBGameTitles(ctx)
	if err != nil {
		return 0, fmt.Errorf("matching: list igdb games: %w", err)
	}
	byTitle := map[string]map[int64]bool{}
	for _, g := range backed {
		for _, key := range []string{g.NormalizedTitle, g.IgdbNormalizedTitle.String} {
			if key == "" {
				continue
			}
			if byTitle[key] == nil {
				byTitle[key] = map[int64]bool{}
			}
			byTitle[key][g.ID] = true
		}
	}

	now := s.now()
	oldest := map[string]int64{}
	removed := 0
	for _, g := range unclaimed {
		key := g.NormalizedTitle
		if strings.HasPrefix(key, "~") {
			continue // symbol-only titles are not comparable
		}
		var target int64
		if ids := byTitle[key]; len(ids) == 1 {
			for id := range ids {
				target = id
			}
		} else if first, ok := oldest[key]; ok {
			target = first
		} else {
			oldest[key] = g.ID
			continue
		}
		if err := absorbGame(ctx, q, g.ID, target, g.CoverUrl, g.HeroUrl, now); err != nil {
			return 0, err
		}
		removed++
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("matching: commit: %w", err)
	}
	if removed > 0 {
		s.bannerGeneration++ // absorbed games may have brought Steam AppIDs
	}
	return removed, nil
}

func (s *Service) reconcileAndLog(ctx context.Context) error {
	n, err := s.ReconcileDuplicates(ctx)
	if n > 0 {
		s.log.InfoContext(ctx, "matching: merged duplicate games", "games", n)
	}
	return err
}

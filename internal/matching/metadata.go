// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/igdb"
)

// RefreshMetadata updates IGDB game metadata and completion estimates for
// matched games. It returns how many games received regular game metadata. When
// only the completion times cannot be fetched, the metadata is stored anyway,
// and the error is returned at the end; the next call asks for the times again.
func (s *Service) RefreshMetadata(ctx context.Context) (int, error) {
	if !s.IGDBEnabled() {
		return 0, nil
	}
	total := 0
	limit := min(s.batch, igdb.GameBatchSize)
	var timesErr error
	for {
		b, err := s.metadataBatch(ctx, limit, timesErr == nil)
		total += b.updated
		if err != nil {
			return total, err
		}
		if b.timesErr != nil {
			timesErr = b.timesErr
		}
		// Without the times, games waiting only for them stay in the queue,
		// behind those that need metadata.
		if b.listed < limit || (timesErr != nil && b.due == 0) {
			return total, timesErr
		}
	}
}

// metadataResult describes one batch: how many games were listed, how many of
// them were due for metadata and how many received it.
type metadataResult struct {
	listed, due, updated int
	timesErr             error
}

func (s *Service) metadataBatch(ctx context.Context, limit int, withTimes bool) (res metadataResult, err error) {
	now := s.now()
	rows, err := func() ([]sqlc.MatchListGamesNeedingMetadataRow, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.q.MatchListGamesNeedingMetadata(ctx, sqlc.MatchListGamesNeedingMetadataParams{
			Cutoff:     sql.NullInt64{Int64: now.Add(-MetadataMaxAge).Unix(), Valid: true},
			BatchLimit: int64(limit),
		})
	}()
	if err != nil {
		return res, fmt.Errorf("matching: list metadata queue: %w", err)
	}
	if len(rows) == 0 {
		return res, nil
	}
	ids := make([]int64, 0, len(rows))
	metadataIDs := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.IgdbID.Int64)
		if r.MetadataDue != 0 {
			metadataIDs = append(metadataIDs, r.IgdbID.Int64)
		}
	}
	slices.Sort(ids)
	slices.Sort(metadataIDs)
	// Fetch both endpoints outside s.mu and before writing the batch.
	var games map[int64]igdb.Game
	if len(metadataIDs) > 0 {
		games, err = s.igdb.Games(ctx, metadataIDs)
		if err != nil {
			return res, err
		}
	}
	var times map[int64]igdb.TimeToBeat
	if withTimes {
		times, res.timesErr = s.igdb.TimeToBeats(ctx, ids)
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		withTimes = res.timesErr == nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("matching: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := sqlc.New(tx)
	updated := 0
	for _, r := range rows {
		if withTimes {
			if err := storeTimeToBeat(ctx, q, r, times, now.Unix()); err != nil {
				return res, fmt.Errorf("matching: update time to beat: %w", err)
			}
		}
		if r.MetadataDue == 0 {
			continue
		}
		g, ok := games[r.IgdbID.Int64]
		if !ok {
			// IGDB no longer lists it: try again after the usual interval
			// instead of on every pass.
			if err := q.MatchTouchGameMetadata(ctx, sqlc.MatchTouchGameMetadataParams{
				MetadataUpdatedAt: sql.NullInt64{Int64: now.Unix(), Valid: true}, ID: r.ID,
			}); err != nil {
				return res, fmt.Errorf("matching: touch game: %w", err)
			}
			continue
		}
		if err := q.MatchApplyIGDBMetadata(ctx, metadataParams(r.ID, g, now.Unix())); err != nil {
			return res, fmt.Errorf("matching: apply metadata: %w", err)
		}
		updated++
	}
	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("matching: commit: %w", err)
	}
	res.listed, res.due, res.updated = len(rows), len(metadataIDs), updated
	return res, nil
}

func storeTimeToBeat(ctx context.Context, q *sqlc.Queries, row sqlc.MatchListGamesNeedingMetadataRow, times map[int64]igdb.TimeToBeat, at int64) error {
	checked := sql.NullInt64{Int64: at, Valid: true}
	if len(times) == 0 {
		return q.MatchTouchTimeToBeat(ctx, sqlc.MatchTouchTimeToBeatParams{ID: row.ID, IgdbID: row.IgdbID, CheckedAt: checked})
	}
	// A game absent from a nonempty result has zero submissions and no times.
	ttb := times[row.IgdbID.Int64]
	return q.MatchApplyTimeToBeat(ctx, sqlc.MatchApplyTimeToBeatParams{
		ID:              row.ID,
		IgdbID:          row.IgdbID,
		CheckedAt:       checked,
		Hastily:         durationOrNull(ttb.Hastily),
		Normally:        durationOrNull(ttb.Normally),
		Completely:      durationOrNull(ttb.Completely),
		SubmissionCount: sql.NullInt64{Int64: max(0, ttb.Count), Valid: true},
	})
}

func durationOrNull(seconds int64) sql.NullInt64 {
	return sql.NullInt64{Int64: seconds, Valid: seconds > 0}
}

func metadataParams(gameID int64, g igdb.Game, at int64) sqlc.MatchApplyIGDBMetadataParams {
	genres := g.Genres
	if genres == nil {
		genres = []string{}
	}
	raw, _ := json.Marshal(genres) // a string slice always marshals
	return sqlc.MatchApplyIGDBMetadataParams{
		Summary:     textOrNull(g.Summary),
		Genres:      string(raw),
		ReleaseDate: textOrNull(g.ReleaseDate()),
		CoverUrl:    textOrNull(g.CoverURL()),
		HeroUrl:     textOrNull(g.HeroURL()),
		At:          sql.NullInt64{Int64: at, Valid: true},
		ID:          gameID,

		IgdbNormalizedTitle: textOrNull(Normalize(g.Name)),
		IgdbRatingCount:     sql.NullInt64{Int64: int64(max(0, g.TotalRatingCount)), Valid: true},
		IgdbCriticCount:     sql.NullInt64{Int64: int64(max(0, g.AggregatedRatingCount)), Valid: true},
		IgdbHypes:           sql.NullInt64{Int64: int64(max(0, g.Hypes)), Valid: true},
		IgdbAgeRatingsCount: sql.NullInt64{Int64: int64(max(0, g.AgeRatingsCount)), Valid: true},
		IgdbSteamAppID:      textOrNull(g.SteamAppID),
	}
}

func textOrNull(s string) sql.NullString {
	if strings.TrimSpace(s) == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

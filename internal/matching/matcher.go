// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
)

// Match sources written to store_products.match_source.
const (
	SourceIGDB   = "igdb"
	SourceTitle  = "title"
	SourceNew    = "new"
	SourceManual = "manual"
)

// batchSize bounds one transaction of MatchUnmatched.
const batchSize = 500

// Result describes what MatchProduct did.
type Result struct {
	GameID int64
	// Source is "title" (attached to an existing game), "new" (a game was
	// created) or "" when the product was left untouched.
	Source string
	// Skipped is true for match-locked products.
	Skipped bool
}

// MatchProduct attaches p to a game. Match-locked products are never
// touched. Otherwise p joins the game with the same normalized title or, when
// there is none, a new game is created from the product. q must run inside a
// transaction when the caller needs find-or-create to be atomic.
func MatchProduct(ctx context.Context, q *sqlc.Queries, p sqlc.StoreProduct) (Result, error) {
	return matchProduct(ctx, q, p, time.Now())
}

func matchProduct(ctx context.Context, q *sqlc.Queries, p sqlc.StoreProduct, now time.Time) (Result, error) {
	if p.MatchLocked != 0 {
		return Result{Skipped: true, GameID: p.GameID.Int64}, nil
	}
	key := titleKey(p.Title)
	cover := nullable(p.CoverUrl)
	hero := nullable(p.HeroUrl)

	gameID, err := q.MatchFindGameByTitle(ctx, key)
	source := SourceTitle
	switch {
	case err == nil:
		if err := fillArtwork(ctx, q, gameID, cover, hero); err != nil {
			return Result{}, err
		}
	case errors.Is(err, sql.ErrNoRows):
		source = SourceNew
		title := strings.TrimSpace(p.Title)
		if title == "" {
			title = "Untitled"
		}
		gameID, err = q.MatchInsertGame(ctx, sqlc.MatchInsertGameParams{
			Title:           title,
			SortTitle:       SortTitle(title),
			NormalizedTitle: key,
			CoverUrl:        cover,
			HeroUrl:         hero,
			CreatedAt:       now.Unix(),
		})
		if err != nil {
			return Result{}, fmt.Errorf("matching: create game: %w", err)
		}
	default:
		return Result{}, fmt.Errorf("matching: find game: %w", err)
	}

	n, err := q.MatchSetProduct(ctx, sqlc.MatchSetProductParams{
		GameID:      sql.NullInt64{Int64: gameID, Valid: true},
		MatchSource: sql.NullString{String: source, Valid: true},
		MatchedAt:   sql.NullInt64{Int64: now.Unix(), Valid: true},
		ID:          p.ID,
	})
	if err != nil {
		return Result{}, fmt.Errorf("matching: attach product: %w", err)
	}
	if n == 0 { // locked between the read and the write
		return Result{Skipped: true}, nil
	}
	return Result{GameID: gameID, Source: source}, nil
}

// titleKey is the comparison key of a title. A title of only symbols has
// nothing comparable: it is kept apart rather than merged with every other
// such product.
func titleKey(title string) string {
	if key := Normalize(title); key != "" {
		return key
	}
	return "~" + strings.ToLower(strings.TrimSpace(title))
}

func nullable(s sql.NullString) sql.NullString {
	if !s.Valid || strings.TrimSpace(s.String) == "" {
		return sql.NullString{}
	}
	return s
}

// MatchUnmatched matches every product that has no game yet and is not
// locked, in batches of one transaction each, and returns how many products
// were matched. Because each batch is a transaction, two products with the
// same title never create two games.
func MatchUnmatched(ctx context.Context, conn *sql.DB, now func() time.Time) (int, error) {
	if now == nil {
		now = time.Now
	}
	total := 0
	for {
		matched, listed, err := matchBatch(ctx, conn, now())
		total += matched
		if err != nil {
			return total, err
		}
		if listed < batchSize {
			return total, nil
		}
	}
}

// matchBatch returns how many products it matched and how many it looked at.
func matchBatch(ctx context.Context, conn *sql.DB, now time.Time) (matched, listed int, err error) {
	pending, err := sqlc.New(conn).MatchListUnmatched(ctx, 1)
	if err != nil || len(pending) == 0 {
		return 0, 0, err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("matching: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := sqlc.New(tx)
	products, err := q.MatchListUnmatched(ctx, batchSize)
	if err != nil {
		return 0, 0, fmt.Errorf("matching: list unmatched: %w", err)
	}
	for _, p := range products {
		res, err := matchProduct(ctx, q, p, now)
		if err != nil {
			return 0, 0, err
		}
		if !res.Skipped {
			matched++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("matching: commit: %w", err)
	}
	return matched, len(products), nil
}

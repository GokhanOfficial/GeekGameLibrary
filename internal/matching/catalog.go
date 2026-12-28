// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/apierr"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/textfold"
)

// Admin catalog limits.
const (
	DefaultSearchLimit = 30
	MaxSearchLimit     = 100
	maxQueryRunes      = 100
	// MaxMergeSources bounds one merge request.
	MaxMergeSources = 50
)

// Admin error codes (docs/api.md).
const (
	CodeMergeInvalid = "merge_invalid"
)

// AdminProduct is a store product as the matching screen shows it.
type AdminProduct struct {
	ID             int64   `json:"id"`
	Store          string  `json:"store"`
	StoreProductID string  `json:"storeProductId"`
	Title          string  `json:"title"`
	MatchSource    *string `json:"matchSource"`
	Locked         bool    `json:"locked"`
}

// AdminGame is a canonical game with its products.
type AdminGame struct {
	ID             int64          `json:"id"`
	Title          string         `json:"title"`
	IGDBID         *int64         `json:"igdbId"`
	MetadataSource string         `json:"metadataSource"`
	CoverURL       *string        `json:"coverUrl"`
	Products       []AdminProduct `json:"products"`
}

func (s *Service) adminGames(ctx context.Context, q *sqlc.Queries, games []sqlc.Game) ([]AdminGame, error) {
	out := make([]AdminGame, 0, len(games))
	if len(games) == 0 {
		return out, nil
	}
	ids := make([]sql.NullInt64, len(games))
	for i, g := range games {
		ids[i] = sql.NullInt64{Int64: g.ID, Valid: true}
	}
	products, err := q.AdminProductsOfGames(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("matching: list products: %w", err)
	}
	byGame := map[int64][]AdminProduct{}
	for _, p := range products {
		ap := AdminProduct{ID: p.ID, Store: p.Store, StoreProductID: p.StoreProductID, Title: p.Title, Locked: p.MatchLocked != 0}
		if p.MatchSource.Valid {
			v := p.MatchSource.String
			ap.MatchSource = &v
		}
		byGame[p.GameID.Int64] = append(byGame[p.GameID.Int64], ap)
	}
	for _, g := range games {
		ag := AdminGame{ID: g.ID, Title: g.Title, MetadataSource: g.MetadataSource, Products: byGame[g.ID]}
		if ag.Products == nil {
			ag.Products = []AdminProduct{}
		}
		if g.IgdbID.Valid {
			v := g.IgdbID.Int64
			ag.IGDBID = &v
		}
		if g.CoverUrl.Valid && s.signer != nil {
			ag.CoverURL = s.signer.OptionalURL(g.CoverUrl.String)
		}
		out = append(out, ag)
	}
	return out, nil
}

// SearchGames lists canonical games whose title, or whose products' titles,
// contain q, ignoring case and accents like the library search; a numeric q
// also matches a game id. An empty q lists games alphabetically.
func (s *Service) SearchGames(ctx context.Context, q string, limit int) ([]AdminGame, error) {
	q = strings.TrimSpace(q)
	if r := []rune(q); len(r) > maxQueryRunes {
		q = string(r[:maxQueryRunes])
	}
	if limit <= 0 {
		limit = DefaultSearchLimit
	}
	limit = min(limit, MaxSearchLimit)
	index, err := s.q.AdminSearchIndex(ctx)
	if err != nil {
		return nil, fmt.Errorf("matching: search games: %w", err)
	}
	needle := textfold.Fold(q)
	ids := make([]int64, 0, limit)
	for _, g := range index {
		if len(ids) == limit {
			break
		}
		if strings.Contains(textfold.Fold(g.Title), needle) || strings.Contains(textfold.Fold(g.ProductTitles), needle) ||
			strconv.FormatInt(g.ID, 10) == q {
			ids = append(ids, g.ID)
		}
	}
	if len(ids) == 0 {
		return []AdminGame{}, nil
	}
	games, err := s.q.AdminGamesByID(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("matching: search games: %w", err)
	}
	slices.SortFunc(games, func(a, b sqlc.Game) int {
		return cmp.Compare(slices.Index(ids, a.ID), slices.Index(ids, b.ID))
	})
	return s.adminGames(ctx, s.q, games)
}

// Merge moves every product of the source games into the target game, locks
// them (match source "manual"), moves the sources' hidden-game rows to the
// target and deletes the emptied sources. The target keeps its metadata; when
// it has no IGDB id yet it adopts the first source's.
func (s *Service) Merge(ctx context.Context, targetID int64, sourceIDs []int64) (AdminGame, error) {
	seen := map[int64]bool{}
	sources := make([]int64, 0, len(sourceIDs))
	for _, id := range sourceIDs {
		if id < 1 {
			return AdminGame{}, apierr.Invalid(CodeMergeInvalid, "Choose at least one game to merge into the target.")
		}
		if id == targetID {
			return AdminGame{}, apierr.Invalid(CodeMergeInvalid, "A game cannot be merged into itself.")
		}
		if !seen[id] {
			seen[id] = true
			sources = append(sources, id)
		}
	}
	if targetID < 1 || len(sources) == 0 || len(sources) > MaxMergeSources {
		return AdminGame{}, apierr.Invalid(CodeMergeInvalid, "Choose between 1 and 50 games to merge into the target.")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.bannerGeneration++
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AdminGame{}, fmt.Errorf("matching: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := sqlc.New(tx)

	target, err := q.MatchGetGame(ctx, targetID)
	if errors.Is(err, sql.ErrNoRows) {
		return AdminGame{}, apierr.ErrNotFound()
	}
	if err != nil {
		return AdminGame{}, fmt.Errorf("matching: load target: %w", err)
	}
	now := s.now().Unix()
	adopt := target.IgdbID
	for _, id := range sources {
		src, err := q.MatchGetGame(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return AdminGame{}, apierr.ErrNotFound()
		}
		if err != nil {
			return AdminGame{}, fmt.Errorf("matching: load source: %w", err)
		}
		if _, err := q.AdminMoveProducts(ctx, sqlc.AdminMoveProductsParams{
			GameID: sql.NullInt64{Int64: targetID, Valid: true}, MatchedAt: sql.NullInt64{Int64: now, Valid: true},
			GameID_2: sql.NullInt64{Int64: id, Valid: true},
		}); err != nil {
			return AdminGame{}, fmt.Errorf("matching: move products: %w", err)
		}
		if err := q.MatchCopyHidden(ctx, sqlc.MatchCopyHiddenParams{TargetID: targetID, SourceID: id}); err != nil {
			return AdminGame{}, fmt.Errorf("matching: move hidden rows: %w", err)
		}
		if err := q.MatchDeleteGame(ctx, id); err != nil {
			return AdminGame{}, fmt.Errorf("matching: delete source: %w", err)
		}
		if !adopt.Valid && src.IgdbID.Valid {
			adopt = src.IgdbID
		}
	}
	if !target.IgdbID.Valid && adopt.Valid {
		if _, err := q.MatchSetGameIGDB(ctx, sqlc.MatchSetGameIGDBParams{IgdbID: adopt, ID: targetID}); err != nil {
			return AdminGame{}, fmt.Errorf("matching: adopt igdb id: %w", err)
		}
	}
	games, err := s.refetch(ctx, q, targetID)
	if err != nil {
		return AdminGame{}, err
	}
	if err := tx.Commit(); err != nil {
		return AdminGame{}, fmt.Errorf("matching: commit: %w", err)
	}
	if adopt.Valid && !target.IgdbID.Valid {
		s.Nudge()
	}
	return games[0], nil
}

func (s *Service) refetch(ctx context.Context, q *sqlc.Queries, ids ...int64) ([]AdminGame, error) {
	rows, err := q.AdminGamesByID(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("matching: reload games: %w", err)
	}
	out, err := s.adminGames(ctx, q, rows)
	if err != nil {
		return nil, err
	}
	if len(out) != len(ids) {
		return nil, fmt.Errorf("matching: reload games: %w", sql.ErrNoRows)
	}
	return out, nil
}

// SplitResult is the outcome of Split.
type SplitResult struct {
	// Game is the game the product is in now (new unless it was alone).
	Game AdminGame `json:"game"`
	// Previous is the game it left; nil when the product was alone or had no
	// game.
	Previous *AdminGame `json:"previous"`
}

// Split moves one product into a new canonical game that carries the
// product's title and artwork, and locks it (match source "manual"). A product
// that is already alone in its game stays where it is and is only locked.
func (s *Service) Split(ctx context.Context, productID int64) (SplitResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bannerGeneration++
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SplitResult{}, fmt.Errorf("matching: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := sqlc.New(tx)

	p, err := q.MatchGetProduct(ctx, productID)
	if errors.Is(err, sql.ErrNoRows) {
		return SplitResult{}, apierr.ErrNotFound()
	}
	if err != nil {
		return SplitResult{}, fmt.Errorf("matching: load product: %w", err)
	}
	now := sql.NullInt64{Int64: s.now().Unix(), Valid: true}

	var res SplitResult
	if p.GameID.Valid {
		n, err := q.MatchGameProductCount(ctx, p.GameID)
		if err != nil {
			return SplitResult{}, fmt.Errorf("matching: count products: %w", err)
		}
		if n <= 1 {
			if err := q.AdminLockProduct(ctx, sqlc.AdminLockProductParams{GameID: p.GameID, MatchedAt: now, ID: p.ID}); err != nil {
				return SplitResult{}, fmt.Errorf("matching: lock product: %w", err)
			}
			games, err := s.refetch(ctx, q, p.GameID.Int64)
			if err != nil {
				return SplitResult{}, err
			}
			if err := tx.Commit(); err != nil {
				return SplitResult{}, fmt.Errorf("matching: commit: %w", err)
			}
			res.Game = games[0]
			return res, nil
		}
	}

	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = "Untitled"
	}
	gameID, err := q.AdminInsertGame(ctx, sqlc.AdminInsertGameParams{
		Title: title, SortTitle: SortTitle(title), NormalizedTitle: titleKey(title),
		CoverUrl: nullable(p.CoverUrl), HeroUrl: nullable(p.HeroUrl), CreatedAt: s.now().Unix(),
	})
	if err != nil {
		return SplitResult{}, fmt.Errorf("matching: create game: %w", err)
	}
	if err := q.AdminLockProduct(ctx, sqlc.AdminLockProductParams{
		GameID: sql.NullInt64{Int64: gameID, Valid: true}, MatchedAt: now, ID: p.ID,
	}); err != nil {
		return SplitResult{}, fmt.Errorf("matching: move product: %w", err)
	}
	if p.GameID.Valid {
		if err := copyOwnersHidden(ctx, q, p, gameID); err != nil {
			return SplitResult{}, err
		}
	}
	ids := []int64{gameID}
	if p.GameID.Valid {
		ids = append(ids, p.GameID.Int64)
	}
	games, err := s.refetch(ctx, q, ids...)
	if err != nil {
		return SplitResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SplitResult{}, fmt.Errorf("matching: commit: %w", err)
	}
	for i := range games {
		if games[i].ID == gameID {
			res.Game = games[i]
		} else {
			prev := games[i]
			res.Previous = &prev
		}
	}
	return res, nil
}

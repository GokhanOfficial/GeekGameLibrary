// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/library"
)

type Response struct {
	Configured bool   `json:"configured"`
	UpdatedAt  *int64 `json:"updatedAt"`
	// Refreshing means a newer Epic snapshot is on its way: ask again shortly.
	Refreshing   bool           `json:"refreshing"`
	UnownedCount int            `json:"unownedCount"`
	Giveaways    []Giveaway     `json:"giveaways"`
	Sources      []SourceStatus `json:"sources"`
}

type SourceStatus struct {
	ID        string `json:"id"`
	Enabled   bool   `json:"enabled"`
	UpdatedAt *int64 `json:"updatedAt"`
	OK        bool   `json:"ok"`
	// NextSwitchAt is when the next offer is due. It is in the past while the
	// server still waits for that offer.
	NextSwitchAt *int64 `json:"nextSwitchAt"`
}

type Giveaway struct {
	Source      string  `json:"source"`
	RedeemStore *string `json:"redeemStore"`
	Requires    *string `json:"requires"`
	ID          int64   `json:"id"`
	Title       string  `json:"title"`
	Shop        *Shop   `json:"shop"`
	URL         string  `json:"url"`
	DetailsURL  string  `json:"detailsUrl"`
	Mature      bool    `json:"mature"`
	PublishedAt int64   `json:"publishedAt"`
	ExpiresAt   *int64  `json:"expiresAt"`
	Note        *string `json:"note"`
	Games       []Game  `json:"games"`
}

type Shop struct {
	ID    *int64  `json:"id"`
	Name  string  `json:"name"`
	Store *string `json:"store"`
}

type Game struct {
	ITADID    *string                `json:"itadId"`
	Title     string                 `json:"title"`
	Type      *string                `json:"type"`
	DRMFree   bool                   `json:"drmFree"`
	Boxart    *string                `json:"boxart"`
	Banner    *string                `json:"banner"`
	GameID    *int64                 `json:"gameId"`
	OwnedByMe bool                   `json:"ownedByMe"`
	Owners    []library.VisibleOwner `json:"owners"`
}

func (s *Service) List(ctx context.Context, userID int64, scope library.Scope, mature bool) (Response, error) {
	out := Response{Configured: s.Configured(), Giveaways: []Giveaway{}}
	// Look before reading the rows: a refresh that finishes in between has
	// newer rows than this response.
	out.Refreshing = s.sourceEnabled(sourceEpic) && s.workers[sourceEpic].active()
	rows, games, err := s.snapshot(ctx, mature, &out)
	if err != nil {
		return out, err
	}
	if s.refreshOnRead(out.Sources) {
		out.Refreshing = true
	}
	rows, games, err = deduplicate(rows, games)
	if err != nil {
		return out, err
	}
	if err := s.resolveMissingGames(ctx, rows, games); err != nil {
		return out, err
	}
	gameIDs := make(map[int64]struct{})
	for _, game := range games {
		if game.GameID.Valid {
			gameIDs[game.GameID.Int64] = struct{}{}
		}
	}
	owned, err := s.library.OwnershipByGame(ctx, userID, scope, gameIDs)
	if err != nil {
		return out, err
	}
	grouped := make(map[int64][]Game)
	unowned := make(map[int64]bool)
	for _, game := range games {
		ownership := owned[game.GameID.Int64]
		owners := ownership.Owners
		if owners == nil {
			owners = []library.VisibleOwner{}
		}
		grouped[game.GiveawayID] = append(grouped[game.GiveawayID], Game{
			ITADID: stringPtr(game.ItadGameID), Title: game.Title, Type: stringPtr(game.GameType), DRMFree: game.DrmFree != 0,
			Boxart: s.signer.OptionalURL(game.BoxartUrl), Banner: s.signer.OptionalURL(game.BannerUrl),
			GameID: intPtr(game.GameID), OwnedByMe: ownership.OwnedByMe, Owners: owners,
		})
		if !ownership.OwnedByMe {
			unowned[game.GiveawayID] = true
		}
	}
	for _, row := range rows {
		g := Giveaway{ID: row.ID, Source: row.Source, RedeemStore: stringPtr(row.RedeemStore), Requires: stringPtr(row.Requires), Title: row.Title, URL: row.Url, DetailsURL: row.DetailsUrl, Mature: row.IsMature != 0,
			PublishedAt: row.PublishedAt, ExpiresAt: intPtr(row.ExpiresAt), Games: grouped[row.ID]}
		if g.Games == nil {
			g.Games = []Game{}
		}
		if row.ShopID.Valid || row.ShopName != "" {
			g.Shop = &Shop{ID: intPtr(row.ShopID), Name: row.ShopName, Store: stringPtr(row.ShopStore)}
		}
		g.Note = stringPtr(row.Note)
		out.Giveaways = append(out.Giveaways, g)
	}
	out.UnownedCount = len(unowned)
	return out, nil
}

// refreshOnRead queues an Epic refresh when the snapshot a reader gets is old or
// lacks an offer that is due. It never waits for Epic.
func (s *Service) refreshOnRead(sources []SourceStatus) bool {
	i := slices.IndexFunc(sources, func(status SourceStatus) bool { return status.ID == sourceEpic && status.Enabled })
	if i < 0 {
		return false
	}
	now, epic := s.now(), sources[i]
	fresh := epic.UpdatedAt != nil && now.Sub(time.Unix(*epic.UpdatedAt, 0)) < epicStaleAfter
	if fresh && (epic.NextSwitchAt == nil || *epic.NextSwitchAt > now.Unix()) {
		return false
	}
	return s.workers[sourceEpic].request(now, false)
}

func (s *Service) snapshot(ctx context.Context, mature bool, out *Response) ([]sqlc.Giveaway, []sqlc.GiveawayGame, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	q := s.q.WithTx(tx)
	states, err := q.GiveawaySourceSync(ctx)
	if err != nil {
		return nil, nil, err
	}
	bySource := make(map[string]sqlc.GiveawaySync, len(states))
	for _, state := range states {
		bySource[state.Source] = state
	}

	now := s.now()
	for _, name := range sourceOrder {
		state := bySource[name]
		status := SourceStatus{ID: name, Enabled: s.sourceEnabled(name), UpdatedAt: intPtr(state.UpdatedAt)}
		if at := state.NextSwitchAt; status.Enabled && at.Valid {
			if due := time.Unix(at.Int64, 0); due.After(now) || waiting(due, now) {
				status.NextSwitchAt = &at.Int64
			}
		}
		status.OK = status.Enabled && status.UpdatedAt != nil && !state.LastError.Valid
		out.Sources = append(out.Sources, status)
		if out.Configured && status.UpdatedAt != nil && (out.UpdatedAt == nil || *status.UpdatedAt > *out.UpdatedAt) {
			out.UpdatedAt = status.UpdatedAt
		}
	}
	if !out.Configured {
		return nil, nil, nil
	}
	rows, err := q.GiveawayList(ctx, sqlc.GiveawayListParams{
		Now: now.Unix(), IncludeMature: flag(mature),
	})
	if err != nil {
		return nil, nil, err
	}
	rows = slices.DeleteFunc(rows, func(row sqlc.Giveaway) bool { return !s.sourceEnabled(row.Source) })
	if len(rows) == 0 {
		return rows, nil, nil
	}
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	games, err := q.GiveawayListGames(ctx, ids)
	return rows, games, err
}

// resolveMissingGames resolves stored giveaway games that had no local match
// when the snapshot was written (for example after a user claims a giveaway and
// syncs their library before the next giveaway refresh).
func (s *Service) resolveMissingGames(ctx context.Context, rows []sqlc.Giveaway, games []sqlc.GiveawayGame) error {
	var lookups []lookup
	byID := make(map[int64]sqlc.Giveaway, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	for i := range games {
		if games[i].GameID.Valid {
			continue
		}
		row, ok := byID[games[i].GiveawayID]
		if !ok {
			continue
		}
		var ids productIDs
		if raw := games[i].StoreIds; raw != "" {
			if err := json.Unmarshal([]byte(raw), &ids); err != nil {
				return err
			}
		}
		lookups = append(lookups, newLookup(row.Source, row.RedeemStore.String, games[i].Title, ids, &games[i].GameID))
	}
	return resolveBatch(ctx, s.q, lookups)
}

func intPtr(n sql.NullInt64) *int64 {
	if n.Valid {
		return &n.Int64
	}
	return nil
}

func stringPtr(s sql.NullString) *string {
	if s.Valid {
		return &s.String
	}
	return nil
}

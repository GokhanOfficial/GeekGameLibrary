// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"strconv"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/itad"
)

type itadSource struct {
	client *itad.Client
	db     *sql.DB
	q      *sqlc.Queries
	log    *slog.Logger
	now    func() time.Time
}

func (s *itadSource) Name() string  { return sourceITAD }
func (s *itadSource) Enabled() bool { return s.client.Configured() }

func (s *itadSource) Fetch(ctx context.Context) (Snapshot, error) {
	rows, err := s.client.Giveaways(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	valid := rows[:0]
	for _, row := range rows {
		if row.ID > 0 && row.Title != "" && !row.Publish.IsZero() && httpsURL(row.URL) != nil && httpsURL(row.Details) != nil {
			valid = append(valid, row)
		}
	}
	if len(valid) == 0 {
		return Snapshot{}, nil
	}
	now := s.now()
	ids, newLookups, err := s.lookupProducts(ctx, valid, now)
	if err != nil {
		return Snapshot{}, err
	}
	if err := s.storeLookups(ctx, newLookups, now); err != nil {
		return Snapshot{}, err
	}
	items := make([]Item, 0, len(valid))
	for _, row := range valid {
		item := Item{ExternalID: strconv.FormatInt(row.ID, 10), Title: row.Title, URL: row.URL, DetailsURL: row.Details,
			Mature: row.IsMature, Published: row.Publish, Expires: row.Expiry, Note: row.Note}
		if row.Shop != nil {
			item.ShopID, item.ShopName = &row.Shop.ID, row.Shop.Name
			item.ShopStore = shopStore(row.Shop.ID, row.Shop.Name)
			item.RedeemStore = item.ShopStore
		}
		for _, game := range row.Games {
			item.Games = append(item.Games, ItemGame{ITADID: game.ID, Title: game.Title, Type: game.Type, DRMFree: game.DRMFree,
				Boxart: itadArtwork(game.Assets.Boxart), IDs: ids[game.ID],
				Banner: itadArtwork(game.Assets.Banner600, game.Assets.Banner400, game.Assets.Banner300, game.Assets.Banner145)})
		}
		items = append(items, item)
	}
	return Snapshot{Items: items}, nil
}

func (s *itadSource) storeLookups(ctx context.Context, lookups map[string]productIDs, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	q := s.q.WithTx(tx)
	for id, products := range lookups {
		raw, err := json.Marshal(products)
		if err != nil {
			return err
		}
		if err := q.ITADSetLookup(ctx, sqlc.ITADSetLookupParams{ItadID: id, ShopIds: string(raw), CheckedAt: now.Unix()}); err != nil {
			return err
		}
	}
	if err := q.ITADPurgeLookups(ctx, now.Add(-retention).Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func itadArtwork(urls ...string) string {
	for _, raw := range urls {
		if allowedURL(raw, "assets.isthereanydeal.com") {
			return raw
		}
	}
	return ""
}

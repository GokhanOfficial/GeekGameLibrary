// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/itad"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/matching"
)

const lookupAge = 72 * time.Hour

var shops = [...]struct {
	id    int64
	store string
}{{61, "steam"}, {35, "gog"}, {16, "epic"}}

type productIDs map[string][]string

func normalizeProductID(store, raw string) string {
	switch store {
	case "steam", "gog":
		if store == "steam" {
			raw = strings.TrimPrefix(raw, "app/")
		}
		if n, err := strconv.ParseUint(raw, 10, 64); err == nil && n > 0 {
			return strconv.FormatUint(n, 10)
		}
	case "epic":
		// The connector stores namespace:catalogItemID. Slugs and offer
		// IDs cannot be converted to this tuple.
		namespace, item, ok := strings.Cut(raw, ":")
		if ok && namespace != "" && item != "" && !strings.ContainsAny(namespace+item, "/\\: \t\r\n") {
			return raw
		}
	}
	return ""
}

// lookupProducts reads cached identifiers and batches stale or missing IDs.
// Failed batches keep their last known identifiers and can retry next time.
func (s *itadSource) lookupProducts(ctx context.Context, rows []itad.Giveaway, now time.Time) (map[string]productIDs, map[string]productIDs, error) {
	out := map[string]productIDs{}
	var pending []string
	cutoff := now.Add(-lookupAge).Unix()
	for _, row := range rows {
		for _, game := range row.Games {
			if _, seen := out[game.ID]; seen {
				continue
			}
			var ids productIDs
			cached, err := s.q.ITADGetLookup(ctx, game.ID)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				pending = append(pending, game.ID)
			case err != nil:
				return nil, nil, err
			default:
				if err := json.Unmarshal([]byte(cached.ShopIds), &ids); err != nil {
					return nil, nil, err
				}
				if cached.CheckedAt <= cutoff {
					pending = append(pending, game.ID)
				}
			}
			out[game.ID] = ids
		}
	}
	newLookups := map[string]productIDs{}
	for batch := range slices.Chunk(pending, 50) {
		found := make(map[string]productIDs, len(batch))
		for _, shop := range shops {
			data, err := s.client.Lookup(ctx, shop.id, batch)
			if err != nil {
				if ctx.Err() != nil {
					return nil, nil, ctx.Err()
				}
				s.log.WarnContext(ctx, "giveaways: shop ID lookup failed", "shop", shop.id, "err", err)
				return out, newLookups, nil
			}
			for _, id := range batch {
				for _, raw := range data[id] {
					if normalized := normalizeProductID(shop.store, raw); normalized != "" {
						if found[id] == nil {
							found[id] = productIDs{}
						}
						found[id][shop.store] = append(found[id][shop.store], normalized)
					}
				}
			}
		}
		for _, id := range batch {
			out[id] = found[id]
			newLookups[id] = found[id]
		}
	}
	return out, newLookups, nil
}

// A lookup has the same precedence at refresh time and when a newly
// synced game first becomes available between refreshes.
type lookup struct {
	source, store, title string
	products             [][2]string
	result               *sql.NullInt64
}

func newLookup(source, store, title string, ids productIDs, result *sql.NullInt64) lookup {
	l := lookup{source: source, store: store, title: matching.Normalize(title), result: result}
	switch source {
	case sourceEpic:
		l.store = sourceEpic
	case sourceITAD:
		l.store = ""
	case sourceLuna:
		return l
	default:
		return lookup{result: result}
	}
	for _, shop := range shops {
		if source == sourceEpic && shop.store != sourceEpic {
			continue
		}
		for _, id := range ids[shop.store] {
			l.products = append(l.products, [2]string{shop.store, id})
		}
	}
	return l
}

// Multiple products and aliases may point at one game. Conflicting matches
// are deliberately unresolved and must not fall through to a weaker rule.
type candidate struct {
	game      sql.NullInt64
	ambiguous bool
}

func (c *candidate) add(id int64) {
	if c.game.Valid && c.game.Int64 != id {
		c.ambiguous = true
	}
	c.game = sql.NullInt64{Int64: id, Valid: true}
}

func resolveBatch(ctx context.Context, q *sqlc.Queries, lookups []lookup) error {
	var pairs [][2]string
	for _, l := range lookups {
		pairs = append(pairs, l.products...)
	}
	products := map[[2]string]int64{}
	if len(pairs) > 0 {
		data, err := json.Marshal(pairs)
		if err != nil {
			return err
		}
		rows, err := q.GiveawayGamesByProducts(ctx, string(data))
		if err != nil {
			return err
		}
		for _, r := range rows {
			products[[2]string{r.Store, r.StoreProductID}] = r.GameID.Int64
		}
	}
	var pending []lookup
	var titles []string
	for _, l := range lookups {
		var c candidate
		for _, pair := range l.products {
			if id, ok := products[pair]; ok {
				c.add(id)
			}
		}
		if c.game.Valid {
			if !c.ambiguous {
				*l.result = c.game
			}
			continue
		}
		if l.title == "" || (l.source == sourceLuna && l.store == "") {
			continue
		}
		titles = append(titles, l.title)
		pending = append(pending, l)
	}
	type titleKey struct{ title, store string }
	matches := map[titleKey]candidate{}
	for batch := range slices.Chunk(titles, 4000) {
		aliases := make([]sql.NullString, len(batch))
		for i, title := range batch {
			aliases[i] = sql.NullString{String: title, Valid: true}
		}
		rows, err := q.GiveawayGamesByTitles(ctx, sqlc.GiveawayGamesByTitlesParams{Titles: batch, Aliases: aliases})
		if err != nil {
			return err
		}
		for _, r := range rows {
			for _, title := range []string{r.NormalizedTitle, r.IgdbNormalizedTitle.String} {
				if title == "" {
					continue
				}
				for _, store := range []string{"", r.Store} {
					key := titleKey{title, store}
					c := matches[key]
					c.add(r.ID)
					matches[key] = c
				}
			}
		}
	}
	for _, l := range pending {
		c := matches[titleKey{l.title, l.store}]
		// Epic edition promotions can use placeholder catalog IDs. Prefer
		// exact store titles before accepting a unique cross-store match.
		if !c.game.Valid && l.source == sourceEpic {
			c = matches[titleKey{l.title, ""}]
		}
		if !c.ambiguous {
			*l.result = c.game
		}
	}
	return nil
}

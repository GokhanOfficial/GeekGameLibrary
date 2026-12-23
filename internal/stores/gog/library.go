// SPDX-License-Identifier: AGPL-3.0-or-later

// Library flow adapted from Heroic Games Launcher (GPL-3.0),
// https://github.com/Heroic-Games-Launcher/HeroicGamesLauncher, file
// src/backend/storeManagers/gog/library.ts at commit
// 2da1f0db2ac66ce8664112e5a57ed571c0987bdc: owned releases come from
// galaxy-library.gog.com/users/<id>/releases (Bearer, page_token paging),
// filtered to platform_id "gog".

package gog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/safe"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

const (
	productsBatch = 50
	maxPages      = 1000
	productLocale = "en-US"
	// gameType is the products API type kept in the library. DLC, packs and
	// movies are not games.
	gameType = "game"
)

type release struct {
	PlatformID string `json:"platform_id"`
	ExternalID string `json:"external_id"`
}

type releasesPage struct {
	Items         []release `json:"items"`
	NextPageToken string    `json:"next_page_token"`
}

type product struct {
	ID       json.Number `json:"id"`
	Title    string      `json:"title"`
	Slug     string      `json:"slug"`
	GameType string      `json:"game_type"`
	Links    struct {
		ProductCard string `json:"product_card"`
	} `json:"links"`
	ReleaseDate string `json:"release_date"`
	Compat      struct {
		Windows bool `json:"windows"`
		OSX     bool `json:"osx"`
		Linux   bool `json:"linux"`
	} `json:"content_system_compatibility"`
	Images struct {
		Background string `json:"background"`
	} `json:"images"`
}

// FetchLibrary implements stores.Connector.
//
// GOG rotates refresh tokens, so when the credentials were refreshed the
// result carries them even if a later step fails: the old refresh token is
// already dead and the caller must persist the new one regardless of err.
func (c *Connector) FetchLibrary(ctx context.Context, acct stores.AccountRef, blob []byte) (out stores.LibraryResult, err error) {
	cr, err := parseCredentials(blob)
	if err != nil {
		return stores.LibraryResult{}, err
	}
	userID := strings.TrimSpace(acct.ExternalID)
	if userID == "" {
		return stores.LibraryResult{}, fmt.Errorf("account has no GOG user id: %w", stores.ErrInvalidInput)
	}

	var rotated *credentials
	rotate := func() error {
		next, err := c.refresh(ctx, cr)
		if err != nil {
			return err
		}
		cr, rotated = next, &next
		return nil
	}
	// withCreds attaches rotated credentials to a result.
	withCreds := func(res stores.LibraryResult) (stores.LibraryResult, error) {
		if rotated == nil {
			return res, nil
		}
		b, err := rotated.marshal()
		if err != nil {
			return res, upstreamf("fetch GOG library", "cannot encode credentials")
		}
		res.Credentials = b
		return res, nil
	}
	fail := func(err error) (stores.LibraryResult, error) {
		res, _ := withCreds(stores.LibraryResult{})
		return res, err
	}
	// Losing the rotated credentials to a panic would disconnect the account.
	defer func() {
		if v := recover(); v != nil {
			out, err = fail(safe.Panicked(v))
		}
	}()

	if cr.AccessToken == "" || !c.now().Add(refreshWindow).Before(cr.ExpiresAt) {
		if err := rotate(); err != nil {
			return stores.LibraryResult{}, err
		}
	}

	ids, err := c.listOwnedIDs(ctx, userID, cr.AccessToken)
	if errors.Is(err, errUnauthorized) && rotated == nil {
		// The access token was revoked early; one refresh may fix it.
		if err = rotate(); err == nil {
			ids, err = c.listOwnedIDs(ctx, userID, cr.AccessToken)
		}
	}
	if errors.Is(err, errUnauthorized) {
		return fail(fmt.Errorf("GOG access token rejected: %w", stores.ErrNeedsReauth))
	}
	if err != nil {
		return fail(err)
	}

	products, err := c.fetchProducts(ctx, ids)
	if err != nil {
		return fail(err)
	}

	items := make([]stores.OwnedItem, 0, len(ids))
	for _, id := range ids {
		p, ok := products[id]
		if !ok || p.GameType != gameType {
			continue
		}
		item := buildItem(id, p)
		if art := acct.KnownArtwork[id]; art.CoverURL != "" && art.HeroURL != "" {
			item.CoverURL, item.HeroURL = art.CoverURL, art.HeroURL
		}
		items = append(items, item)
	}
	c.enrichArtwork(ctx, items)
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	return withCreds(stores.LibraryResult{Items: items})
}

// listOwnedIDs returns the distinct GOG release ids of the account, in
// library order. Any failing page fails the whole call.
func (c *Connector) listOwnedIDs(ctx context.Context, userID, accessToken string) ([]string, error) {
	const op = "list GOG library"
	var ids []string
	seen := map[string]bool{}
	token := ""
	seenTokens := map[string]bool{}
	for page := 0; page < maxPages; page++ {
		u := c.libraryBase + "/users/" + url.PathEscape(userID) + "/releases"
		if token != "" {
			u += "?" + url.Values{"page_token": {token}}.Encode()
		}
		var p releasesPage
		if err := c.getJSON(ctx, op, u, accessToken, maxLargeBody, &p); err != nil {
			if errors.Is(err, errNotFound) {
				return nil, upstreamf(op, "library not found")
			}
			return nil, err
		}
		for _, r := range p.Items {
			if r.PlatformID != "gog" || !isDigits(r.ExternalID) || seen[r.ExternalID] {
				continue
			}
			seen[r.ExternalID] = true
			ids = append(ids, r.ExternalID)
		}
		if p.NextPageToken == "" {
			return ids, nil
		}
		if seenTokens[p.NextPageToken] {
			return nil, upstreamf(op, "pagination loop")
		}
		seenTokens[p.NextPageToken] = true
		token = p.NextPageToken
	}
	return nil, upstreamf(op, "too many pages")
}

// fetchProducts loads titles and slugs in batches of 50 ids. Ids the API
// does not know (movies, removed products) are simply absent from the map.
// A failing batch fails the call.
func (c *Connector) fetchProducts(ctx context.Context, ids []string) (map[string]product, error) {
	const op = "fetch GOG products"
	out := make(map[string]product, len(ids))
	group, fetchCtx := errgroup.WithContext(ctx)
	batches := make([][]product, (len(ids)+productsBatch-1)/productsBatch)
	workers := min(4, len(batches))
	for worker := range workers {
		fetch := func() error {
			for i := worker; i < len(batches); i += workers {
				if err := fetchCtx.Err(); err != nil {
					return err
				}
				start := i * productsBatch
				end := min(start+productsBatch, len(ids))
				q := url.Values{
					"ids":    {strings.Join(ids[start:end], ",")},
					"locale": {productLocale},
				}
				var batch []product
				if err := c.getJSON(fetchCtx, op, c.apiBase+"/products?"+q.Encode(), "", maxLargeBody, &batch); err != nil {
					if errors.Is(err, errUnauthorized) || errors.Is(err, errNotFound) {
						return upstreamf(op, "unexpected status")
					}
					return err
				}
				batches[i] = batch
			}
			return nil
		}
		group.Go(func() error { return safe.Call(fetch) })
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	for _, batch := range batches {
		for _, p := range batch {
			out[p.ID.String()] = p
		}
	}
	return out, nil
}

// buildItem maps a product to an OwnedItem without artwork beyond the hero
// fallback.
func buildItem(id string, p product) stores.OwnedItem {
	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = "GOG #" + id
	}
	storeURL := normalizeImageURL(p.Links.ProductCard)
	if storeURL == "" && p.Slug != "" {
		storeURL = "https://www.gog.com/game/" + url.PathEscape(p.Slug)
	}
	raw, _ := json.Marshal(struct {
		ID          string `json:"id"`
		Slug        string `json:"slug,omitempty"`
		GameType    string `json:"game_type"`
		ReleaseDate string `json:"release_date,omitempty"`
		Windows     bool   `json:"windows"`
		OSX         bool   `json:"osx"`
		Linux       bool   `json:"linux"`
	}{id, p.Slug, p.GameType, p.ReleaseDate, p.Compat.Windows, p.Compat.OSX, p.Compat.Linux})
	return stores.OwnedItem{
		ProductID:   id,
		Title:       title,
		HeroURL:     normalizeImageURL(p.Images.Background),
		LaunchRef:   "goggalaxy://openGameView/" + id,
		StoreURL:    storeURL,
		ExternalIDs: map[string]string{"gog": id},
		Raw:         raw,
	}
}

func isDigits(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

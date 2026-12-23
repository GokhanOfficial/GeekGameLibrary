// SPDX-License-Identifier: AGPL-3.0-or-later

// Library flow adapted from nile (GPL-3.0), https://github.com/imLinguin/nile,
// file nile/api/library.py (Library.sync, _get_sync_request_data) at commit
// 5647d1532551895afc3c1ed85892e80d97abac70: GetEntitlements on the
// distribution service, paged by nextToken, deduplicated by product id.
// Always a full sync (syncPoint null), since the caller needs a complete
// snapshot.

package amazon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

const (
	maxPages = 1000
	// inGameContentLine marks Prime Gaming in-game loot, not games
	// (Playnite skips it).
	inGameContentLine = "Twitch:FuelEntitlement"
)

type entitlement struct {
	Product struct {
		ID            string `json:"id"`
		Title         string `json:"title"`
		ASIN          string `json:"asin"`
		ProductLine   string `json:"productLine"`
		ProductDetail struct {
			IconURL string `json:"iconUrl"`
			Details struct {
				BackgroundURL1 string `json:"backgroundUrl1"`
				BackgroundURL2 string `json:"backgroundUrl2"`
			} `json:"details"`
		} `json:"productDetail"`
	} `json:"product"`
}

type entitlementsPage struct {
	Entitlements []entitlement `json:"entitlements"`
	NextToken    string        `json:"nextToken"`
}

// FetchLibrary implements stores.Connector.
//
// Amazon does not rotate refresh tokens, but a refreshed access token is
// still returned in result.Credentials (also with an error) so the caller
// can avoid refreshing again on the next sync.
func (c *Connector) FetchLibrary(ctx context.Context, _ stores.AccountRef, blob []byte) (stores.LibraryResult, error) {
	cr, err := parseCredentials(blob)
	if err != nil {
		return stores.LibraryResult{}, err
	}

	var refreshed *credentials
	refresh := func() error {
		next, err := c.refresh(ctx, cr)
		if err != nil {
			return err
		}
		cr, refreshed = next, &next
		return nil
	}
	withCreds := func(res stores.LibraryResult) (stores.LibraryResult, error) {
		if refreshed == nil {
			return res, nil
		}
		b, err := refreshed.marshal()
		if err != nil {
			return res, upstreamf("fetch Amazon library", "cannot encode credentials")
		}
		res.Credentials = b
		return res, nil
	}
	fail := func(err error) (stores.LibraryResult, error) {
		res, _ := withCreds(stores.LibraryResult{})
		return res, err
	}

	if cr.AccessToken == "" || !c.now().Add(refreshWindow).Before(cr.AccessExpiresAt) {
		if err := refresh(); err != nil {
			return stores.LibraryResult{}, err
		}
	}

	ents, err := c.listEntitlements(ctx, cr)
	if errors.Is(err, errUnauthorized) && refreshed == nil {
		if err = refresh(); err == nil {
			ents, err = c.listEntitlements(ctx, cr)
		}
	}
	if errors.Is(err, errUnauthorized) {
		return fail(fmt.Errorf("access token rejected by Amazon: %w", stores.ErrNeedsReauth))
	}
	if err != nil {
		return fail(err)
	}

	items := make([]stores.OwnedItem, 0, len(ents))
	seen := map[string]bool{}
	for _, e := range ents {
		id := strings.TrimSpace(e.Product.ID)
		if id == "" || seen[id] || e.Product.ProductLine == inGameContentLine {
			continue
		}
		seen[id] = true
		items = append(items, buildItem(id, e))
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	return withCreds(stores.LibraryResult{Items: items})
}

// listEntitlements pages through GetEntitlements. Any failing page fails the
// whole call.
func (c *Connector) listEntitlements(ctx context.Context, cr credentials) ([]entitlement, error) {
	const op = "list Amazon entitlements"
	headers := http.Header{
		"X-Amz-Target":     {entitlementsTarget},
		"X-Amzn-Token":     {cr.AccessToken},
		"Useragent":        {launcherUserAgent},
		"Content-Encoding": {"amz-1.0"},
	}
	hash := hardwareHash(cr.DeviceSerial)
	var out []entitlement
	var next any // JSON null on the first page
	seenTokens := map[string]bool{}
	for range maxPages {
		body := map[string]any{
			"Operation":       "GetEntitlements",
			"clientId":        "Sonic",
			"syncPoint":       nil,
			"nextToken":       next,
			"maxResults":      entitlementsPageSize,
			"productIdFilter": nil,
			"keyId":           entitlementsKeyID,
			"hardwareHash":    hash,
		}
		var p entitlementsPage
		err := c.postJSON(ctx, op, c.gamingBase+entitlementsPath, headers, body, maxLargeBody, &p)
		if errors.Is(err, errRejected) {
			return nil, upstreamf(op, "request rejected")
		}
		if err != nil {
			return nil, err
		}
		out = append(out, p.Entitlements...)
		if p.NextToken == "" {
			return out, nil
		}
		if seenTokens[p.NextToken] {
			return nil, upstreamf(op, "pagination loop")
		}
		seenTokens[p.NextToken] = true
		next = p.NextToken
	}
	return nil, upstreamf(op, "too many pages")
}

// buildItem maps an entitlement to an OwnedItem. Artwork follows Heroic:
// iconUrl is the portrait box art, backgroundUrl2 (then backgroundUrl1) the
// landscape art. No store page URL can be derived from the product.
func buildItem(id string, e entitlement) stores.OwnedItem {
	p := e.Product
	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = "Amazon " + id
	}
	hero := normalizeImageURL(p.ProductDetail.Details.BackgroundURL2)
	if hero == "" {
		hero = normalizeImageURL(p.ProductDetail.Details.BackgroundURL1)
	}
	ids := map[string]string{"amazon_product": id}
	if asin := strings.TrimSpace(p.ASIN); asin != "" {
		ids["amazon_asin"] = asin
	}
	return stores.OwnedItem{
		ProductID:   id,
		Title:       title,
		CoverURL:    normalizeImageURL(p.ProductDetail.IconURL),
		HeroURL:     hero,
		LaunchRef:   fmt.Sprintf(launchURLFormat, url.PathEscape(id)),
		ExternalIDs: ids,
	}
}

// normalizeImageURL turns protocol-relative and http URLs into https and
// rejects anything that is not an absolute https URL.
func normalizeImageURL(s string) string {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return ""
	case strings.HasPrefix(s, "//"):
		s = "https:" + s
	case strings.HasPrefix(s, "http://"):
		s = "https://" + strings.TrimPrefix(s, "http://")
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return s
}

// SPDX-License-Identifier: AGPL-3.0-or-later

package steam

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/safe"
)

const artworkBatchSize = 100

type artwork struct {
	cover string // library capsule, 600x900
	hero  string // library hero
}

// classicArtwork returns the unhashed asset URLs used by older apps and as the
// fallback when the store lookup is unavailable.
func (c *Connector) classicArtwork(appID int64) artwork {
	base := c.assets + "/steam/apps/" + strconv.FormatInt(appID, 10) + "/"
	return artwork{cover: base + "library_600x900.jpg", hero: base + "header.jpg"}
}

type browseItemsResponse struct {
	Response struct {
		StoreItems []struct {
			ID      int64 `json:"id"`
			Success int   `json:"success"`
			Assets  *struct {
				AssetURLFormat string `json:"asset_url_format"`
				Header         string `json:"header"`
				Header2x       string `json:"header_2x"`
				LibraryCapsule string `json:"library_capsule"`
				LibraryHero    string `json:"library_hero"`
			} `json:"assets"`
		} `json:"store_items"`
	} `json:"response"`
}

// lookupArtwork resolves exact artwork URLs through
// IStoreBrowseService/GetItems/v1, which needs no API key. Apps the lookup
// cannot resolve are absent from the result and get classic URLs. Failures are
// swallowed, so artwork never fails a library fetch; only context
// cancellation is returned.
func (c *Connector) lookupArtwork(ctx context.Context, appIDs []int64) (map[int64]artwork, error) {
	out := make(map[int64]artwork, len(appIDs))
	var wg sync.WaitGroup
	batches := (len(appIDs) + artworkBatchSize - 1) / artworkBatchSize
	results := make([]map[int64]artwork, batches)
	workers := min(4, batches)
	for worker := range workers {
		wg.Go(func() {
			for i := worker; i < batches && ctx.Err() == nil; i += workers {
				start := i * artworkBatchSize
				batch := appIDs[start:min(start+artworkBatchSize, len(appIDs))]
				results[i] = make(map[int64]artwork, len(batch))
				// Artwork is optional: these apps fall back to classic URLs.
				_ = safe.Call(func() error {
					c.lookupBatch(ctx, batch, results[i])
					return nil
				})
			}
		})
	}
	wg.Wait()
	for _, batch := range results {
		maps.Copy(out, batch)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Connector) lookupBatch(ctx context.Context, ids []int64, out map[int64]artwork) {
	type idRef struct {
		AppID int64 `json:"appid"`
	}
	refs := make([]idRef, len(ids))
	for i, id := range ids {
		refs[i] = idRef{id}
	}
	input, err := json.Marshal(map[string]any{
		"ids":          refs,
		"context":      map[string]any{"language": "english", "country_code": "US", "steam_realm": 1},
		"data_request": map[string]any{"include_assets": true},
	})
	if err != nil {
		return
	}
	u := c.api + "/IStoreBrowseService/GetItems/v1/?" + url.Values{"input_json": {string(input)}}.Encode()
	status, body, err := c.get(ctx, "GetItems", u, "") // public endpoint, no key
	if err != nil || status != http.StatusOK {
		return
	}
	var resp browseItemsResponse
	if json.Unmarshal(body, &resp) != nil {
		return
	}
	for _, it := range resp.Response.StoreItems {
		if it.Success != 1 || it.Assets == nil || it.ID <= 0 {
			continue
		}
		hero := c.assetURL(it.Assets.AssetURLFormat, it.Assets.Header2x)
		if hero == "" {
			hero = c.assetURL(it.Assets.AssetURLFormat, it.Assets.Header)
		}
		if hero == "" {
			hero = c.assetURL(it.Assets.AssetURLFormat, it.Assets.LibraryHero)
		}
		a := artwork{
			cover: c.assetURL(it.Assets.AssetURLFormat, it.Assets.LibraryCapsule),
			hero:  hero,
		}
		if a.cover == "" {
			// No portrait capsule: the landscape header is the best
			// remaining image for this app.
			a.cover = c.assetURL(it.Assets.AssetURLFormat, it.Assets.Header)
		}
		if a.cover == "" && a.hero == "" {
			continue
		}
		out[it.ID] = a
	}
}

// assetURL expands an asset_url_format such as
// "steam/apps/620/${FILENAME}?t=123" with filename and anchors it on the asset
// CDN. It returns "" if the result would leave the CDN or is malformed.
func (c *Connector) assetURL(format, filename string) string {
	if format == "" || filename == "" || !strings.HasPrefix(format, "steam/apps/") ||
		!strings.Contains(format, "${FILENAME}") || strings.Contains(filename, "..") ||
		strings.ContainsAny(filename, "?#\\") || strings.HasPrefix(filename, "/") {
		return ""
	}
	rel := strings.Replace(format, "${FILENAME}", filename, 1)
	base, err := url.Parse(c.assets + "/")
	if err != nil {
		return ""
	}
	u, err := url.Parse(c.assets + "/" + rel)
	if err != nil || u.Host != base.Host || u.Scheme != base.Scheme ||
		!strings.HasPrefix(path.Clean(u.Path)+"/", base.Path+"steam/apps/") {
		return ""
	}
	return u.String()
}

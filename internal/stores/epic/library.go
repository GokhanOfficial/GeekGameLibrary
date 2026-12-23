// SPDX-License-Identifier: AGPL-3.0-or-later

// Library flow adapted from legendary (GPL-3.0),
// https://github.com/legendary-gl/legendary, files legendary/api/egs.py
// (get_library_items, get_game_info) and legendary/core.py
// (get_non_asset_library_items, get_game_and_dlc_list) at commit
// 170964e75affc0c04be467ec2b12879376738ef5, with the stricter category
// filter of Playnite's Epic library (MIT),
// https://github.com/JosefNemec/PlayniteExtensions, file
// source/Libraries/EpicLibrary/EpicLibrary.cs at commit
// 886468f65724e6fd104f3a09847a17ba57cfb430.

package epic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/safe"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

const (
	maxPages = 1000
	// catalogBatch is the number of ids per bulk request. The endpoint takes
	// repeated id parameters (verified; a comma-separated list returns {}).
	catalogBatch   = 50
	catalogWorkers = 4

	// ueNamespace holds Unreal Engine and marketplace (Fab) content.
	ueNamespace = "ue"
)

type libraryRecord struct {
	Namespace     string `json:"namespace"`
	CatalogItemID string `json:"catalogItemId"`
	AppName       string `json:"appName"`
	SandboxType   string `json:"sandboxType"`
}

type libraryPage struct {
	Records          []libraryRecord `json:"records"`
	ResponseMetadata struct {
		NextCursor string `json:"nextCursor"`
	} `json:"responseMetadata"`
}

type keyImage struct {
	Type   string `json:"type"`
	URL    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type catalogItem struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	Namespace  string     `json:"namespace"`
	KeyImages  []keyImage `json:"keyImages"`
	Categories []struct {
		Path string `json:"path"`
	} `json:"categories"`
	// MainGameItem is set for DLC and add-ons. The catalog only includes it
	// when includeMainGameDetails=true (verified).
	MainGameItem *struct {
		ID string `json:"id"`
	} `json:"mainGameItem"`
	ReleaseInfo []struct {
		Platform []string `json:"platform"`
	} `json:"releaseInfo"`
}

// owned is one library entry grouped by catalog item.
type owned struct {
	namespace, catalogItemID, appName string
}

func (o owned) key() string { return o.namespace + ":" + o.catalogItemID }

// FetchLibrary implements stores.Connector.
//
// Epic issues a new refresh token on every refresh, so when the credentials
// were refreshed the result carries them even if a later step fails.
func (c *Connector) FetchLibrary(ctx context.Context, _ stores.AccountRef, blob []byte) (out stores.LibraryResult, err error) {
	cr, err := parseCredentials(blob)
	if err != nil {
		return stores.LibraryResult{}, err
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
	withCreds := func(res stores.LibraryResult) (stores.LibraryResult, error) {
		if rotated == nil {
			return res, nil
		}
		b, err := rotated.marshal()
		if err != nil {
			return res, upstreamf("fetch Epic library", "cannot encode credentials")
		}
		res.Credentials = b
		res.CredentialsExpireAt = rotated.RefreshExpiresAt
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

	if cr.AccessToken == "" || !c.now().Add(refreshWindow).Before(cr.AccessExpiresAt) {
		if err := rotate(); err != nil {
			return stores.LibraryResult{}, err
		}
	}

	entries, err := c.listLibrary(ctx, cr.AccessToken)
	if errors.Is(err, errUnauthorized) && rotated == nil {
		// The access token was revoked early; one refresh may fix it.
		if err = rotate(); err == nil {
			entries, err = c.listLibrary(ctx, cr.AccessToken)
		}
	}
	if errors.Is(err, errUnauthorized) {
		return fail(fmt.Errorf("access token rejected by Epic: %w", stores.ErrNeedsReauth))
	}
	if err != nil {
		return fail(err)
	}

	catalog, err := c.fetchCatalog(ctx, cr.AccessToken, entries)
	if err != nil {
		return fail(err)
	}

	// Playtime is optional. Even a 401 here must not trigger a refresh.
	// The final context check still propagates caller cancellation.
	var playtime map[string]int64
	if cr.AccountID != "" {
		playtime, _ = c.fetchPlaytime(ctx, cr.AccessToken, cr.AccountID)
	}

	items := make([]stores.OwnedItem, 0, len(entries))
	for _, e := range entries {
		ci, ok := catalog[e.key()]
		if !ok || !isGame(ci) {
			continue
		}
		item := buildItem(e, ci)
		if minutes, ok := playtime[e.appName]; ok {
			item.PlaytimeMinutes = &minutes
		}
		items = append(items, item)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	return withCreds(stores.LibraryResult{Items: items})
}

// keepRecord applies legendary's library-level filters: Unreal/Fab content
// lives in the "ue" namespace, PRIVATE sandboxes are test or pre-release
// builds, and records without an app name cannot be launched.
func keepRecord(r libraryRecord) bool {
	return r.Namespace != "" && r.CatalogItemID != "" && strings.TrimSpace(r.AppName) != "" &&
		r.Namespace != ueNamespace && !strings.EqualFold(r.SandboxType, "PRIVATE")
}

// listLibrary returns the account's library records grouped by catalog item,
// in library order. Any failing page fails the whole call.
func (c *Connector) listLibrary(ctx context.Context, accessToken string) ([]owned, error) {
	const op = "list Epic library"
	var out []owned
	seen := map[string]bool{}
	seenCursors := map[string]bool{}
	cursor := ""
	for range maxPages {
		q := url.Values{"includeMetadata": {"true"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var p libraryPage
		if err := c.getJSON(ctx, op, c.libraryBase+"/library/api/public/items?"+q.Encode(), accessToken, maxLargeBody, &p); err != nil {
			if errors.Is(err, errNotFound) {
				return nil, upstreamf(op, "library not found")
			}
			return nil, err
		}
		for _, r := range p.Records {
			if !keepRecord(r) {
				continue
			}
			o := owned{r.Namespace, r.CatalogItemID, strings.TrimSpace(r.AppName)}
			if seen[o.key()] {
				continue
			}
			seen[o.key()] = true
			out = append(out, o)
		}
		next := p.ResponseMetadata.NextCursor
		if next == "" {
			return out, nil
		}
		if seenCursors[next] {
			return nil, upstreamf(op, "pagination loop")
		}
		seenCursors[next] = true
		cursor = next
	}
	return nil, upstreamf(op, "too many pages")
}

type catalogJob struct {
	namespace string
	ids       []string
}

// fetchCatalog loads catalog items per namespace in batches with bounded
// concurrency. Items the catalog does not return are absent from the map.
// Any failing batch fails the call.
func (c *Connector) fetchCatalog(ctx context.Context, accessToken string, entries []owned) (map[string]catalogItem, error) {
	byNS := map[string][]string{}
	var order []string
	for _, e := range entries {
		if _, ok := byNS[e.namespace]; !ok {
			order = append(order, e.namespace)
		}
		byNS[e.namespace] = append(byNS[e.namespace], e.catalogItemID)
	}
	var jobs []catalogJob
	for _, ns := range order {
		ids := byNS[ns]
		for start := 0; start < len(ids); start += catalogBatch {
			jobs = append(jobs, catalogJob{ns, ids[start:min(start+catalogBatch, len(ids))]})
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := make(map[string]catalogItem, len(entries))
	var (
		mu       sync.Mutex
		firstErr error
		wg       sync.WaitGroup
	)
	ch := make(chan catalogJob)
	for range min(catalogWorkers, len(jobs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range ch {
				var got map[string]catalogItem
				err := safe.Call(func() (err error) {
					got, err = c.catalogBatch(ctx, accessToken, j)
					return err
				})
				mu.Lock()
				if err != nil {
					if firstErr == nil {
						firstErr = err
						cancel()
					}
				} else {
					for id, ci := range got {
						out[j.namespace+":"+id] = ci
					}
				}
				mu.Unlock()
			}
		}()
	}
send:
	for _, j := range jobs {
		select {
		case ch <- j:
		case <-ctx.Done():
			break send
		}
	}
	close(ch)
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	if err := ctx.Err(); err != nil {
		// Canceled by the caller, not by a failing batch.
		return nil, err
	}
	return out, nil
}

func (c *Connector) catalogBatch(ctx context.Context, accessToken string, j catalogJob) (map[string]catalogItem, error) {
	const op = "fetch Epic catalog"
	q := url.Values{
		"id":                     j.ids,
		"includeMainGameDetails": {"true"},
		"country":                {catalogCountry},
		"locale":                 {catalogLocale},
	}
	u := c.catalogBase + "/catalog/api/shared/namespace/" + url.PathEscape(j.namespace) + "/bulk/items?" + q.Encode()
	var got map[string]catalogItem
	err := c.getJSON(ctx, op, u, accessToken, maxLargeBody, &got)
	switch {
	case errors.Is(err, errNotFound):
		// Unknown namespaces answer 200 {} today; treat a 404 the same.
		return nil, nil
	case errors.Is(err, errUnauthorized):
		return nil, upstreamf(op, "access token rejected")
	case err != nil:
		return nil, err
	}
	return got, nil
}

// isGame drops DLC, add-ons and non-game content. Rules, in order:
//   - mainGameItem set: DLC or add-on (legendary's Game.is_dlc), including
//     launchable add-ons, which share the base game's card;
//   - a category marking mods, digital extras, engine plugins or add-ons;
//   - no "applications" or "games" category at all (Playnite requires
//     "applications"; this keeps catalog items tagged only as games too).
func isGame(ci catalogItem) bool {
	if ci.MainGameItem != nil {
		return false
	}
	app := false
	for _, cat := range ci.Categories {
		p := strings.ToLower(strings.TrimSpace(cat.Path))
		switch {
		case p == "mods", p == "digitalextras", p == "plugins", strings.HasPrefix(p, "plugins/"),
			p == "addons", strings.HasPrefix(p, "addons/"):
			return false
		case p == "applications", p == "games", strings.HasPrefix(p, "games/"):
			app = true
		}
	}
	return app
}

// Artwork type preferences. Heroic uses DieselGameBoxTall/OfferImageTall for
// portrait and DieselGameBox/OfferImageWide for landscape.
var (
	coverTypes = []string{"DieselGameBoxTall", "OfferImageTall", "DieselStoreFrontTall"}
	heroTypes  = []string{"DieselGameBox", "OfferImageWide", "DieselStoreFrontWide", "Featured"}
)

// pickImage returns the first usable image of the preferred types, then any
// non-logo image with the wanted orientation (Thumbnail and friends).
func pickImage(imgs []keyImage, types []string, portrait bool) string {
	for _, t := range types {
		for _, im := range imgs {
			if im.Type == t {
				if u := normalizeImageURL(im.URL); u != "" {
					return u
				}
			}
		}
	}
	for _, im := range imgs {
		if im.Width <= 0 || im.Height <= 0 || im.Width == im.Height {
			continue
		}
		lt := strings.ToLower(im.Type)
		if strings.Contains(lt, "logo") || strings.Contains(lt, "icon") || strings.Contains(lt, "screenshot") {
			continue
		}
		if (im.Height > im.Width) == portrait {
			if u := normalizeImageURL(im.URL); u != "" {
				return u
			}
		}
	}
	return ""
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

// launchRef builds the Epic launcher deep link.
func launchRef(o owned) string {
	return fmt.Sprintf(launchURLFormat, url.PathEscape(o.namespace), url.PathEscape(o.catalogItemID), url.PathEscape(o.appName))
}

// buildItem maps a library entry and its catalog item to an OwnedItem. The
// catalog has no store page slug, so StoreURL and epic_slug stay empty.
func buildItem(o owned, ci catalogItem) stores.OwnedItem {
	title := strings.TrimSpace(ci.Title)
	if title == "" {
		title = o.appName
	}
	var cats, platforms []string
	for _, cat := range ci.Categories {
		cats = append(cats, cat.Path)
	}
	seen := map[string]bool{}
	for _, ri := range ci.ReleaseInfo {
		for _, p := range ri.Platform {
			if !seen[p] {
				seen[p] = true
				platforms = append(platforms, p)
			}
		}
	}
	raw, _ := json.Marshal(struct {
		Namespace     string   `json:"namespace"`
		CatalogItemID string   `json:"catalog_item_id"`
		AppName       string   `json:"app_name"`
		Categories    []string `json:"categories,omitempty"`
		Platforms     []string `json:"platforms,omitempty"`
	}{o.namespace, o.catalogItemID, o.appName, cats, platforms})
	return stores.OwnedItem{
		ProductID: o.key(),
		Title:     title,
		CoverURL:  pickImage(ci.KeyImages, coverTypes, true),
		HeroURL:   pickImage(ci.KeyImages, heroTypes, false),
		LaunchRef: launchRef(o),
		ExternalIDs: map[string]string{
			"epic_namespace":    o.namespace,
			"epic_catalog_item": o.catalogItemID,
			"epic_app_name":     o.appName,
		},
		Raw: raw,
	}
}

// SPDX-License-Identifier: AGPL-3.0-or-later

package gog

import (
	"context"
	"net/url"
	"strings"
	"sync"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/safe"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

const (
	artworkWorkers = 8

	// Image formatter suffixes, verified against images.gog.com: the
	// vertical cover is 342x482; an empty formatter returns the original
	// (the galaxy background is a wide banner).
	coverFormatter = "_glx_vertical_cover"
	coverExt       = "jpg"
	heroFormatter  = ""
	heroExt        = "jpg"
)

type gamesDBRelease struct {
	Game struct {
		VerticalCover struct {
			URLFormat string `json:"url_format"`
		} `json:"vertical_cover"`
		Background struct {
			URLFormat string `json:"url_format"`
		} `json:"background"`
	} `json:"game"`
}

// enrichArtwork fills CoverURL and HeroURL from GamesDB, one request per
// game with bounded concurrency. It never fails: a game whose lookup fails
// keeps no cover and the hero fallback from the products API.
func (c *Connector) enrichArtwork(ctx context.Context, items []stores.OwnedItem) {
	jobs := make(chan int)
	var wg sync.WaitGroup
	workers := min(artworkWorkers, len(items))
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				// Artwork is optional, so a panic costs one cover only.
				_ = safe.Call(func() error {
					c.enrichOne(ctx, &items[i])
					return nil
				})
			}
		}()
	}
	for i := range items {
		if ctx.Err() != nil {
			break
		}
		if items[i].CoverURL != "" && items[i].HeroURL != "" {
			continue
		}
		jobs <- i
	}
	close(jobs)
	wg.Wait()
}

func (c *Connector) enrichOne(ctx context.Context, it *stores.OwnedItem) {
	var r gamesDBRelease
	u := c.gamesDBBase + "/platforms/gog/external_releases/" + url.PathEscape(it.ProductID)
	if err := c.getJSON(ctx, "fetch GOG artwork", u, "", maxSmallBody, &r); err != nil {
		return
	}
	if cover := formatImage(r.Game.VerticalCover.URLFormat, coverFormatter, coverExt); cover != "" {
		it.CoverURL = cover
	}
	if hero := formatImage(r.Game.Background.URLFormat, heroFormatter, heroExt); hero != "" {
		it.HeroURL = hero
	}
}

// formatImage fills a GamesDB url_format template and normalizes the result.
func formatImage(format, formatter, ext string) string {
	if format == "" {
		return ""
	}
	s := strings.ReplaceAll(format, "{formatter}", formatter)
	s = strings.ReplaceAll(s, "{ext}", ext)
	return normalizeImageURL(s)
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

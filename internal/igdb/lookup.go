// SPDX-License-Identifier: AGPL-3.0-or-later

package igdb

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// external_game_source ids (docs/legacy-notes.md, "IGDB"). The older
// external_games.category field is deprecated and not used.
const (
	SourceSteam      = 1
	SourceGOG        = 5
	SourceAmazon     = 20 // retail ASIN
	SourceAmazonLuna = 22 // amzn1.adg.product.*
	SourceAmazonADG  = 23 // amzn1.adg.product.*
	SourceEpic       = 26 // store offer id or product page id
)

// Batch sizes. IGDB answers at most 500 rows per request.
const (
	uidBatch    = 50
	maxUIDLen   = 128
	pageLimit   = 500
	imageIDMax  = 64
	maxGenreLen = 64
	maxAppIDLen = 20
)

// GameBatchSize is the number of game IDs sent per metadata request.
const GameBatchSize = 100

// ExternalRef is one store identity: an external_game_source id and the uid
// IGDB stores for it.
type ExternalRef struct {
	Source int
	UID    string
}

// RefsFor turns the ExternalIDs a store connector reports into the IGDB
// references worth looking up, most reliable first. Epic's namespace, catalog
// item and app name are deliberately absent: IGDB keys Epic entries by store
// offer id or product page id, which the Epic connector does not report.
func RefsFor(ids map[string]string) []ExternalRef {
	var refs []ExternalRef
	add := func(source int, key string) {
		if v := cleanUID(ids[key]); v != "" {
			refs = append(refs, ExternalRef{Source: source, UID: v})
		}
	}
	add(SourceSteam, "steam")
	add(SourceGOG, "gog")
	add(SourceAmazonADG, "amazon_product")
	add(SourceAmazonLuna, "amazon_product")
	add(SourceAmazon, "amazon_asin")
	add(SourceEpic, "epic_offer")
	add(SourceEpic, "epic_product")
	return refs
}

// cleanUID trims a uid and drops values IGDB could not store or that would
// need unusual escaping.
func cleanUID(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxUIDLen {
		return ""
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return ""
		}
	}
	return s
}

// Quote returns s as an Apicalypse string literal. Backslash and double quote
// are escaped, so a value can never end the literal or add clauses.
func Quote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case unicode.IsControl(r):
			// Control characters have no place in an id or a title; drop them
			// rather than let a newline split the query.
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// versionParent is a game's version_parent, which IGDB sends as a plain id or,
// when expanded, as {id, version_parent, game_type, parent_game}. ID is the
// canonical game of what was sent, so an edition of an edition or of an expanded
// game resolves to the base game (two hops).
type versionParent struct{ ID int64 }

// UnmarshalJSON accepts both shapes.
func (v *versionParent) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || b[0] != '{' {
		return json.Unmarshal(b, &v.ID)
	}
	var o struct {
		ID         int64          `json:"id"`
		Parent     *versionParent `json:"version_parent"`
		GameType   enumID         `json:"game_type"`
		ParentGame int64          `json:"parent_game"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}
	v.ID = canonicalID(o.ID, o.Parent, o.ParentGame, o.GameType.ID)
	return nil
}

// canonicalID is the game an IGDB entry stands for: its version parent when
// there is one, the base game of an expanded edition, else the entry itself.
// Expanded editions ("Final Cut", "Royal") link to the base game through
// parent_game rather than version_parent; remakes and remasters stay distinct.
func canonicalID(id int64, version *versionParent, parentGame, gameType int64) int64 {
	switch {
	case version != nil && version.ID > 0:
		return version.ID
	case gameType == gameTypeExpanded && parentGame > 0:
		return parentGame
	}
	return id
}

type externalGameRow struct {
	UID    string `json:"uid"`
	Source int    `json:"external_game_source"`
	Game   *struct {
		ID            int64          `json:"id"`
		VersionParent *versionParent `json:"version_parent"`
		GameType      enumID         `json:"game_type"`
		ParentGame    int64          `json:"parent_game"`
	} `json:"game"`
}

// LookupExternal resolves store references to IGDB game ids. References IGDB
// does not know are absent from the result. An edition entry resolves to its
// base game, so every edition of a game lands on the same canonical game.
// When IGDB lists one uid under several games, the lowest id wins.
func (c *Client) LookupExternal(ctx context.Context, refs []ExternalRef) (map[ExternalRef]int64, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	bySource := map[int][]string{}
	seen := map[ExternalRef]bool{}
	for _, r := range refs {
		r.UID = cleanUID(r.UID)
		if r.UID == "" || r.Source <= 0 || seen[r] {
			continue
		}
		seen[r] = true
		bySource[r.Source] = append(bySource[r.Source], r.UID)
	}
	sources := make([]int, 0, len(bySource))
	for s := range bySource {
		sources = append(sources, s)
	}
	slices.Sort(sources)

	out := make(map[ExternalRef]int64)
	for _, src := range sources {
		uids := bySource[src]
		for start := 0; start < len(uids); start += uidBatch {
			chunk := uids[start:min(start+uidBatch, len(uids))]
			quoted := make([]string, len(chunk))
			for i, u := range chunk {
				quoted[i] = Quote(u)
			}
			body := fmt.Sprintf("fields uid,external_game_source,game.id,game.version_parent.id,"+
				"game.version_parent.version_parent.id,game.version_parent.version_parent.game_type,game.version_parent.version_parent.parent_game,"+
				"game.version_parent.game_type,game.version_parent.parent_game,game.game_type,game.parent_game; where external_game_source = %d & uid = (%s) & game != null; limit %d;",
				src, strings.Join(quoted, ","), pageLimit)
			data, err := c.query(ctx, "external_games", body)
			if err != nil {
				return nil, err
			}
			var rows []externalGameRow
			if err := json.Unmarshal(data, &rows); err != nil {
				return nil, fmt.Errorf("igdb: external_games: malformed response: %w", ErrUpstream)
			}
			for _, row := range rows {
				if row.Game == nil || row.Game.ID <= 0 || row.Source != src {
					continue
				}
				ref := ExternalRef{Source: src, UID: row.UID}
				if !seen[ref] {
					continue // not asked for
				}
				id := canonicalID(row.Game.ID, row.Game.VersionParent, row.Game.ParentGame, row.Game.GameType.ID)
				if cur, ok := out[ref]; !ok || id < cur {
					out[ref] = id
				}
			}
		}
	}
	return out, nil
}

// Game is the metadata the library shows.
type Game struct {
	ID                    int64
	Name                  string
	Slug                  string
	Summary               string
	Genres                []string
	FirstReleaseDate      time.Time // zero when unknown
	CoverImageID          string
	ArtworkImageIDs       []string
	ScreenshotIDs         []string
	TotalRatingCount      int
	AggregatedRatingCount int
	Hypes                 int
	AgeRatingsCount       int
	// SteamAppID is the game's Steam AppID, or "" when IGDB lists none or
	// several.
	SteamAppID string
}

// Image URL templates (IGDB image sizes). Cover art is portrait; the hero is
// the widest size.
const (
	imageBase = "https://images.igdb.com/igdb/image/upload/"
)

// CoverURL is the portrait cover, or "" when IGDB has none.
func (g Game) CoverURL() string {
	if g.CoverImageID == "" {
		return ""
	}
	return imageBase + "t_cover_big_2x/" + g.CoverImageID + ".jpg"
}

// HeroURL is the first artwork, else the first screenshot, at 1080p; "" when
// IGDB has neither.
func (g Game) HeroURL() string {
	id := ""
	switch {
	case len(g.ArtworkImageIDs) > 0:
		id = g.ArtworkImageIDs[0]
	case len(g.ScreenshotIDs) > 0:
		id = g.ScreenshotIDs[0]
	}
	if id == "" {
		return ""
	}
	return imageBase + "t_1080p/" + id + ".jpg"
}

// ReleaseDate formats the first release date as YYYY-MM-DD (UTC), or "".
func (g Game) ReleaseDate() string {
	if g.FirstReleaseDate.IsZero() {
		return ""
	}
	return g.FirstReleaseDate.UTC().Format("2006-01-02")
}

type imageRow struct {
	ImageID string `json:"image_id"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
}

type gameRow struct {
	ID               int64  `json:"id"`
	Name             string `json:"name"`
	Slug             string `json:"slug"`
	Summary          string `json:"summary"`
	FirstReleaseDate int64  `json:"first_release_date"`
	Genres           []struct {
		Name string `json:"name"`
	} `json:"genres"`
	Cover                 *imageRow  `json:"cover"`
	Artworks              []imageRow `json:"artworks"`
	Screenshots           []imageRow `json:"screenshots"`
	TotalRatingCount      int        `json:"total_rating_count"`
	AggregatedRatingCount int        `json:"aggregated_rating_count"`
	Hypes                 int        `json:"hypes"`
	AgeRatings            []int64    `json:"age_ratings"`
	ExternalGames         []struct {
		Source enumID `json:"external_game_source"`
		UID    string `json:"uid"`
	} `json:"external_games"`
}

// steamAppID returns the one Steam AppID IGDB lists for the game. Several (a
// demo or an edition entered separately) say nothing certain and give "".
func (r gameRow) steamAppID() string {
	id := ""
	for _, e := range r.ExternalGames {
		uid := strings.TrimSpace(e.UID)
		if e.Source.ID != SourceSteam || uid == "" || len(uid) > maxAppIDLen || strings.Trim(uid, "0123456789") != "" {
			continue
		}
		if id != "" && id != uid {
			return ""
		}
		id = uid
	}
	return id
}

// validImageID accepts the short alphanumeric ids IGDB uses (for example
// "co1wyy"); anything else could alter the URL path.
func validImageID(s string) bool {
	if s == "" || len(s) > imageIDMax {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

func imageIDs(rows []imageRow) []string {
	var out []string
	for _, r := range rows {
		if !validImageID(r.ImageID) {
			continue
		}
		// Skip portrait or square images when dimensions are known; IGDB
		// artworks often contain vertical posters or character renders that
		// crop poorly in the 460/215 horizontal banner slots.
		if r.Width > 0 && r.Height > 0 && r.Width <= r.Height {
			continue
		}
		out = append(out, r.ImageID)
	}
	return out
}

// Games fetches metadata for the given IGDB ids. Unknown ids are absent from
// the result.
func (c *Client) Games(ctx context.Context, ids []int64) (map[int64]Game, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	out := make(map[int64]Game, len(ids))
	uniq, seen := uniqueGameIDs(ids)
	for chunk := range slices.Chunk(uniq, GameBatchSize) {
		body := fmt.Sprintf("fields name,slug,summary,genres.name,first_release_date,cover.image_id,artworks.image_id,artworks.width,artworks.height,screenshots.image_id,screenshots.width,screenshots.height,total_rating_count,aggregated_rating_count,hypes,age_ratings,external_games.external_game_source,external_games.uid; where id = (%s); limit %d;",
			formatGameIDs(chunk), pageLimit)
		data, err := c.query(ctx, "games", body)
		if err != nil {
			return nil, err
		}
		var rows []gameRow
		if err := json.Unmarshal(data, &rows); err != nil {
			return nil, fmt.Errorf("igdb: games: malformed response: %w", ErrUpstream)
		}
		for _, r := range rows {
			if r.ID <= 0 || !seen[r.ID] {
				continue
			}
			g := Game{
				ID: r.ID, Name: strings.TrimSpace(r.Name), Slug: strings.TrimSpace(r.Slug), Summary: strings.TrimSpace(r.Summary),
				ArtworkImageIDs: imageIDs(r.Artworks), ScreenshotIDs: imageIDs(r.Screenshots),
				TotalRatingCount:      max(0, r.TotalRatingCount),
				AggregatedRatingCount: max(0, r.AggregatedRatingCount),
				Hypes:                 max(0, r.Hypes),
				AgeRatingsCount:       len(r.AgeRatings),
				SteamAppID:            r.steamAppID(),
			}
			if r.Cover != nil && validImageID(r.Cover.ImageID) {
				g.CoverImageID = r.Cover.ImageID
			}
			if r.FirstReleaseDate > 0 {
				g.FirstReleaseDate = time.Unix(r.FirstReleaseDate, 0).UTC()
			}
			for _, gn := range r.Genres {
				if n := strings.TrimSpace(gn.Name); n != "" && len(n) <= maxGenreLen {
					g.Genres = append(g.Genres, n)
				}
			}
			out[r.ID] = g
		}
	}
	return out, nil
}

// uniqueGameIDs keeps positive IDs in request order and records membership.
func uniqueGameIDs(ids []int64) ([]int64, map[int64]bool) {
	uniq := make([]int64, 0, len(ids))
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	return uniq, seen
}

// formatGameIDs emits only decimal integers and commas in Apicalypse filters.
func formatGameIDs(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ",")
}

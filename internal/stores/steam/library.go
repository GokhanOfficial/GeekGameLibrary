// SPDX-License-Identifier: AGPL-3.0-or-later

package steam

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

type ownedGame struct {
	AppID           int64  `json:"appid"`
	Name            string `json:"name"`
	PlaytimeForever int64  `json:"playtime_forever"`
	RTimeLastPlayed int64  `json:"rtime_last_played"`
}

type ownedGamesResponse struct {
	Response struct {
		// GameCount is a pointer: Steam omits it entirely for private
		// profiles but sends 0 for a genuinely empty library.
		GameCount *int        `json:"game_count"`
		Games     []ownedGame `json:"games"`
	} `json:"response"`
}

// FetchLibrary returns the account's complete owned library. It uses the
// account's own API key when the credentials carry one, else the instance key.
func (c *Connector) FetchLibrary(ctx context.Context, acct stores.AccountRef, creds []byte) (stores.LibraryResult, error) {
	cr, err := parseCredentials(creds)
	if err != nil {
		return stores.LibraryResult{}, err
	}
	key, own := c.apiKey, false
	if cr.APIKey != "" {
		key, own = cr.APIKey, true
	}
	if key == "" {
		return stores.LibraryResult{}, fmt.Errorf("steam: %w: %w", ErrNoAPIKey, stores.ErrUpstream)
	}
	if !steamIDRe.MatchString(acct.ExternalID) {
		return stores.LibraryResult{}, fmt.Errorf("steam: account has no valid SteamID: %w", stores.ErrInvalidInput)
	}

	owned, err := c.getOwnedGames(ctx, key, own, acct.ExternalID, true)
	if err != nil {
		return stores.LibraryResult{}, err
	}
	if owned.Response.GameCount == nil && len(owned.Response.Games) == 0 {
		return stores.LibraryResult{}, fmt.Errorf("steam: game details are not public: %w", stores.ErrPrivateProfile)
	}
	games := owned.Response.Games
	if len(games) == 0 {
		if n := owned.Response.GameCount; n != nil && *n > 0 {
			// Count says there are games but none were delivered: do not
			// report an empty library.
			return stores.LibraryResult{}, stores.UpstreamError("steam GetOwnedGames", http.StatusOK)
		}
		return stores.LibraryResult{Items: []stores.OwnedItem{}}, nil
	}

	appIDs := make([]int64, 0, len(games))
	for _, g := range games {
		if g.AppID > 0 {
			appIDs = append(appIDs, g.AppID)
		}
	}
	art, failed, err := c.lookupArtwork(ctx, appIDs)
	if err != nil {
		return stores.LibraryResult{}, err // only context cancellation
	}

	items := make([]stores.OwnedItem, 0, len(games))
	for _, g := range games {
		if g.AppID <= 0 {
			continue
		}
		a, ok := art[g.AppID]
		if !ok && !failed[g.AppID] {
			a = c.classicArtwork(g.AppID)
		}
		// After a failed lookup the URLs stay empty and the caller keeps the
		// hashed ones it has: classic URLs do not exist for newer apps.
		items = append(items, c.item(g, a))
	}
	return stores.LibraryResult{Items: items}, nil
}

func (c *Connector) item(g ownedGame, a artwork) stores.OwnedItem {
	id := strconv.FormatInt(g.AppID, 10)
	title := strings.TrimSpace(g.Name)
	if title == "" {
		title = "Steam App " + id
	}
	played := g.PlaytimeForever
	var last *time.Time
	if g.RTimeLastPlayed > 0 {
		t := time.Unix(g.RTimeLastPlayed, 0).UTC()
		last = &t
	}
	return stores.OwnedItem{
		ProductID:       id,
		Title:           title,
		PlaytimeMinutes: &played,
		LastPlayedAt:    last,
		CoverURL:        a.cover,
		HeroURL:         a.hero,
		LaunchRef:       "steam://rungameid/" + id,
		StoreURL:        c.store + "/app/" + id,
		ExternalIDs:     map[string]string{"steam": id},
	}
}

// ValidateAPIKey checks that key is accepted by Steam and can read the owned
// games of steamID. Errors: ErrInvalidAPIKey (also stores.ErrNeedsReauth) for
// a malformed or rejected key, ErrKeyCannotReadLibrary (also
// stores.ErrPrivateProfile) for a valid key that cannot see the library,
// stores.ErrRateLimited, or an upstream error.
func (c *Connector) ValidateAPIKey(ctx context.Context, key, steamID string) error {
	key = strings.TrimSpace(key)
	if !apiKeyRe.MatchString(key) {
		return invalidKeyError()
	}
	if !steamIDRe.MatchString(steamID) {
		return fmt.Errorf("steam: invalid SteamID: %w", stores.ErrInvalidInput)
	}
	owned, err := c.getOwnedGames(ctx, key, true, steamID, false)
	if err != nil {
		return err
	}
	if owned.Response.GameCount == nil && len(owned.Response.Games) == 0 {
		return fmt.Errorf("%w: %w", ErrKeyCannotReadLibrary, stores.ErrPrivateProfile)
	}
	return nil
}

// getOwnedGames calls IPlayerService/GetOwnedGames/v1 and classifies HTTP
// failures. ownKey tells whether the key belongs to the user (an invalid key
// is then the user's problem rather than the operator's).
func (c *Connector) getOwnedGames(ctx context.Context, key string, ownKey bool, steamID string, appInfo bool) (ownedGamesResponse, error) {
	q := url.Values{}
	q.Set("steamid", steamID)
	q.Set("include_played_free_games", "1")
	q.Set("skip_unvetted_apps", "0")
	q.Set("format", "json")
	if appInfo {
		q.Set("include_appinfo", "1")
	}
	status, body, err := c.get(ctx, "GetOwnedGames", c.api+"/IPlayerService/GetOwnedGames/v1/?"+q.Encode(), key)
	if err != nil {
		return ownedGamesResponse{}, err
	}
	switch {
	case status == http.StatusOK:
	case status == http.StatusTooManyRequests:
		return ownedGamesResponse{}, fmt.Errorf("steam: %w", stores.ErrRateLimited)
	case (status == http.StatusUnauthorized || status == http.StatusForbidden) && ownKey:
		return ownedGamesResponse{}, invalidKeyError()
	default:
		return ownedGamesResponse{}, stores.UpstreamError("steam GetOwnedGames", status)
	}
	var out ownedGamesResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return ownedGamesResponse{}, stores.UpstreamError("steam GetOwnedGames", status)
	}
	return out, nil
}

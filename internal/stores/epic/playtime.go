// SPDX-License-Identifier: AGPL-3.0-or-later

// Playtime totals adapted from Heroic Games Launcher (GPL-3.0),
// https://github.com/Heroic-Games-Launcher/HeroicGamesLauncher, file
// src/backend/storeManagers/legendary/playtime.ts at commit
// 949e7cb620ba1e46b4a16755bdbd3f2e5846ba86.

package epic

import (
	"context"
	"encoding/json"
	"math"
	"net/url"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

// fetchPlaytime returns whole minutes keyed by library app name.
func (c *Connector) fetchPlaytime(ctx context.Context, accessToken, accountID string) (map[string]int64, error) {
	const op = "fetch Epic playtime"
	u := c.libraryBase + "/library/api/public/playtime/account/" + url.PathEscape(accountID) + "/all"
	var rows []json.RawMessage
	if err := c.getJSON(ctx, op, u, accessToken, maxLargeBody, &rows); err != nil {
		return nil, err
	}
	if rows == nil { // JSON null, unlike an empty array
		return nil, stores.Upstreamf(op, "expected an array")
	}

	// Decode separately so one mistyped field cannot discard other games.
	totals := make(map[string]int64)
	for _, row := range rows {
		var entry struct {
			ArtifactID string   `json:"artifactId"`
			TotalTime  *float64 `json:"totalTime"`
		}
		if err := json.Unmarshal(row, &entry); err != nil || entry.ArtifactID == "" || entry.TotalTime == nil {
			continue
		}
		// JSON decoding rejects non-finite numbers. Guard the conversion to
		// int64 and truncate non-negative seconds to whole minutes.
		minutes := *entry.TotalTime / 60
		if *entry.TotalTime < 0 || minutes >= math.MaxInt64 {
			continue
		}
		totals[entry.ArtifactID] = max(totals[entry.ArtifactID], int64(minutes))
	}
	return totals, nil
}

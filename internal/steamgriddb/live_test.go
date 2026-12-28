// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build live

package steamgriddb

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// Live checks against the real SteamGridDB v2 API. Needs GGL_STEAMGRIDDB_API_KEY.
// Run: go test -tags live ./internal/steamgriddb
func liveClient(t *testing.T) *Client {
	t.Helper()
	key := os.Getenv("GGL_STEAMGRIDDB_API_KEY")
	if key == "" {
		t.Skip("GGL_STEAMGRIDDB_API_KEY not set")
	}
	return New(Options{APIKey: key})
}

func TestLiveBanners(t *testing.T) {
	c := liveClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	got, err := c.BannersBySteamIDs(ctx, []string{"292030", "400"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"292030", "400"} {
		u := got.Found[id]
		if !strings.HasPrefix(u, "https://cdn2.steamgriddb.com/grid/") {
			t.Errorf("steam %s: unexpected banner url %q", id, u)
		}
	}

	hades, err := c.BannerByTitle(ctx, "Hades", strings.ToLower)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hades, "https://cdn2.steamgriddb.com/grid/") {
		t.Errorf("title Hades: unexpected banner url %q", hades)
	}
}

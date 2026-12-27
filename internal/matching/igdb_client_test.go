// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/igdb"
)

// realIGDB makes the harness use the real IGDB client against a server that
// answers with reply, for behavior the client and the matcher share.
func (h *harness) realIGDB(reply func(endpoint, body string) (int, string)) {
	h.t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"fake-token","expires_in":3600}`))
	})
	mux.HandleFunc("POST /v4/{endpoint}", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		status, body := reply(r.PathValue("endpoint"), string(b))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	srv := httptest.NewServer(mux)
	h.t.Cleanup(srv.Close)
	h.svc.igdb = igdb.New(igdb.Options{
		ClientID: "fake-id", ClientSecret: "fake-secret", APIBase: srv.URL + "/v4",
		TokenURL: srv.URL + "/token", Interval: time.Millisecond,
	})
}

func TestExpandedEditionSharesOneGameAcrossStores(t *testing.T) {
	h := newHarness(t)
	const row = `{"id":32,"name":"Example Quest: Final Cut","slug":"example-quest-final-cut","game_type":10,"parent_game":10}`
	h.realIGDB(func(endpoint, _ string) (int, string) {
		if endpoint == "external_games" {
			return 200, `[{"uid":"1","external_game_source":1,"game":` + row + `}]`
		}
		return 200, "[" + row + "]"
	})
	steam := h.steam("1", "Example Quest: The Final Cut")
	epic := h.epic("e", "Example Quest: Final Cut")
	h.backfill()
	h.assertShared(10, steam, epic)
}

func TestFailingTitleSearchKeepsTheRestOfThePass(t *testing.T) {
	h := newHarness(t)
	h.svc.batch = 2
	refreshed := false
	h.realIGDB(func(endpoint, body string) (int, string) {
		switch {
		case endpoint == "games" && strings.HasPrefix(body, `search "broken"`):
			return 500, ""
		case endpoint == "games" && strings.HasPrefix(body, `search "searched"`):
			return 200, `[{"id":20,"name":"Searched"}]`
		case endpoint == "games" && strings.Contains(body, "where id = ("):
			refreshed = true
			return 200, `[{"id":20,"name":"Searched","summary":"About it."}]`
		}
		return 200, "[]"
	})
	broken := h.epic("a", "broken")
	found := h.epic("b", "searched")
	later := h.epic("c", "unknown later") // in the next batch

	err := h.svc.Pass(t.Context())
	if !errors.Is(err, igdb.ErrUpstream) {
		t.Fatalf("Pass = %v, want the failed search reported", err)
	}
	if h.checkedAt(broken).Valid {
		t.Error("a product whose search failed must stay in the queue")
	}
	if _, _, id := h.gameOf(found); id.Int64 != 20 || !h.checkedAt(found).Valid {
		t.Errorf("found product: igdb %v, checked %v", id, h.checkedAt(found))
	}
	if g, _, _ := h.gameOf(broken); g == 0 {
		t.Error("the product still needs a game by title")
	}
	if !h.checkedAt(later).Valid {
		t.Error("one failing search stopped the following batches")
	}
	if !refreshed || h.count(`SELECT COUNT(*) FROM games WHERE summary = 'About it.'`) != 1 {
		t.Error("metadata was not refreshed")
	}
}

// A stale product whose search keeps failing must not be listed forever.
func TestFailingStaleSearchEndsThePass(t *testing.T) {
	h := newHarness(t)
	h.realIGDB(func(_, body string) (int, string) {
		if strings.HasPrefix(body, "search ") {
			return 500, ""
		}
		return 200, "[]"
	})
	p := h.epic("a", "broken")
	h.exec(`UPDATE store_products SET igdb_checked_at = 1 WHERE id = ?`, p)
	if n, err := h.svc.Backfill(t.Context()); n != 0 || !errors.Is(err, igdb.ErrUpstream) {
		t.Fatalf("Backfill = %d, %v; want 0 and the search error", n, err)
	}
	if got := h.checkedAt(p); got.Int64 != 1 {
		t.Fatalf("checked at %v, want it unchanged", got)
	}
}

func TestMetadataRefreshRunsAfterALookupOutage(t *testing.T) {
	h := newHarness(t)
	h.fake.failLookup = func(int) error { return igdb.ErrUpstream }
	h.steam("1", "Waiting")
	game := h.game("Known", 5)
	h.fake.games[5] = igdb.Game{ID: 5, Name: "Known", Summary: "About it."}
	if err := h.svc.Pass(t.Context()); !errors.Is(err, igdb.ErrUpstream) {
		t.Fatalf("Pass = %v, want the lookup error", err)
	}
	if h.count(`SELECT COUNT(*) FROM games WHERE id = ? AND summary = 'About it.'`, game) != 1 {
		t.Fatal("metadata was not refreshed")
	}
}

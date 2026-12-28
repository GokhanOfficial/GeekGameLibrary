// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/igdb"
)

func TestMetadataPassBackfillsTimeToBeatAndPreservesItOnFailure(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	status, response := http.StatusOK, `[{"game_id":10,"hastily":0,"normally":7200,"completely":-10,"count":4}]`
	var requests []string
	var mu sync.Mutex
	setReply := func(code int, body string) {
		mu.Lock()
		defer mu.Unlock()
		status, response = code, body
	}
	checkRequests := func(want string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if got := strings.Join(requests, ","); got != want {
			t.Fatalf("requests = %q; want %q", got, want)
		}
		requests = nil
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"fake-token","expires_in":3600}`))
	})
	mux.HandleFunc("POST /v4/{endpoint}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		endpoint := r.PathValue("endpoint")
		requests = append(requests, endpoint)
		if endpoint == "game_time_to_beats" {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(response))
			return
		}
		_, _ = w.Write([]byte("[]"))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	h.svc.igdb = igdb.New(igdb.Options{
		ClientID: "fake-id", ClientSecret: "fake-secret", APIBase: server.URL + "/v4",
		TokenURL: server.URL + "/token", Interval: time.Millisecond,
	})

	fresh := h.now.Unix()
	if _, err := h.db.Exec(`INSERT INTO games (id, title, sort_title, normalized_title, created_at, igdb_id, metadata_updated_at, igdb_normalized_title, igdb_rating_count)
		VALUES (1, 'One', 'one', 'one', 0, 10, ?, 'one', 1), (2, 'Two', 'two', 'two', 0, 20, ?, 'two', 1)`, fresh, fresh); err != nil {
		t.Fatal(err)
	}
	check := func(id int64, wantNormally, wantCount, wantChecked, wantMeta int64) {
		t.Helper()
		var hastily, normally, completely, count, checked sql.NullInt64
		var metadata int64
		err := h.db.QueryRow(`SELECT ttb_hastily_s, ttb_normally_s, ttb_completely_s, ttb_count, ttb_checked_at, metadata_updated_at FROM games WHERE id = ?`, id).
			Scan(&hastily, &normally, &completely, &count, &checked, &metadata)
		if err != nil || hastily.Valid || completely.Valid || normally != (sql.NullInt64{Int64: wantNormally, Valid: wantNormally > 0}) ||
			count != (sql.NullInt64{Int64: wantCount, Valid: true}) || checked != (sql.NullInt64{Int64: wantChecked, Valid: true}) || metadata != wantMeta {
			t.Fatalf("game %d: %+v %+v %+v count=%+v checked=%+v metadata=%d, %v", id, hastily, normally, completely, count, checked, metadata, err)
		}
	}
	if err := h.svc.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	checkRequests("game_time_to_beats")
	check(1, 7200, 4, fresh, fresh)
	check(2, 0, 0, fresh, fresh)

	h.now = h.now.Add(MetadataMaxAge + time.Second)
	setReply(http.StatusBadGateway, "")
	if err := h.svc.Pass(ctx); err == nil {
		t.Fatal("expected pass failure on time-to-beat HTTP error")
	}
	// The metadata is stored; only the times keep their value and are asked for again.
	checkRequests("games,game_time_to_beats,game_time_to_beats") // a server error is retried once
	meta := h.now.Unix()
	check(1, 7200, 4, fresh, meta)
	check(2, 0, 0, fresh, meta)

	setReply(http.StatusOK, "[]")
	if err := h.svc.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	checkRequests("game_time_to_beats")
	check(1, 7200, 4, meta, meta)
	check(2, 0, 0, meta, meta)

	if _, err := h.db.Exec(`UPDATE games SET ttb_checked_at = ? WHERE id = 1`, fresh); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(time.Second)
	setReply(http.StatusOK, `[{"game_id":10,"normally":10800,"count":5}]`)
	if err := h.svc.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	checkRequests("game_time_to_beats")
	check(1, 10800, 5, h.now.Unix(), meta)
	check(2, 0, 0, meta, meta)
}

// Games that only wait for completion times must not push those without
// metadata out of the batch: during a completion-time outage they never leave
// the queue.
func TestMetadataDueGamesComeFirst(t *testing.T) {
	h := newHarness(t)
	h.svc.igdb = &noTimes{fakeIGDB: h.fake}
	t1 := h.now.Add(-time.Hour).Unix()
	for i := range 100 {
		h.insertGame("Fresh "+strconv.Itoa(i), int64(1000+i), t1, "fresh")
	}
	h.exec(`UPDATE games SET igdb_rating_count = 1`)
	for i := range 5 {
		id := int64(i + 1)
		h.insertGame("Due "+strconv.Itoa(i), id, h.now.Unix(), "due") // no rating count yet
		h.fake.games[id] = igdb.Game{ID: id, Name: "Due", Summary: "About it."}
	}
	n, err := h.svc.RefreshMetadata(t.Context())
	if n != 5 || !errors.Is(err, errUpstream) {
		t.Fatalf("RefreshMetadata = %d, %v; want 5 and the outage", n, err)
	}
	if len(h.fake.gameReqs) != 1 || len(h.fake.gameReqs[0]) != 5 {
		t.Fatalf("metadata requests = %v, want one with the 5 due games", h.fake.gameReqs)
	}
}

// IGDB knows the Steam AppID of games owned only elsewhere, which SteamGridDB
// answers more reliably than a title.
func TestIGDBSteamAppIDFindsTheBanner(t *testing.T) {
	const byID, byTitle = "https://cdn2.steamgriddb.com/grid/id.png", "https://cdn2.steamgriddb.com/grid/title.png"
	for _, tc := range []struct {
		name, source, known string
		steam               bool // the game also has a Steam product
		appID               string
		wantPending         int64
	}{
		{"new id", "igdb", "", false, "123", 1},
		{"no id", "igdb", "", false, "", 0},
		{"id already known", "igdb", "123", false, "123", 0},
		{"steam product linked", "store", "", true, "123", 0},
		{"has a SteamGridDB banner", "steamgriddb", "", false, "123", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, sg := bannerHarness(t, 0)
			h.fake.disabled = false
			sg.bySteam, sg.byTitle["Example Quest"] = map[string]string{"123": byID}, byTitle
			game := h.game("Example Quest", 5)
			h.place(h.epic("e", "Example Quest"), game, "igdb")
			if tc.steam {
				h.place(h.steam("77", "Example Quest"), game, "igdb")
			}
			h.exec(`UPDATE games SET hero_url = 'https://example.com/old.jpg', hero_source = ?, sgdb_checked_at = ?, igdb_steam_app_id = NULLIF(?, '') WHERE id = ?`,
				tc.source, h.now.Unix(), tc.known, game)
			h.fake.games[5] = igdb.Game{ID: 5, Name: "Example Quest", SteamAppID: tc.appID}
			if _, err := h.svc.RefreshMetadata(t.Context()); err != nil {
				t.Fatal(err)
			}
			if n, err := h.svc.PendingBanners(t.Context()); n != tc.wantPending || err != nil {
				t.Fatalf("PendingBanners = %d, %v; want %d", n, err, tc.wantPending)
			}
			if _, err := h.svc.RefreshBanners(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := h.count(`SELECT COUNT(*) FROM games WHERE hero_url = ? AND hero_source = 'steamgriddb'`, byID); int64(got) != tc.wantPending {
				t.Errorf("%d games with the banner of the AppID, want %d", got, tc.wantPending)
			}
		})
	}
}

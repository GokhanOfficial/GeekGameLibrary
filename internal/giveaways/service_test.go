// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/dbtest"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/imgproxy"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/itad"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/library"
)

func TestRefreshSnapshotSafety(t *testing.T) {
	const affiliate = "https://example.com/claim?x=%2f&ref=ITAD&x=A+B"
	const gameID = "11111111-2222-4333-8444-555555555555"
	const secondGameID = "22222222-3333-4444-8555-666666666666"
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start
	var stage, lookups atomic.Int32
	var lookupFailed atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/lookup/") {
			lookups.Add(1)
			if lookupFailed.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			var batch []string
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil || len(batch) == 0 {
				t.Error("empty or invalid lookup batch")
			}
			ids := map[string][]string{}
			if r.URL.Path == "/lookup/shop/61/id/v1" {
				ids[gameID] = []string{"sub/221", "app/220"}
			}
			_ = json.NewEncoder(w).Encode(ids)
			return
		}
		entry := func(id int64, claim string, expiry *time.Time, game, title string) itad.Giveaway {
			gameType := "game"
			return itad.Giveaway{ID: id, Title: title, URL: claim, Details: "https://example.com/giveaways/1",
				Publish: start, Expiry: expiry, Games: []itad.Game{{ID: game, Title: title, Type: &gameType}}}
		}
		expiry := start.Add(30 * time.Minute)
		switch stage.Load() {
		case 0:
			_ = json.NewEncoder(w).Encode([]itad.Giveaway{
				entry(1, affiliate, nil, gameID, "Changed External Title"),
				entry(2, affiliate, &expiry, secondGameID, "The Example Game!"),
				entry(3, "http://example.com/unsafe", nil, gameID, "Unsafe Game"),
			})
		case 1:
			_, _ = fmt.Fprint(w, "[]")
		case 2:
			http.Error(w, "upstream error body", http.StatusBadGateway)
		case 3:
			_ = json.NewEncoder(w).Encode([]itad.Giveaway{entry(4, affiliate, nil, secondGameID, "The Example Game!")})
		}
	}))
	defer upstream.Close()

	conn := dbtest.Open(t)
	mustExec(t, conn, "INSERT INTO users (id, username, display_name, role, created_at) VALUES (1,'viewer','Viewer','user',1)")
	mustExec(t, conn, "INSERT INTO games (id,title,sort_title,normalized_title,created_at) VALUES (11,'Different Game','Different Game','different game',1),(12,'The Example Game','The Example Game','example game',1),(13,'Wrong Game','Wrong Game','wrong game',1)")
	mustExec(t, conn, "INSERT INTO store_products (store,store_product_id,title,game_id,created_at,updated_at) VALUES ('steam','220','Different Game',11,1,1),('steam','221','Wrong Game',13,1,1)")
	signer := imgproxy.NewSigner(bytes.Repeat([]byte{1}, 32))
	svc := New(Options{DB: conn, Client: itad.New(itad.Options{APIKey: rand.Text(), APIBase: upstream.URL, Interval: time.Nanosecond}),
		Library: library.New(conn, signer, nil), Signer: signer, Now: func() time.Time { return now }})
	refresh := func(expectError bool) {
		t.Helper()
		err := svc.refresh(t.Context())
		if (err != nil) != expectError {
			t.Fatalf("refresh: %v", err)
		}
	}
	list := func(wantIDs ...int64) Response {
		t.Helper()
		got, err := svc.List(t.Context(), 1, library.Scope{}, false)
		if err != nil || len(got.Giveaways) != len(wantIDs) {
			t.Fatalf("list: %+v, %v; want %v", got, err, wantIDs)
		}
		for i, id := range wantIDs {
			if got.Giveaways[i].ID != id {
				t.Fatalf("giveaway %d = %d, want %d", i, got.Giveaways[i].ID, id)
			}
		}
		return got
	}
	stored := func(want int) {
		t.Helper()
		var count int
		if err := conn.QueryRow("SELECT COUNT(*) FROM giveaways").Scan(&count); err != nil || count != want {
			t.Fatalf("stored = %d, %v; want %d", count, err, want)
		}
	}

	refresh(false)
	first := list(2, 1)
	if g := first.Giveaways[1]; g.URL != affiliate || g.Games[0].GameID == nil || *g.Games[0].GameID != 11 {
		t.Fatalf("affiliate or ID lookup mismatch: %+v", g)
	}
	if g := first.Giveaways[0].Games[0]; g.GameID == nil || *g.GameID != 12 {
		t.Fatalf("title fallback did not match: %+v", g)
	}

	stage.Store(1)
	now = start.Add(time.Hour)
	refresh(false)
	afterEmpty := list(1)
	if first.UpdatedAt == nil || afterEmpty.UpdatedAt == nil || *afterEmpty.UpdatedAt != *first.UpdatedAt {
		t.Fatal("empty refresh changed the snapshot timestamp")
	}
	stored(2)
	stage.Store(2)
	refresh(true)
	list(1)
	stored(2)

	stage.Store(3)
	refresh(false)
	list(3)
	stored(3)
	if lookups.Load() != 3 {
		t.Fatalf("lookup was not batched or cached: %d calls", lookups.Load())
	}
	// A transient lookup failure after the cache becomes stale preserves
	// an existing ID match for a giveaway with a different external title.
	stage.Store(0)
	now = start.Add(72 * time.Hour)
	lookupFailed.Store(true)
	refresh(false)
	duringFailure := list(1)
	if g := duringFailure.Giveaways[0].Games[0]; g.GameID == nil || *g.GameID != 11 {
		t.Fatalf("cached ID match lost during lookup failure: %+v", g)
	}

	stage.Store(3)
	lookupFailed.Store(false)
	now = start.Add(73 * time.Hour)
	refresh(false)
	now = start.Add(11 * 24 * time.Hour)
	refresh(false)
	list(3)
	stored(1)
	if lookups.Load() != 10 {
		t.Fatalf("stale lookup was not renewed: %d calls", lookups.Load())
	}
}

func mustExec(t *testing.T, conn *sql.DB, stmt string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(stmt, args...); err != nil {
		t.Fatal(err)
	}
}

func TestITADRateLimitIsRecorded(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer upstream.Close()
	conn := dbtest.Open(t)
	svc := New(Options{DB: conn, Client: itad.New(itad.Options{APIKey: rand.Text(), APIBase: upstream.URL, Interval: time.Nanosecond})})
	if err := svc.refresh(t.Context()); err == nil {
		t.Fatal("a rate-limited refresh reported success")
	}
	var code string
	if err := conn.QueryRow("SELECT last_error FROM giveaway_sync WHERE source = 'itad'").Scan(&code); err != nil || code != "rate_limit" {
		t.Fatalf("last_error = %q, %v; want rate_limit", code, err)
	}
}

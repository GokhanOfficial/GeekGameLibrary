// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/dbtest"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/imgproxy"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/library"
)

func TestSourceHealthAndSnapshotIsolation(t *testing.T) {
	conn := dbtest.Open(t)
	mustExec(t, conn, "INSERT INTO users (id, username, display_name, role, created_at) VALUES (1,'viewer','Viewer','user',1)")
	mustExec(t, conn, "INSERT INTO games (id,title,sort_title,normalized_title,created_at) VALUES (11,'Different Game','Different Game','different game',1),(12,'Example Lunar','Example Lunar','example lunar',1),(13,'Other Platform','Other Platform','example lunar',1)")
	mustExec(t, conn, "INSERT INTO store_products (store,store_product_id,title,game_id,created_at,updated_at) VALUES ('epic','space:item','Different Game',11,1,1),('gog','45','Example Lunar',12,1,1),('steam','46','Other Platform',13,1,1)")
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	first := now.Unix()
	stage := 0
	makeItem := func(title, store string, ids productIDs) Item {
		expires := now.Add(48 * time.Hour)
		return Item{ExternalID: "shared-id", Title: title, RedeemStore: store, URL: "https://example.com/claim",
			DetailsURL: "https://example.com/details", Published: now, Expires: &expires,
			Games: []ItemGame{{Title: title, IDs: ids}}}
	}
	epic := testSource{sourceEpic, func(context.Context) ([]Item, error) {
		switch stage {
		case 1:
			return nil, errors.New("sanitized fixture failure")
		case 2:
			return nil, nil
		default:
			return []Item{makeItem("Epic Name", sourceEpic, productIDs{sourceEpic: {"space:item"}})}, nil
		}
	}}
	luna := testSource{sourceLuna, func(context.Context) ([]Item, error) {
		title := "Luna Name"
		store := sourceEpic
		if stage > 0 {
			title, store = "Example Lunar", "gog"
		}
		item := makeItem(title, store, nil)
		item.Requires = "prime"
		if stage == 0 {
			item.Games[0].IDs = productIDs{sourceEpic: {"space:item"}}
		}
		return []Item{item}, nil
	}}
	signer := imgproxy.NewSigner(bytes.Repeat([]byte{1}, 32))
	svc := New(Options{DB: conn, Sources: []Source{luna, epic}, Library: library.New(conn, signer, nil), Signer: signer, Now: func() time.Time { return now }})
	read := func() Response {
		t.Helper()
		got, err := svc.List(t.Context(), 1, library.Scope{}, false)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if err := svc.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	initial := read()
	if initial.UnownedCount != 1 || len(initial.Giveaways) != 1 || initial.Giveaways[0].Source != sourceEpic ||
		initial.Giveaways[0].Games[0].GameID == nil || *initial.Giveaways[0].Games[0].GameID != 11 {
		t.Fatalf("priority or exact ownership match wrong: %+v", initial)
	}
	for stage = 1; stage <= 2; stage++ {
		now = now.Add(time.Hour)
		if stage == 2 {
			mustExec(t, conn, "INSERT INTO store_products (store,store_product_id,title,game_id,created_at,updated_at) VALUES ('gog','46','Other Platform',13,1,1)")
		}
		if err := svc.refresh(t.Context()); (err != nil) != (stage == 1) {
			t.Fatalf("stage %d refresh = %v", stage, err)
		}
		got := read()
		if got.UnownedCount != 2 || len(got.Giveaways) != 2 || got.UpdatedAt == nil || *got.UpdatedAt != now.Unix() {
			t.Fatalf("stage %d lost a snapshot: %+v", stage, got)
		}
		if len(got.Sources) != 3 || got.Sources[0].Enabled || got.Sources[0].OK ||
			got.Sources[1].ID != sourceEpic || !got.Sources[1].Enabled || got.Sources[1].OK ||
			got.Sources[1].UpdatedAt == nil || *got.Sources[1].UpdatedAt != first ||
			got.Sources[2].ID != sourceLuna || !got.Sources[2].OK || got.Sources[2].UpdatedAt == nil || *got.Sources[2].UpdatedAt != now.Unix() {
			t.Fatalf("stage %d wrong source status: %+v", stage, got.Sources)
		}
		lunar := got.Giveaways[1]
		if lunar.Source != sourceLuna {
			t.Fatalf("missing Luna giveaway: %+v", lunar)
		}
		match := lunar.Games[0].GameID
		if stage == 1 && (match == nil || *match != 12) {
			t.Fatalf("Luna matching ignored redemption store: %+v", lunar)
		}
		if stage == 2 && match != nil {
			t.Fatalf("Luna matched an ambiguous title: %+v", lunar)
		}
	}
}

func TestDedupUsesStoreProductBeforeTitle(t *testing.T) {
	for _, tc := range []struct {
		name, epicID, itadID, itadStore string
		itadStart                       int64
		want                            int
	}{
		{"title fallback", "folder:item", "", "epic", 10, 1},
		{"same product", "folder:item", "folder:item", "epic", 10, 1},
		{"distinct products", "folder:item", "folder:other", "epic", 10, 2},
		{"distinct stores", "folder:item", "", "gog", 10, 2},
		{"disjoint windows", "folder:item", "folder:item", "epic", 20, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []sqlc.Giveaway{
				{ID: 1, Source: sourceITAD, RedeemStore: nonempty(tc.itadStore), PublishedAt: tc.itadStart},
				{ID: 2, Source: sourceEpic, RedeemStore: nonempty("epic"), PublishedAt: 5, ExpiresAt: unixTime(time.Unix(20, 0))},
			}
			storeIDs := "{}"
			if tc.itadID != "" {
				storeIDs = fmt.Sprintf(`{"epic":[%q]}`, tc.itadID)
			}
			games := []sqlc.GiveawayGame{
				{GiveawayID: 1, Title: "The Example Game!", StoreIds: storeIDs},
				{GiveawayID: 2, Title: "Example Game", StoreIds: fmt.Sprintf(`{"epic":[%q]}`, tc.epicID)},
			}
			got, _, err := deduplicate(rows, games)
			if err != nil || len(got) != tc.want || tc.want == 1 && got[0].Source != sourceEpic {
				t.Fatalf("deduplicate = %+v, %v", got, err)
			}
		})
	}
}

func TestDedupPrefersLunaOverITAD(t *testing.T) {
	rows := []sqlc.Giveaway{
		{ID: 1, Source: sourceITAD, RedeemStore: nonempty("gog"), PublishedAt: 1},
		{ID: 2, Source: sourceLuna, RedeemStore: nonempty("gog"), PublishedAt: 1, Requires: nonempty("prime")},
	}
	games := []sqlc.GiveawayGame{
		{GiveawayID: 1, Title: "Example Game", StoreIds: `{"gog":["15"]}`},
		{GiveawayID: 2, Title: "Example Game", StoreIds: "{}"},
	}
	got, _, err := deduplicate(rows, games)
	if err != nil || len(got) != 1 || got[0].Source != sourceLuna {
		t.Fatalf("deduplicate = %+v, %v", got, err)
	}
}

// Prime giveaways are often redeemed on GOG or Epic. ITAD only names the shop
// that gives them away, Luna also the store that redeems them.
func TestDedupPrimeGiveawaysAcrossRedeemStores(t *testing.T) {
	const prime = "amazon"
	for _, tc := range []struct {
		name                            string
		lunaRedeem, itadShop, itadTitle string
		itadStart                       int64
		want                            int
	}{
		{"redeemed on GOG", "gog", prime, "The Example Game", 10, 1},
		{"redeemed on Epic", "epic", prime, "Example Game", 10, 1},
		{"unknown redemption store", "", prime, "Example Game", 10, 1},
		{"another game", "gog", prime, "Other Game", 10, 2},
		{"disjoint windows", "gog", prime, "Example Game", 30, 2},
		{"another shop", "gog", "steam", "Example Game", 10, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []sqlc.Giveaway{
				{ID: 1, Source: sourceITAD, ShopStore: nonempty(tc.itadShop), RedeemStore: nonempty(tc.itadShop), PublishedAt: tc.itadStart},
				{ID: 2, Source: sourceLuna, ShopStore: nonempty(prime), RedeemStore: nonempty(tc.lunaRedeem), PublishedAt: 5, ExpiresAt: unixTime(time.Unix(20, 0))},
			}
			games := []sqlc.GiveawayGame{
				{GiveawayID: 1, Title: tc.itadTitle, StoreIds: `{"gog":["15"]}`},
				{GiveawayID: 2, Title: "Example Game", StoreIds: "{}"},
			}
			got, gotGames, err := deduplicate(rows, games)
			if err != nil || len(got) != tc.want || len(gotGames) != tc.want || tc.want == 1 && got[0].Source != sourceLuna {
				t.Fatalf("deduplicate = %+v, %v", got, err)
			}
		})
	}
}

func TestPrimeGiveawayFromTwoSourcesIsListedOnce(t *testing.T) {
	conn := dbtest.Open(t)
	mustExec(t, conn, "INSERT INTO users (id, username, display_name, role, created_at) VALUES (1,'viewer','Viewer','user',1)")
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	source := func(name, shopStore, redeemStore string) Source {
		return testSource{name, func(context.Context) ([]Item, error) {
			expires := now.Add(48 * time.Hour)
			return []Item{{ExternalID: "1", Title: "Example Game", ShopName: "Prime Gaming", ShopStore: shopStore, RedeemStore: redeemStore,
				URL: "https://example.com/claim", DetailsURL: "https://example.com/details", Published: now, Expires: &expires,
				Games: []ItemGame{{Title: "Example Game"}}}}, nil
		}}
	}
	store := shopStore(1, "Prime Gaming")
	signer := imgproxy.NewSigner(bytes.Repeat([]byte{1}, 32))
	svc := New(Options{DB: conn, Sources: []Source{source(sourceITAD, store, store), source(sourceLuna, "amazon", "gog")},
		Library: library.New(conn, signer, nil), Signer: signer, Now: func() time.Time { return now }})
	if err := svc.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := svc.List(t.Context(), 1, library.Scope{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.UnownedCount != 1 || len(got.Giveaways) != 1 || got.Giveaways[0].Source != sourceLuna {
		t.Fatalf("unowned %d, giveaways %+v; want the Luna one only", got.UnownedCount, got.Giveaways)
	}
}

func TestEpicTitleFallbackAndReadTimeResolution(t *testing.T) {
	conn := dbtest.Open(t)
	mustExec(t, conn, "INSERT INTO users (id, username, display_name, role, created_at) VALUES (1,'alice','Alice','user',1),(2,'bob','Bob','user',1)")
	mustExec(t, conn, "INSERT INTO groups (id, name, created_by, created_at) VALUES (1,'Friends',1,1)")
	mustExec(t, conn, "INSERT INTO group_members (group_id, user_id, role, joined_at) VALUES (1,1,'owner',1),(1,2,'member',2)")
	mustExec(t, conn, "INSERT INTO store_accounts (id, user_id, store, external_id, display_name, next_sync_at, created_at) VALUES (1,1,'epic','e-1','Alice',1,1),(2,2,'epic','e-2','Bob',1,1),(3,1,'steam','s-1','Alice',1,1)")

	now := time.Date(2026, 12, 11, 4, 0, 0, 0, time.UTC)
	expires := now.Add(6 * 24 * time.Hour)
	epic := testSource{sourceEpic, func(context.Context) ([]Item, error) {
		return []Item{
			{
				ExternalID:  "vault-offer-1",
				Title:       "Example Pirates Deluxe Edition",
				ShopName:    "Epic Games Store",
				ShopStore:   sourceEpic,
				RedeemStore: sourceEpic,
				URL:         "https://example.com/epic/pirates",
				DetailsURL:  "https://example.com/epic/pirates",
				Published:   now.Add(-time.Hour),
				Expires:     &expires,
				Games: []ItemGame{{
					Title: "Example Pirates Deluxe Edition",
					IDs:   productIDs{sourceEpic: {"vault-ns:placeholder-item"}},
				}},
			},
			{
				ExternalID:  "cross-store-offer",
				Title:       "Cross Store Adventure Deluxe Edition",
				ShopName:    "Epic Games Store",
				ShopStore:   sourceEpic,
				RedeemStore: sourceEpic,
				URL:         "https://example.com/epic/cross",
				DetailsURL:  "https://example.com/epic/cross",
				Published:   now.Add(-time.Hour),
				Expires:     &expires,
				Games: []ItemGame{{
					Title: "Cross Store Adventure Deluxe Edition",
					IDs:   productIDs{sourceEpic: {"other-ns:other-item"}},
				}},
			},
		}, nil
	}}
	signer := imgproxy.NewSigner(bytes.Repeat([]byte{1}, 32))
	svc := New(Options{DB: conn, Sources: []Source{epic}, Library: library.New(conn, signer, nil), Signer: signer, Now: func() time.Time { return now }})
	scope := library.Scope{Group: true, GroupID: 1}

	// Refresh before anyone owns the games: stored game_id is NULL.
	if err := svc.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	before, err := svc.List(t.Context(), 1, scope, false)
	if err != nil {
		t.Fatal(err)
	}
	if before.UnownedCount != 2 || before.Giveaways[0].Games[0].OwnedByMe || len(before.Giveaways[0].Games[0].Owners) != 0 {
		t.Fatalf("before sync = %+v", before)
	}

	// Both members claim and sync the Epic game (base title with trademark symbol,
	// different catalog item ID than the vaulted promo offer). Also add a second
	// unmerged Steam game with the same normalized title to ensure Epic store-scoped
	// title matching picks the Epic game instead of treating it as ambiguous.
	mustExec(t, conn, "INSERT INTO games (id,title,sort_title,normalized_title,created_at) VALUES (20,'EXAMPLE PIRATES™','EXAMPLE PIRATES™','example pirates',1),(21,'Example Pirates Steam','Example Pirates Steam','example pirates',1),(22,'Cross Store Adventure','Cross Store Adventure','cross store adventure',1)")
	mustExec(t, conn, "INSERT INTO store_products (id,store,store_product_id,title,game_id,created_at,updated_at) VALUES (100,'epic','real-ns:real-item','EXAMPLE PIRATES™',20,1,1),(101,'steam','999','Example Pirates Steam',21,1,1),(102,'steam','1000','Cross Store Adventure',22,1,1)")
	mustExec(t, conn, "INSERT INTO ownerships (account_id,product_id,first_seen_at,last_seen_at) VALUES (1,100,10,10),(2,100,11,11),(3,102,10,10)")

	// Without another giveaway refresh, List must resolve the newly synced games immediately.
	after, err := svc.List(t.Context(), 1, scope, false)
	if err != nil {
		t.Fatal(err)
	}
	if after.UnownedCount != 0 {
		t.Fatalf("after sync UnownedCount = %d, want 0: %+v", after.UnownedCount, after.Giveaways)
	}
	pirates := after.Giveaways[0].Games[0]
	if pirates.GameID == nil || *pirates.GameID != 20 || !pirates.OwnedByMe || len(pirates.Owners) != 2 {
		t.Fatalf("pirates = %+v", pirates)
	}
	cross := after.Giveaways[1].Games[0]
	if cross.GameID == nil || *cross.GameID != 22 || !cross.OwnedByMe || len(cross.Owners) != 1 {
		t.Fatalf("cross-store = %+v", cross)
	}

	// Ambiguous Epic titles (two Epic games with the same normalized title) stay unmatched.
	mustExec(t, conn, "INSERT INTO store_products (id,store,store_product_id,title,game_id,created_at,updated_at) VALUES (103,'epic','other-real:item','Example Pirates Duplicate',21,1,1)")
	if err := svc.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	ambig, err := svc.List(t.Context(), 1, scope, false)
	if err != nil {
		t.Fatal(err)
	}
	if ambig.Giveaways[0].Games[0].GameID != nil || ambig.UnownedCount != 1 {
		t.Fatalf("ambiguous Epic title should not match: %+v", ambig.Giveaways[0].Games[0])
	}
}

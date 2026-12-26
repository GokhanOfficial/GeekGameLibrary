// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/giveaways"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/itad"
)

func TestGiveawaysUnconfigured(t *testing.T) {
	e := newStoreEnv(t)
	status, header, raw := e.admin.raw("GET", "/api/v1/giveaways", nil)
	if got := header.Get("Cache-Control"); got != "private, no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	want := `{"configured":false,"updatedAt":null,"refreshing":false,"unownedCount":0,"giveaways":[],"sources":[{"id":"itad","enabled":false,"updatedAt":null,"ok":false,"nextSwitchAt":null},{"id":"epic","enabled":false,"updatedAt":null,"ok":false,"nextSwitchAt":null},{"id":"amazon_luna","enabled":false,"updatedAt":null,"ok":false,"nextSwitchAt":null}]}`
	if status != 200 || strings.TrimSpace(string(raw)) != want {
		t.Fatalf("unconfigured giveaways = %d %s", status, raw)
	}
	for _, scope := range []string{"unknown", "group-999"} {
		if status, _, _ := e.admin.raw("GET", "/api/v1/giveaways?scope="+scope, nil); status != 404 {
			t.Fatalf("unconfigured scope %s = %d", scope, status)
		}
	}
	guest := newClient(t, e.srv)
	if status, _, _ := guest.raw("GET", "/api/v1/giveaways", nil); status != 401 {
		t.Fatalf("guest giveaways = %d", status)
	}
	if status, body, _ := e.admin.call("POST", "/api/v1/admin/giveaways/refresh", nil); status != 200 || body["configured"] != false || body["queued"] != false {
		t.Fatalf("unconfigured refresh = %d %v", status, body)
	}
}

func TestGiveawaysOwnershipByScope(t *testing.T) {
	e := newStoreEnvWithITAD(t, itad.New(itad.Options{APIKey: rand.Text()}))
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := e.db.Exec(statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO users (id,username,display_name,created_at,disabled_at) VALUES (10,'disabled','Disabled',1,1)")
	exec("INSERT INTO groups (id,name,created_by,created_at) VALUES (1,'Friends',?,1),(2,'Separate',?,1)", e.adminID, e.bobID)
	exec("INSERT INTO group_members (group_id,user_id,role,joined_at) VALUES (1,?,'owner',1),(1,?,'member',2),(1,10,'member',3),(2,?,'owner',1)", e.adminID, e.bobID, e.bobID)
	exec("INSERT INTO games (id,title,sort_title,normalized_title,created_at) VALUES (1,'First','First','first',1),(2,'Second','Second','second',1),(3,'Third','Third','third',1)")
	exec("INSERT INTO store_accounts (id,user_id,store,external_id,display_name,next_sync_at,created_at) VALUES (1,?,'steam','a','A',1,1),(2,?,'steam','b','B',1,1),(3,10,'steam','c','C',1,1)", e.adminID, e.bobID)
	exec("INSERT INTO store_products (id,store,store_product_id,title,game_id,created_at,updated_at) VALUES (1,'steam','10','First',1,1,1),(2,'steam','20','Second',2,1,1),(3,'steam','30','Third',3,1,1)")
	exec("INSERT INTO ownerships (account_id,product_id,first_seen_at,last_seen_at,missing_since) VALUES (1,1,1,1,NULL),(2,1,1,1,NULL),(3,1,1,1,NULL),(1,2,1,1,2),(2,2,1,1,NULL),(2,3,1,1,NULL)")
	exec("INSERT INTO hidden_games (user_id,game_id,created_at) VALUES (?,1,1),(?,3,1)", e.adminID, e.bobID)
	exec("INSERT INTO giveaways (id,source,external_id,title,shop_id,shop_name,shop_store,url,details_url,is_mature,published_at,last_seen_at) VALUES (1,'itad','1','First',61,'Steam','steam','https://example.com/a','https://example.com/b',0,10,20),(2,'itad','2','Second',NULL,'',NULL,'https://example.com/a','https://example.com/b',1,11,20)")
	exec("INSERT INTO giveaway_games (giveaway_id,position,itad_game_id,title,game_type,drm_free,boxart_url,banner_url,game_id) VALUES (1,0,'11111111-2222-4333-8444-555555555555','First','game',0,'https://assets.isthereanydeal.com/example.jpg','','1'),(2,0,'22222222-3333-4444-8555-666666666666','Second',NULL,0,'','','2'),(2,1,'33333333-4444-4555-8666-777777777777','Third','game',0,'','','3')")
	exec("INSERT INTO giveaway_sync (source,updated_at) VALUES ('itad',20)")

	read := func(query string) giveaways.Response {
		t.Helper()
		status, _, raw := e.admin.raw("GET", "/api/v1/giveaways?"+query, nil)
		var out giveaways.Response
		if err := json.Unmarshal(raw, &out); status != 200 || err != nil {
			t.Fatalf("%s = %d %s", query, status, raw)
		}
		return out
	}
	personal := read("scope=me")
	if !personal.Configured || personal.UpdatedAt == nil || *personal.UpdatedAt != 20 || personal.UnownedCount != 0 || len(personal.Giveaways) != 1 {
		t.Fatalf("unexpected personal list: %+v", personal)
	}
	first := personal.Giveaways[0]
	if first.Shop == nil || first.Shop.Store == nil || *first.Shop.Store != "steam" || len(first.Games) != 1 {
		t.Fatalf("unexpected giveaway: %+v", first)
	}
	if g := first.Games[0]; !g.OwnedByMe || len(g.Owners) != 1 || g.Owners[0].UserID != e.adminID || g.Boxart == nil || !strings.HasPrefix(*g.Boxart, "/img/") {
		t.Fatalf("personal ownership or artwork: %+v", g)
	}
	group := read("scope=group-1&mature=1")
	if group.UnownedCount != 1 || len(group.Giveaways) != 2 || group.Giveaways[0].ID != 2 || group.Giveaways[0].Shop != nil {
		t.Fatalf("unexpected group list: %+v", group)
	}
	if games := group.Giveaways[0].Games; len(games) != 2 || games[0].OwnedByMe || games[0].Type != nil || len(games[0].Owners) != 1 ||
		games[0].Owners[0].UserID != e.bobID || games[1].OwnedByMe || len(games[1].Owners) != 0 || games[1].Owners == nil {
		t.Fatalf("missing and hidden group ownership: %+v", games)
	}
	if g := group.Giveaways[1].Games[0]; !g.OwnedByMe || len(g.Owners) != 1 || g.Owners[0].UserID != e.bobID {
		t.Fatalf("viewer-hidden game or disabled member leaked into group owners: %+v", g)
	}
	if status, _, _ := e.admin.raw("GET", "/api/v1/giveaways?scope=group-2", nil); status != 404 {
		t.Fatalf("nonmember scope = %d", status)
	}
	if status, _, _ := e.admin.raw("GET", "/api/v1/giveaways?mature=2", nil); status != 400 {
		t.Fatalf("invalid mature flag = %d", status)
	}
}

func TestAdminRefreshGiveaways(t *testing.T) {
	e := newStoreEnvWithITAD(t, itad.New(itad.Options{APIKey: rand.Text()}))
	const path = "/api/v1/admin/giveaways/refresh"
	if status, _, _ := e.bob.call("POST", path, nil); status != 403 {
		t.Fatalf("member refresh = %d", status)
	}
	if status, _, _ := e.admin.raw("POST", path, nil, auth.CSRFHeader, ""); status != 403 {
		t.Fatalf("refresh with missing CSRF = %d", status)
	}
	for _, queued := range []bool{true, false} {
		status, _, raw := e.admin.raw("POST", path, nil)
		if status != 200 || strings.TrimSpace(string(raw)) != fmt.Sprintf(`{"configured":true,"queued":%t}`, queued) {
			t.Fatalf("admin refresh = %d %s", status, raw)
		}
	}
}

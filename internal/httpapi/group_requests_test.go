// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"database/sql"
	"testing"
)

func newLibraryWorld(t *testing.T) (*world, *sql.DB) {
	t.Helper()
	srv, conn := newTestServerOpts(t, testDist, "", testOpts{withLibrary: true})
	admin := newClient(t, srv)
	st, body, _ := admin.call("POST", "/api/v1/setup", map[string]string{
		"username": "admin", "displayName": "Admin", "password": "password-123",
	})
	if st != 201 {
		t.Fatalf("setup = %d %v", st, body)
	}
	return &world{t: t, srv: srv, admin: admin}, conn
}

func seedOwnedGame(t *testing.T, conn *sql.DB, ownerUserID int64, storeExtID, title string) {
	t.Helper()
	res, err := conn.Exec(
		`INSERT INTO store_accounts (user_id, store, external_id, display_name, next_sync_at, created_at)
		 VALUES (?, 'steam', ?, ?, 0, 1)`,
		ownerUserID, storeExtID, storeExtID,
	)
	if err != nil {
		t.Fatal(err)
	}
	acctID, _ := res.LastInsertId()

	res, err = conn.Exec(
		`INSERT INTO games (title, sort_title, normalized_title, created_at) VALUES (?, ?, ?, 1)`,
		title, title, title,
	)
	if err != nil {
		t.Fatal(err)
	}
	gameID, _ := res.LastInsertId()

	res, err = conn.Exec(
		`INSERT INTO store_products (store, store_product_id, title, game_id, created_at, updated_at)
		 VALUES ('steam', ?, ?, ?, 1, 1)`,
		"app-"+storeExtID, title, gameID,
	)
	if err != nil {
		t.Fatal(err)
	}
	prodID, _ := res.LastInsertId()

	if _, err := conn.Exec(
		`INSERT INTO ownerships (account_id, product_id, first_seen_at, last_seen_at) VALUES (?, ?, 1, 1)`,
		acctID, prodID,
	); err != nil {
		t.Fatal(err)
	}
}

func groupLibraryTitles(t *testing.T, c *client, groupID string) []string {
	t.Helper()
	st, body, _ := c.call("GET", "/api/v1/libraries/group-"+groupID, nil)
	if st != 200 {
		t.Fatalf("GET group library = %d %v", st, body)
	}
	games := body["games"].([]any)
	out := make([]string, 0, len(games))
	for _, g := range games {
		out = append(out, g.(map[string]any)["title"].(string))
	}
	return out
}

func TestGroupJoinRequestPrivacyAndConsentOverHTTP(t *testing.T) {
	w, conn := newLibraryWorld(t)
	alice := w.newUser("alice")
	bob := w.newUser("bob")
	carol := w.newUser("carol")
	eve := w.newUser("eve")

	seedOwnedGame(t, conn, mustInt(t, userID(t, alice)), "steam-alice", "Alice Game")
	seedOwnedGame(t, conn, mustInt(t, userID(t, bob)), "steam-bob", "Bob Secret Game")
	seedOwnedGame(t, conn, mustInt(t, userID(t, carol)), "steam-carol", "Carol Secret Game")

	gid := w.newGroup(alice, "Friday")

	// 1. Sending a request by username MUST NOT add target or expose their library.
	st, body, _ := alice.call("POST", "/api/v1/groups/"+gid+"/members", map[string]string{"username": "bob"})
	if st != 202 || body["status"] != "sent" || len(body) != 1 {
		t.Fatalf("send request = %d %v", st, body)
	}
	if titles := groupLibraryTitles(t, alice, gid); len(titles) != 1 || titles[0] != "Alice Game" {
		t.Fatalf("bob's library exposed before acceptance: %v", titles)
	}
	if st, _, _ := bob.call("GET", "/api/v1/libraries/group-"+gid, nil); st != 404 {
		t.Fatalf("bob accessed group library before accepting: %d", st)
	}
	if defaultGroup(t, bob) != nil {
		t.Fatal("bob's default group set before accepting")
	}

	// 2. Owner and third party cannot accept or decline bob's pending request.
	st, body, _ = bob.call("GET", "/api/v1/group-requests", nil)
	if st != 200 {
		t.Fatalf("bob list requests = %d %v", st, body)
	}
	reqs := body["requests"].([]any)
	if len(reqs) != 1 {
		t.Fatalf("bob requests = %v", reqs)
	}
	reqObj := reqs[0].(map[string]any)
	inviter := reqObj["invitedBy"].(map[string]any)
	if reqObj["groupName"] != "Friday" || id2(reqObj["groupId"]) != gid || inviter["displayName"] != "Alice" {
		t.Fatalf("unexpected request payload: %v", reqObj)
	}
	bobReqID := id(reqObj)

	for _, actor := range []*client{alice, eve} {
		if st, resp, _ := actor.call("POST", "/api/v1/group-requests/"+bobReqID+"/accept", nil); st != 404 || errCode(resp) != "not_found" {
			t.Fatalf("unauthorized accept = %d %v", st, resp)
		}
		if st, resp, _ := actor.call("POST", "/api/v1/group-requests/"+bobReqID+"/decline", nil); st != 404 || errCode(resp) != "not_found" {
			t.Fatalf("unauthorized decline = %d %v", st, resp)
		}
	}

	// CSRF header is enforced on accept and decline.
	if st, resp, _ := bob.call("POST", "/api/v1/group-requests/"+bobReqID+"/accept", nil, "X-CSRF-Token", ""); st != 403 || errCode(resp) != "csrf_invalid" {
		t.Fatalf("accept without csrf = %d %v", st, resp)
	}
	if st, resp, _ := bob.call("POST", "/api/v1/group-requests/"+bobReqID+"/decline", nil, "X-CSRF-Token", ""); st != 403 || errCode(resp) != "csrf_invalid" {
		t.Fatalf("decline without csrf = %d %v", st, resp)
	}

	// 3. Target accepts: joins group, sets default group, exposes library, deletes request.
	st, body, _ = bob.call("POST", "/api/v1/group-requests/"+bobReqID+"/accept", nil)
	if st != 200 {
		t.Fatalf("bob accept = %d %v", st, body)
	}
	joinedGroup := body["group"].(map[string]any)
	if id(joinedGroup) != gid || joinedGroup["name"] != "Friday" || joinedGroup["role"] != "member" || joinedGroup["memberCount"] != float64(2) {
		t.Fatalf("joined group summary = %v", joinedGroup)
	}
	if id2(defaultGroup(t, bob)) != gid {
		t.Fatalf("bob default group = %v, want %s", defaultGroup(t, bob), gid)
	}
	if titles := groupLibraryTitles(t, alice, gid); len(titles) != 2 {
		t.Fatalf("bob's library not visible after accept: %v", titles)
	}
	if _, resp, _ := bob.call("GET", "/api/v1/group-requests", nil); len(resp["requests"].([]any)) != 0 {
		t.Fatalf("bob requests not cleared after accept: %v", resp)
	}

	// 4. Target declines: request deleted, not joined, library never exposed.
	if st, _, _ := alice.call("POST", "/api/v1/groups/"+gid+"/members", map[string]string{"username": "carol"}); st != 202 {
		t.Fatalf("send carol = %d", st)
	}
	_, body, _ = carol.call("GET", "/api/v1/group-requests", nil)
	carolReqID := id(body["requests"].([]any)[0].(map[string]any))
	if st, _, _ := carol.call("POST", "/api/v1/group-requests/"+carolReqID+"/decline", nil); st != 204 {
		t.Fatalf("carol decline = %d", st)
	}
	if _, resp, _ := carol.call("GET", "/api/v1/group-requests", nil); len(resp["requests"].([]any)) != 0 {
		t.Fatalf("carol requests not cleared after decline: %v", resp)
	}
	if st, _, _ := carol.call("GET", "/api/v1/groups/"+gid, nil); st != 404 {
		t.Fatalf("carol became member after decline: %d", st)
	}
	if titles := groupLibraryTitles(t, alice, gid); len(titles) != 2 {
		t.Fatalf("carol's library leaked after decline: %v", titles)
	}
}

func TestGroupJoinRequestAntiEnumerationOverHTTP(t *testing.T) {
	w := newWorld(t)
	alice := w.newUser("alice")
	bob := w.newUser("bob")
	_ = w.newUser("carol")
	disabled := w.newUser("disabled")
	if st, _, _ := w.admin.call("PATCH", "/api/v1/admin/users/"+userID(t, disabled), map[string]any{"disabled": true}); st != 200 {
		t.Fatal("disable user failed")
	}

	gid := w.newGroup(alice, "Crew")
	w.addMember(alice, bob, gid, "bob")

	// Malformed usernames still return 400 validation errors.
	for _, tc := range []struct {
		username string
		code     string
	}{
		{"", "username_length"},
		{"  ", "username_length"},
		{"ab", "username_length"},
		{"bad name!", "username_chars"},
	} {
		st, body, _ := alice.call("POST", "/api/v1/groups/"+gid+"/members", map[string]string{"username": tc.username})
		if st != 400 || errCode(body) != tc.code {
			t.Fatalf("username %q = %d %v, want 400 %s", tc.username, st, body, tc.code)
		}
	}

	// Existing user, duplicate pending, nonexistent, disabled, already-member and self
	// MUST return the exact same 202 {"status":"sent"} payload.
	for _, u := range []string{"carol", "carol", "nobody", "disabled", "bob", "alice"} {
		st, body, _ := alice.call("POST", "/api/v1/groups/"+gid+"/members", map[string]string{"username": u})
		if st != 202 || toJSON(body) != `{"status":"sent"}` {
			t.Fatalf("username %q = %d %s, want 202 {\"status\":\"sent\"}", u, st, toJSON(body))
		}
	}
	// Non-owner member gets 403, outsider gets 404.
	if st, body, _ := bob.call("POST", "/api/v1/groups/"+gid+"/members", map[string]string{"username": "carol"}); st != 403 || errCode(body) != "forbidden" {
		t.Fatalf("member invite = %d %v", st, body)
	}
}

func TestGroupJoinRequestRevokedOnTransferDisableAndInviteLinkJoin(t *testing.T) {
	w := newWorld(t)
	alice := w.newUser("alice")
	bob := w.newUser("bob")
	carol := w.newUser("carol")
	dave := w.newUser("dave")

	// Ownership transfer invalidates pending requests for that group.
	g1 := w.newGroup(alice, "TransferGroup")
	w.addMember(alice, bob, g1, "bob")
	if st, _, _ := alice.call("POST", "/api/v1/groups/"+g1+"/members", map[string]string{"username": "carol"}); st != 202 {
		t.Fatal("send to carol")
	}
	_, body, _ := carol.call("GET", "/api/v1/group-requests", nil)
	req1 := id(body["requests"].([]any)[0].(map[string]any))

	if st, _, _ := alice.call("POST", "/api/v1/groups/"+g1+"/owner", map[string]int64{"userId": mustInt(t, userID(t, bob))}); st != 200 {
		t.Fatal("transfer owner")
	}
	if _, resp, _ := carol.call("GET", "/api/v1/group-requests", nil); len(resp["requests"].([]any)) != 0 {
		t.Fatalf("request survived ownership transfer: %v", resp)
	}
	if st, _, _ := carol.call("POST", "/api/v1/group-requests/"+req1+"/accept", nil); st != 404 {
		t.Fatalf("accepted request after transfer: %d", st)
	}

	// Disabling inviter deletes pending requests they sent.
	g2 := w.newGroup(alice, "DisableGroup")
	if st, _, _ := alice.call("POST", "/api/v1/groups/"+g2+"/members", map[string]string{"username": "carol"}); st != 202 {
		t.Fatal("send to carol for g2")
	}
	_, body, _ = carol.call("GET", "/api/v1/group-requests", nil)
	req2 := id(body["requests"].([]any)[0].(map[string]any))
	if st, _, _ := w.admin.call("PATCH", "/api/v1/admin/users/"+userID(t, alice), map[string]any{"disabled": true}); st != 200 {
		t.Fatal("disable alice")
	}
	if _, resp, _ := carol.call("GET", "/api/v1/group-requests", nil); len(resp["requests"].([]any)) != 0 {
		t.Fatalf("request survived disabling inviter: %v", resp)
	}
	if st, _, _ := carol.call("POST", "/api/v1/group-requests/"+req2+"/accept", nil); st != 404 {
		t.Fatalf("accepted request after inviter disabled: %d", st)
	}

	// Joining via group invite link cleans up any redundant pending join request.
	g3 := w.newGroup(bob, "LinkGroup")
	if st, _, _ := bob.call("POST", "/api/v1/groups/"+g3+"/members", map[string]string{"username": "dave"}); st != 202 {
		t.Fatal("send to dave")
	}
	_, invBody, _ := bob.call("POST", "/api/v1/groups/"+g3+"/invites", map[string]int{"maxUses": 2, "expiresInHours": 24})
	tok := inviteToken(t, invBody)
	if st, resp, _ := dave.call("POST", "/api/v1/invites/"+tok+"/accept", nil); st != 200 {
		t.Fatalf("invite link accept = %d %v", st, resp)
	}
	if _, resp, _ := dave.call("GET", "/api/v1/group-requests", nil); len(resp["requests"].([]any)) != 0 {
		t.Fatalf("pending request survived group invite link accept: %v", resp)
	}
}

func TestPendingInboxCapOverHTTP(t *testing.T) {
	w := newWorld(t)
	alice, bob := w.newUser("alice"), w.newUser("bob")
	var gid string
	for range 21 {
		gid = w.newGroup(alice, "Crew")
		st, body, _ := alice.call("POST", "/api/v1/groups/"+gid+"/members", map[string]string{"username": "bob"})
		if st != 202 || toJSON(body) != `{"status":"sent"}` {
			t.Fatalf("send: %d %v", st, body)
		}
	}
	st, body, _ := bob.call("GET", "/api/v1/group-requests", nil)
	if st != 200 || len(body["requests"].([]any)) != 20 {
		t.Fatalf("inbox: %d, want 20 requests", st)
	}
	for _, req := range body["requests"].([]any) {
		if id2(req.(map[string]any)["groupId"]) == gid {
			t.Fatal("21st request displaced an existing one")
		}
	}
}

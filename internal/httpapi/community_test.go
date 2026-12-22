// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos/kratostest"
)

// world is a test instance with an admin and helpers to add users via invites.
type world struct {
	t      *testing.T
	srv    *httptest.Server
	kratos *kratostest.Server
	admin  *client
}

func newWorld(t *testing.T) *world {
	t.Helper()
	k := kratostest.New(t)
	srv, _ := newTestServerOpts(t, testDist, "", testOpts{kratos: k})
	return &world{t: t, srv: srv, kratos: k, admin: newSignedIn(t, srv, k, adminIdentity())}
}

func inviteToken(t *testing.T, body map[string]any) string {
	t.Helper()
	url, _ := body["url"].(string)
	const prefix = "/invite/"
	if !strings.HasPrefix(url, prefix) {
		t.Fatalf("invite url = %q", url)
	}
	return strings.TrimPrefix(url, prefix)
}

// newUser signs a user up through an instance invite and returns their signed-in client.
func (w *world) newUser(name string) *client {
	w.t.Helper()
	st, body, _ := w.admin.call("POST", "/api/v1/admin/invites", map[string]int{"maxUses": 1, "expiresInHours": 1})
	if st != 201 {
		w.t.Fatalf("instance invite = %d %v", st, body)
	}
	c := newClient(w.t, w.srv)
	st, body, _ = c.call("POST", "/api/v1/invites/"+inviteToken(w.t, body)+"/signup", map[string]string{"username": name, "email": name + "@example.com", "displayName": strings.ToUpper(name[:1]) + name[1:], "password": "password-123"})
	if st != 201 {
		w.t.Fatalf("signup %s = %d %v", name, st, body)
	}
	if st, body, _ = c.signIn(name, testPassword); st != 200 {
		w.t.Fatalf("sign in %s = %d %v", name, st, body)
	}
	return c
}

func id(m map[string]any) string {
	f, _ := m["id"].(float64)
	return strconv.Itoa(int(f))
}

func (w *world) newGroup(c *client, name string) string {
	w.t.Helper()
	st, body, _ := c.call("POST", "/api/v1/groups", map[string]string{"name": name})
	if st != 201 {
		w.t.Fatalf("create group = %d %v", st, body)
	}
	return id(body["group"].(map[string]any))
}

// addMember sends a consent-based join request and accepts it as target.
func (w *world) addMember(owner, target *client, groupID, username string) {
	w.t.Helper()
	st, body, _ := owner.call("POST", "/api/v1/groups/"+groupID+"/members", map[string]string{"username": username})
	if st != 202 || body["status"] != "sent" {
		w.t.Fatalf("send join request %s = %d %v", username, st, body)
	}
	st, body, _ = target.call("GET", "/api/v1/group-requests", nil)
	if st != 200 {
		w.t.Fatalf("list group requests = %d %v", st, body)
	}
	for _, raw := range body["requests"].([]any) {
		m := raw.(map[string]any)
		if id2(m["groupId"]) == groupID {
			rid := id(m)
			st, resp, _ := target.call("POST", "/api/v1/group-requests/"+rid+"/accept", nil)
			if st != 200 {
				w.t.Fatalf("accept request %s = %d %v", rid, st, resp)
			}
			return
		}
	}
	w.t.Fatalf("no pending join request found for %s in group %s", username, groupID)
}

func userID(t *testing.T, c *client) string {
	t.Helper()
	_, body, _ := c.call("GET", "/api/v1/auth/me", nil)
	return id(body["user"].(map[string]any))
}

func defaultGroup(t *testing.T, c *client) any {
	t.Helper()
	_, body, _ := c.call("GET", "/api/v1/auth/me", nil)
	return body["user"].(map[string]any)["defaultGroupId"]
}

func TestEndpointsRequireAuthentication(t *testing.T) {
	w := newWorld(t)
	anon := newClient(t, w.srv)
	for _, r := range [][2]string{
		{"GET", "/api/v1/groups"}, {"POST", "/api/v1/groups"}, {"GET", "/api/v1/groups/1"},
		{"GET", "/api/v1/groups/1/invites"}, {"POST", "/api/v1/invites/x/accept"},
		{"GET", "/api/v1/group-requests"}, {"POST", "/api/v1/group-requests/1/accept"}, {"POST", "/api/v1/group-requests/1/decline"},
		{"GET", "/api/v1/admin/users"}, {"GET", "/api/v1/admin/settings"}, {"GET", "/api/v1/admin/invites"},
	} {
		st, body, _ := anon.call(r[0], r[1], nil)
		if st != 401 || errCode(body) != "unauthenticated" {
			t.Errorf("%s %s = %d %v", r[0], r[1], st, body)
		}
	}
}

func TestAdminEndpointsRequireAdminRole(t *testing.T) {
	w := newWorld(t)
	bob := w.newUser("bob")
	for _, r := range [][3]string{
		{"GET", "/api/v1/admin/users", ""}, {"PATCH", "/api/v1/admin/users/1", `{"disabled":true}`}, {"DELETE", "/api/v1/admin/users/1", ""},
		{"GET", "/api/v1/admin/invites", ""}, {"POST", "/api/v1/admin/invites", `{"maxUses":1,"expiresInHours":1}`}, {"DELETE", "/api/v1/admin/invites/1", ""},
		{"GET", "/api/v1/admin/settings", ""}, {"PATCH", "/api/v1/admin/settings", `{}`},
	} {
		var body any
		if r[2] != "" {
			body = r[2]
		}
		st, resp, _ := bob.call(r[0], r[1], body)
		if st != 403 || errCode(resp) != "forbidden" {
			t.Errorf("%s %s = %d %v", r[0], r[1], st, resp)
		}
	}
}

func TestGroupLifecycleOverHTTP(t *testing.T) {
	w := newWorld(t)
	alice, bob, eve := w.newUser("alice"), w.newUser("bob"), w.newUser("eve")

	st, body, _ := alice.call("POST", "/api/v1/groups", map[string]string{"name": ""})
	if st != 400 || errCode(body) != "group_name_length" {
		t.Fatalf("empty name = %d %v", st, body)
	}
	gid := w.newGroup(alice, "Friday")
	if defaultGroup(t, alice) == nil {
		t.Fatal("first group must become the default")
	}
	st, body, _ = alice.call("GET", "/api/v1/groups", nil)
	list := body["groups"].([]any)
	g := list[0].(map[string]any)
	if st != 200 || len(list) != 1 || g["role"] != "owner" || g["memberCount"] != float64(1) || g["name"] != "Friday" {
		t.Fatalf("list = %d %v", st, body)
	}

	// Non-members see 404 for every group resource, never 403.
	for _, r := range [][3]string{
		{"GET", "/api/v1/groups/" + gid, ""}, {"PATCH", "/api/v1/groups/" + gid, `{"name":"x"}`}, {"DELETE", "/api/v1/groups/" + gid, ""},
		{"POST", "/api/v1/groups/" + gid + "/members", `{"username":"bob"}`}, {"POST", "/api/v1/groups/" + gid + "/owner", `{"userId":1}`},
		{"GET", "/api/v1/groups/" + gid + "/invites", ""}, {"POST", "/api/v1/groups/" + gid + "/invites", `{"maxUses":1,"expiresInHours":1}`},
		{"DELETE", "/api/v1/groups/" + gid + "/members/1", ""}, {"DELETE", "/api/v1/groups/" + gid + "/invites/1", ""},
		{"GET", "/api/v1/groups/99999", ""}, {"GET", "/api/v1/groups/abc", ""},
	} {
		var b any
		if r[2] != "" {
			b = r[2]
		}
		st, resp, _ := eve.call(r[0], r[1], b)
		if st != 404 || errCode(resp) != "not_found" {
			t.Errorf("outsider %s %s = %d %v", r[0], r[1], st, resp)
		}
	}

	// Sending by username returns a uniform 202 without adding directly.
	st, body, _ = alice.call("POST", "/api/v1/groups/"+gid+"/members", map[string]string{"username": "nobody"})
	if st != 202 || body["status"] != "sent" {
		t.Fatalf("unknown user = %d %v", st, body)
	}
	st, body, _ = alice.call("POST", "/api/v1/groups/"+gid+"/members", map[string]string{"username": "bob"})
	if st != 202 || body["status"] != "sent" {
		t.Fatalf("request bob = %d %v", st, body)
	}
	// Bob is NOT a member until he explicitly accepts.
	if st, _, _ = bob.call("GET", "/api/v1/groups/"+gid, nil); st != 404 {
		t.Fatalf("bob saw group before accepting: %d", st)
	}
	st, body, _ = bob.call("GET", "/api/v1/group-requests", nil)
	if st != 200 || len(body["requests"].([]any)) != 1 {
		t.Fatalf("bob requests = %d %v", st, body)
	}
	reqID := id(body["requests"].([]any)[0].(map[string]any))
	st, body, _ = bob.call("POST", "/api/v1/group-requests/"+reqID+"/accept", nil)
	if st != 200 || body["group"].(map[string]any)["role"] != "member" {
		t.Fatalf("accept = %d %v", st, body)
	}
	// Requesting an already-member returns the same 202 no-op.
	if st, body, _ = alice.call("POST", "/api/v1/groups/"+gid+"/members", map[string]string{"username": "bob"}); st != 202 || body["status"] != "sent" {
		t.Fatalf("request existing member = %d %v", st, body)
	}
	if defaultGroup(t, bob) == nil {
		t.Fatal("joining must set bob's default group")
	}

	// Member-level permissions.
	st, body, _ = bob.call("PATCH", "/api/v1/groups/"+gid, map[string]string{"name": "Mine now"})
	if st != 403 || errCode(body) != "forbidden" {
		t.Fatalf("member rename = %d %v", st, body)
	}
	if st, _, _ = bob.call("DELETE", "/api/v1/groups/"+gid, nil); st != 403 {
		t.Fatalf("member delete = %d", st)
	}
	st, body, _ = bob.call("GET", "/api/v1/groups/"+gid, nil)
	if st != 200 || body["group"].(map[string]any)["role"] != "member" {
		t.Fatalf("member get = %d %v", st, body)
	}
	st, body, _ = alice.call("PATCH", "/api/v1/groups/"+gid, map[string]string{"name": "Saturday"})
	if st != 200 || body["group"].(map[string]any)["name"] != "Saturday" {
		t.Fatalf("rename = %d %v", st, body)
	}

	// Owner must transfer first; then leaving works.
	aliceID, bobID := userID(t, alice), userID(t, bob)
	st, body, _ = alice.call("DELETE", "/api/v1/groups/"+gid+"/members/"+aliceID, nil)
	if st != 409 || errCode(body) != "owner_must_transfer" {
		t.Fatalf("owner leave = %d %v", st, body)
	}
	st, body, _ = alice.call("POST", "/api/v1/groups/"+gid+"/owner", map[string]any{"userId": 999})
	if st != 404 || errCode(body) != "member_not_found" {
		t.Fatalf("transfer to stranger = %d %v", st, body)
	}
	bobIDNum, _ := strconv.Atoi(bobID)
	st, body, _ = alice.call("POST", "/api/v1/groups/"+gid+"/owner", map[string]any{"userId": bobIDNum})
	if st != 200 || body["group"].(map[string]any)["role"] != "member" {
		t.Fatalf("transfer = %d %v", st, body)
	}
	if st, _, _ = alice.call("DELETE", "/api/v1/groups/"+gid+"/members/"+aliceID, nil); st != 204 {
		t.Fatalf("leave = %d", st)
	}
	if defaultGroup(t, alice) != nil {
		t.Fatal("leaving the default group must clear it")
	}
	if st, _, _ = alice.call("GET", "/api/v1/groups/"+gid, nil); st != 404 {
		t.Fatalf("former member get = %d", st)
	}
	// Bob (now owner, the last member) leaves: the group disappears.
	if st, _, _ = bob.call("DELETE", "/api/v1/groups/"+gid+"/members/"+bobID, nil); st != 204 {
		t.Fatalf("last member leaves = %d", st)
	}
	if st, _, _ = bob.call("GET", "/api/v1/groups/"+gid, nil); st != 404 {
		t.Fatalf("deleted group = %d", st)
	}
}

func TestDefaultGroupViaPatchMe(t *testing.T) {
	w := newWorld(t)
	alice, bob := w.newUser("alice"), w.newUser("bob")
	g1 := w.newGroup(alice, "One")
	g2 := w.newGroup(alice, "Two")
	other := w.newGroup(bob, "Other")
	g2n, _ := strconv.Atoi(g2)
	otherN, _ := strconv.Atoi(other)

	st, body, _ := alice.call("PATCH", "/api/v1/me", map[string]any{"defaultGroupId": g2n})
	if st != 200 || id2(body["user"].(map[string]any)["defaultGroupId"]) != g2 {
		t.Fatalf("set default = %d %v", st, body)
	}
	st, body, _ = alice.call("PATCH", "/api/v1/me", map[string]any{"defaultGroupId": otherN})
	if st != 400 || errCode(body) != "default_group_invalid" {
		t.Fatalf("foreign default = %d %v", st, body)
	}
	if st, body, _ = alice.call("PATCH", "/api/v1/me", `{"defaultGroupId":"x"}`); st != 400 || errCode(body) != "default_group_invalid" {
		t.Fatalf("bad type = %d %v", st, body)
	}
	_ = g1
	st, body, _ = alice.call("PATCH", "/api/v1/me", `{"defaultGroupId":null}`)
	if st != 200 || body["user"].(map[string]any)["defaultGroupId"] != nil {
		t.Fatalf("clear default = %d %v", st, body)
	}
}

func id2(v any) string {
	f, _ := v.(float64)
	return strconv.Itoa(int(f))
}

func TestGroupInviteFlow(t *testing.T) {
	w := newWorld(t)
	alice, bob, carol := w.newUser("alice"), w.newUser("bob"), w.newUser("carol")
	gid := w.newGroup(alice, "Crew")
	w.addMember(alice, carol, gid, "carol")

	// Limits and permissions.
	st, body, _ := alice.call("POST", "/api/v1/groups/"+gid+"/invites", map[string]int{"maxUses": 51, "expiresInHours": 1})
	if st != 400 || errCode(body) != "invite_max_uses_invalid" {
		t.Fatalf("max uses = %d %v", st, body)
	}
	if st, body, _ = carol.call("POST", "/api/v1/groups/"+gid+"/invites", map[string]int{"maxUses": 1, "expiresInHours": 1}); st != 403 {
		t.Fatalf("member creating invite = %d %v", st, body)
	}
	st, body, _ = alice.call("POST", "/api/v1/groups/"+gid+"/invites", map[string]int{"maxUses": 2, "expiresInHours": 24})
	if st != 201 {
		t.Fatalf("create invite = %d %v", st, body)
	}
	token := inviteToken(t, body)
	invID := id(body["invite"].(map[string]any))

	// The list never exposes tokens or hashes.
	st, body, _ = alice.call("GET", "/api/v1/groups/"+gid+"/invites", nil)
	raw := toJSON(body)
	if st != 200 || strings.Contains(raw, token) || strings.Contains(strings.ToLower(raw), "token") || strings.Contains(raw, "url") {
		t.Fatalf("list leaks token: %d %s", st, raw)
	}
	inv := body["invites"].([]any)[0].(map[string]any)
	if inv["status"] != "active" || inv["maxUses"] != float64(2) || inv["useCount"] != float64(0) {
		t.Fatalf("invite = %v", inv)
	}

	// Public preview: anonymous, group name only.
	anon := newClient(t, w.srv)
	st, body, _ = anon.call("GET", "/api/v1/invites/"+token, nil)
	if st != 200 || body["valid"] != true || body["kind"] != "group" || body["groupName"] != "Crew" || len(body) != 3 {
		t.Fatalf("preview = %d %v", st, body)
	}
	st, body, _ = anon.call("GET", "/api/v1/invites/"+strings.Repeat("Z", 43), nil)
	if st != 200 || body["valid"] != false || body["kind"] != nil || body["groupName"] != nil {
		t.Fatalf("invalid preview = %d %v", st, body)
	}

	// Anonymous accept is refused; a signed-in user joins.
	if st, _, _ = anon.call("POST", "/api/v1/invites/"+token+"/accept", nil); st != 401 {
		t.Fatalf("anonymous accept = %d", st)
	}
	st, body, _ = bob.call("POST", "/api/v1/invites/"+token+"/accept", nil)
	if st != 200 || body["group"].(map[string]any)["name"] != "Crew" {
		t.Fatalf("accept = %d %v", st, body)
	}
	if st, body, _ = bob.call("POST", "/api/v1/invites/"+token+"/accept", nil); st != 409 || errCode(body) != "already_member" {
		t.Fatalf("accept twice = %d %v", st, body)
	}
	if defaultGroup(t, bob) == nil {
		t.Fatal("accept must set the default group")
	}

	// New account via the group invite joins the group.
	newbie := newClient(t, w.srv)
	st, body, _ = newbie.call("POST", "/api/v1/invites/"+token+"/signup", map[string]string{"username": "newbie", "email": "newbie@example.com", "displayName": "Newbie", "password": "password-123"})
	if st != 201 || body["user"].(map[string]any)["defaultGroupId"] == nil {
		t.Fatalf("signup = %d %v", st, body)
	}
	if st, body, _ = newbie.signIn("newbie@example.com", testPassword); st != 200 {
		t.Fatalf("sign in after signup = %d %v", st, body)
	}
	if st, _, _ = newbie.call("GET", "/api/v1/groups/"+gid, nil); st != 200 {
		t.Fatalf("new user cannot see group: %d", st)
	}
	// The invite had 2 uses: spent. Preview and further attempts are generic.
	if _, body, _ = anon.call("GET", "/api/v1/invites/"+token, nil); body["valid"] != false {
		t.Fatalf("used-up preview = %v", body)
	}
	st, body, _ = newClient(t, w.srv).call("POST", "/api/v1/invites/"+token+"/signup", map[string]string{"username": "late", "email": "late@example.com", "displayName": "Late", "password": "password-123"})
	if st != 404 || errCode(body) != "invite_invalid" {
		t.Fatalf("late signup = %d %v", st, body)
	}

	// Revoke (owner only).
	_, body, _ = alice.call("POST", "/api/v1/groups/"+gid+"/invites", map[string]int{"maxUses": 1, "expiresInHours": 1})
	tok2 := inviteToken(t, body)
	rid := id(body["invite"].(map[string]any))
	if st, _, _ = carol.call("DELETE", "/api/v1/groups/"+gid+"/invites/"+rid, nil); st != 403 {
		t.Fatalf("member revoke = %d", st)
	}
	if st, _, _ = alice.call("DELETE", "/api/v1/groups/"+gid+"/invites/"+rid, nil); st != 204 {
		t.Fatalf("revoke = %d", st)
	}
	if _, body, _ = anon.call("GET", "/api/v1/invites/"+tok2, nil); body["valid"] != false {
		t.Fatalf("revoked preview = %v", body)
	}
	if st, _, _ = alice.call("DELETE", "/api/v1/groups/"+gid+"/invites/99999", nil); st != 404 {
		t.Fatalf("revoke unknown = %d", st)
	}
	_ = invID
}

func TestInstanceInviteFlow(t *testing.T) {
	w := newWorld(t)
	alice := w.newUser("alice")
	st, body, _ := w.admin.call("POST", "/api/v1/admin/invites", map[string]int{"maxUses": 1, "expiresInHours": 1})
	if st != 201 {
		t.Fatalf("create = %d %v", st, body)
	}
	token := inviteToken(t, body)
	anon := newClient(t, w.srv)
	if _, body, _ = anon.call("GET", "/api/v1/invites/"+token, nil); body["kind"] != "instance" || body["valid"] != true || body["groupName"] != nil {
		t.Fatalf("preview = %v", body)
	}
	// An existing user cannot "accept" an instance invite, and it stays valid.
	st, body, _ = alice.call("POST", "/api/v1/invites/"+token+"/accept", nil)
	if st != 409 || errCode(body) != "instance_invite" {
		t.Fatalf("accept instance = %d %v", st, body)
	}
	// Taken username keeps the invite alive.
	st, body, _ = anon.call("POST", "/api/v1/invites/"+token+"/signup", map[string]string{"username": "Alice", "email": "Alice@example.com", "displayName": "A", "password": "password-123"})
	if st != 409 || errCode(body) != "username_taken" {
		t.Fatalf("taken = %d %v", st, body)
	}
	st, body, _ = anon.call("POST", "/api/v1/invites/"+token+"/signup", map[string]string{"username": "dave", "email": "dave@example.com", "displayName": "Dave", "password": "password-123"})
	u, _ := body["user"].(map[string]any)
	if st != 201 || u["role"] != "user" || u["defaultGroupId"] != nil {
		t.Fatalf("signup = %d %v", st, body)
	}
	if st, body, _ = anon.signIn("dave", testPassword); st != 200 {
		t.Fatalf("sign in after signup = %d %v", st, body)
	}
	_, body, _ = anon.call("GET", "/api/v1/auth/me", nil)
	if me, _ := body["user"].(map[string]any); me["id"] != u["id"] {
		t.Fatalf("signed in as %v, want the user the invite created (%v)", body, u["id"])
	}
	// Unknown fields and a role escalation attempt are rejected.
	st, body, _ = newClient(t, w.srv).call("POST", "/api/v1/invites/"+token+"/signup", map[string]string{"username": "x-user", "email": "x-user@example.com", "displayName": "X", "password": "password-123", "role": "admin"})
	if st != 400 || errCode(body) != "unknown_field" {
		t.Fatalf("role in signup = %d %v", st, body)
	}

	// Listing and revocation.
	st, body, _ = w.admin.call("GET", "/api/v1/admin/invites", nil)
	list := body["invites"].([]any)
	if st != 200 || len(list) != 2 || strings.Contains(toJSON(body), token) { // alice's invite + this one
		t.Fatalf("admin list = %d %d %s", st, len(list), toJSON(body))
	}
	_, body, _ = w.admin.call("POST", "/api/v1/admin/invites", map[string]int{"maxUses": 1, "expiresInHours": 1})
	rid := id(body["invite"].(map[string]any))
	if st, _, _ = w.admin.call("DELETE", "/api/v1/admin/invites/"+rid, nil); st != 204 {
		t.Fatalf("revoke = %d", st)
	}
	if st, _, _ = w.admin.call("DELETE", "/api/v1/admin/invites/99999", nil); st != 404 {
		t.Fatalf("revoke unknown = %d", st)
	}
}

func TestInviteAttemptsAreRateLimited(t *testing.T) {
	w := newWorld(t)
	anon := newClient(t, w.srv)
	var st int
	var body map[string]any
	for range 40 {
		st, body, _ = anon.call("POST", "/api/v1/invites/"+strings.Repeat("Q", 43)+"/signup", map[string]string{"username": "xx-user", "email": "xx-user@example.com", "displayName": "X", "password": "password-123"})
		if st == 429 {
			break
		}
	}
	if st != 429 || errCode(body) != "rate_limited" {
		t.Fatalf("never limited: %d %v", st, body)
	}
}

func TestSignupIsCSRFProtectedAgainstCrossOrigin(t *testing.T) {
	w := newWorld(t)
	_, body, _ := w.admin.call("POST", "/api/v1/admin/invites", map[string]int{"maxUses": 1, "expiresInHours": 1})
	token := inviteToken(t, body)
	st, body, _ := newClient(t, w.srv).call("POST", "/api/v1/invites/"+token+"/signup",
		map[string]string{"username": "evil", "email": "evil@example.com", "displayName": "E", "password": "password-123"}, "Sec-Fetch-Site", "cross-site")
	if st != 403 || errCode(body) != "cross_origin" {
		t.Fatalf("cross-origin signup = %d %v", st, body)
	}
	// With a session, accept also needs the CSRF header.
	alice := w.newUser("alice")
	st, body, _ = alice.call("POST", "/api/v1/invites/"+token+"/accept", nil, "X-CSRF-Token", "")
	if st != 403 || errCode(body) != "csrf_invalid" {
		t.Fatalf("accept without csrf = %d %v", st, body)
	}
}

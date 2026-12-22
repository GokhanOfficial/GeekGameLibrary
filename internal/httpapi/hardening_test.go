// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos/kratostest"
)

func TestInviteSprayDoesNotLockOutLogins(t *testing.T) {
	w := newWorld(t)
	_, body, _ := w.admin.call("POST", "/api/v1/admin/invites", map[string]int{"maxUses": 1, "expiresInHours": 1})
	validInvite := inviteToken(t, body)

	anon := newClient(t, w.srv)
	var st int
	for range 40 {
		st, _, _ = anon.call("POST", "/api/v1/invites/"+strings.Repeat("Q", 43)+"/signup", map[string]string{"username": "xx-user", "email": "xx-user@example.com", "displayName": "X", "password": "password-123"})
		if st == 429 {
			break
		}
	}
	if st != 429 {
		t.Fatalf("invite spray was never limited: %d", st)
	}
	// Same client address: logging in must be unaffected.
	st, body, _ = newClient(t, w.srv).signIn("admin", testPassword)
	if st != 200 {
		t.Fatalf("login after invite spray = %d %v", st, body)
	}
	_ = validInvite
}

func TestFailedLoginsDoNotBlockInviteSignup(t *testing.T) {
	w := newWorld(t)
	_, body, _ := w.admin.call("POST", "/api/v1/admin/invites", map[string]int{"maxUses": 1, "expiresInHours": 1})
	token := inviteToken(t, body)

	var st int
	for range 60 {
		st, _, _ = newClient(t, w.srv).signIn("nobody-xxx", "wrong-password")
		if st == 429 {
			break
		}
	}
	if st != 429 {
		t.Fatalf("logins were never limited: %d", st)
	}
	st, body, _ = newClient(t, w.srv).call("POST", "/api/v1/invites/"+token+"/signup", map[string]string{"username": "friend", "email": "friend@example.com", "displayName": "Friend", "password": "password-123"})
	if st != 201 {
		t.Fatalf("signup while the login budget is exhausted = %d %v", st, body)
	}
}

func TestParallelWrongLoginsAreRejectedBeyondTheBudget(t *testing.T) {
	w := newWorld(t)
	const n = 40
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		counts = map[int]int{}
	)
	for range n {
		wg.Go(func() {
			st, _, _ := newClient(t, w.srv).signIn("admin", "wrong-password")
			mu.Lock()
			counts[st]++
			mu.Unlock()
		})
	}
	wg.Wait()
	// Per-username budget: 5 free failures + the one that starts the lockout.
	if counts[400] > 6 || counts[400]+counts[429] != n {
		t.Fatalf("status counts = %v, want at most 6x400 and the rest 429", counts)
	}
}

func TestClientIPOptInForCloudflareHeader(t *testing.T) {
	proxy := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	// End to end: rotate CF-Connecting-IP per request and see whether the
	// per-IP budget is dodged. The username bucket would still stop a single
	// victim, so spread the guesses over many usernames.
	run := func(trustCF bool) (limited bool) {
		srv, _ := newTestServerOpts(t, testDist, "", testOpts{trusted: proxy, trustCF: trustCF})
		for i := range 60 {
			req, _ := http.NewRequest("POST", srv.URL+"/_auth/self-service/login?flow=f", strings.NewReader(fmt.Sprintf(`{"method":"password","identifier":"user%d","password":"wrong-password"}`, i)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("CF-Connecting-IP", fmt.Sprintf("198.51.100.%d", i+1))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode == 429 {
				return true
			}
		}
		return false
	}
	// Opted out: the header is ignored, all requests share the peer address,
	// so the budget runs out. Opted in: each request claims a new address.
	if !run(false) {
		t.Fatal("CF-Connecting-IP rotation dodged the limiter although the header is not trusted")
	}
	if run(true) {
		t.Fatal("with the opt-in the header should identify the client (distinct IPs, no shared lockout)")
	}
}

type fakeUnlinker struct {
	mu     sync.Mutex
	called []int64
}

func (f *fakeUnlinker) UnlinkAllForUser(_ context.Context, userID int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.called = append(f.called, userID)
}

func TestAdminDeleteUserUnlinksStoreAccounts(t *testing.T) {
	fu := &fakeUnlinker{}
	k := kratostest.New(t)
	srv, _ := newTestServerOpts(t, testDist, "", testOpts{unlinker: fu, kratos: k})
	admin := newSignedIn(t, srv, k, adminIdentity())
	bob := newSignedIn(t, srv, k, kratostest.Identity{Username: "bobby", Email: "bobby@example.com"})
	bobID := userID(t, bob)
	if st, _, _ := admin.call("DELETE", "/api/v1/admin/users/"+bobID, nil); st != 204 {
		t.Fatalf("delete = %d", st)
	}
	fu.mu.Lock()
	defer fu.mu.Unlock()
	if len(fu.called) != 1 || fu.called[0] != mustInt(t, bobID) {
		t.Fatalf("unlinker calls = %v, want one for user %s", fu.called, bobID)
	}
}

func TestAdminInvitesKindFilterAndRevokeAnyKind(t *testing.T) {
	w := newWorld(t)
	alice := w.newUser("alice")
	gid := w.newGroup(alice, "Crew")
	_, gb, _ := alice.call("POST", "/api/v1/groups/"+gid+"/invites", map[string]int{"maxUses": 2, "expiresInHours": 5})
	groupInviteID := id(gb["invite"].(map[string]any))
	gtoken := inviteToken(t, gb)

	list := func(q string) []any {
		t.Helper()
		st, body, _ := w.admin.call("GET", "/api/v1/admin/invites"+q, nil)
		if st != 200 {
			t.Fatalf("GET invites%s = %d %v", q, st, body)
		}
		return body["invites"].([]any)
	}
	kinds := func(l []any) map[string]int {
		m := map[string]int{}
		for _, i := range l {
			m[i.(map[string]any)["kind"].(string)]++
		}
		return m
	}
	// Default stays instance-only (backward compatible).
	if k := kinds(list("")); k["group"] != 0 || k["instance"] != 1 {
		t.Fatalf("default list = %v", k)
	}
	if k := kinds(list("?kind=instance")); k["group"] != 0 || k["instance"] != 1 {
		t.Fatalf("kind=instance = %v", k)
	}
	if k := kinds(list("?kind=group")); k["group"] != 1 || k["instance"] != 0 {
		t.Fatalf("kind=group = %v", k)
	}
	all := list("?kind=all")
	if k := kinds(all); k["group"] != 1 || k["instance"] != 1 {
		t.Fatalf("kind=all = %v", k)
	}
	for _, i := range all {
		m := i.(map[string]any)
		if m["kind"] == "group" && (m["groupName"] != "Crew" || id(map[string]any{"id": m["groupId"]}) != gid || m["createdBy"] != "Alice") {
			t.Fatalf("group invite JSON = %v", m)
		}
		if m["kind"] == "instance" && (m["groupId"] != nil || m["groupName"] != nil) {
			t.Fatalf("instance invite JSON = %v", m)
		}
	}
	if strings.Contains(toJSON(all), gtoken) {
		t.Fatal("token leaked in the admin list")
	}
	st, body, _ := w.admin.call("GET", "/api/v1/admin/invites?kind=bogus", nil)
	if st != 400 || errCode(body) != "invite_kind_invalid" {
		t.Fatalf("bad kind = %d %v", st, body)
	}

	anon := newClient(t, w.srv)
	if _, b, _ := anon.call("GET", "/api/v1/invites/"+gtoken, nil); b["valid"] != true {
		t.Fatalf("group invite should be valid: %v", b)
	}
	if st, _, _ := w.admin.call("DELETE", "/api/v1/admin/invites/"+groupInviteID, nil); st != 204 {
		t.Fatalf("admin revoke of a group invite = %d", st)
	}
	if _, b, _ := anon.call("GET", "/api/v1/invites/"+gtoken, nil); b["valid"] != false {
		t.Fatalf("revoked group invite still valid: %v", b)
	}
	if st, _, _ := w.admin.call("DELETE", "/api/v1/admin/invites/"+groupInviteID, nil); st != 204 {
		t.Fatalf("revoking twice = %d, want idempotent 204", st)
	}
	// Non-admins cannot.
	if st, _, _ := alice.call("GET", "/api/v1/admin/invites?kind=all", nil); st != 403 {
		t.Fatalf("non-admin list = %d", st)
	}
}

func TestOwnershipTransferKillsOldInvites(t *testing.T) {
	w := newWorld(t)
	alice, bob := w.newUser("alice"), w.newUser("bobby")
	gid := w.newGroup(alice, "Crew")
	w.addMember(alice, bob, gid, "bobby")
	_, gb, _ := alice.call("POST", "/api/v1/groups/"+gid+"/invites", map[string]int{"maxUses": 2, "expiresInHours": 5})
	tok := inviteToken(t, gb)
	anon := newClient(t, w.srv)
	if _, b, _ := anon.call("GET", "/api/v1/invites/"+tok, nil); b["valid"] != true {
		t.Fatal("invite should be valid before transfer")
	}
	if st, b, _ := alice.call("POST", "/api/v1/groups/"+gid+"/owner", map[string]int64{"userId": mustInt(t, userID(t, bob))}); st != 200 {
		t.Fatalf("transfer = %d %v", st, b)
	}
	if _, b, _ := anon.call("GET", "/api/v1/invites/"+tok, nil); b["valid"] != false {
		t.Fatal("the previous owner's invite survived the ownership transfer")
	}
}

func mustInt(t *testing.T, s string) int64 {
	t.Helper()
	var n int64
	for _, c := range s {
		n = n*10 + int64(c-'0')
	}
	return n
}

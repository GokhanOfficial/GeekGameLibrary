// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos/kratostest"
)

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestAdminUsersListPatchDelete(t *testing.T) {
	w := newWorld(t)
	bob := w.newUser("bob")
	bobID := userID(t, bob)
	adminID := userID(t, w.admin)

	st, body, _ := w.admin.call("GET", "/api/v1/admin/users", nil)
	users := body["users"].([]any)
	if st != 200 || len(users) != 2 || users[0].(map[string]any)["role"] != "admin" {
		t.Fatalf("list = %d %v", st, body)
	}
	if s := toJSON(body); strings.Contains(s, "password") || strings.Contains(s, "Hash") {
		t.Fatalf("list leaks credentials: %s", s)
	}
	if users[1].(map[string]any)["invitedBy"] != float64(1) || users[1].(map[string]any)["disabled"] != false {
		t.Fatalf("bob = %v", users[1])
	}

	// Guards.
	st, body, _ = w.admin.call("PATCH", "/api/v1/admin/users/"+adminID, map[string]any{"disabled": true})
	if st != 409 || errCode(body) != "cannot_disable_self" {
		t.Fatalf("disable self = %d %v", st, body)
	}
	st, body, _ = w.admin.call("DELETE", "/api/v1/admin/users/"+adminID, nil)
	if st != 409 || errCode(body) != "cannot_delete_self" {
		t.Fatalf("delete self = %d %v", st, body)
	}
	// Roles come from the identity, so the panel cannot hand them out.
	for _, field := range []string{"password", "role"} {
		if st, body, _ = w.admin.call("PATCH", "/api/v1/admin/users/"+bobID, map[string]any{field: "admin"}); st != 400 || errCode(body) != "unknown_field" {
			t.Fatalf("patch %s = %d %v", field, st, body)
		}
	}
	if st, _, _ = w.admin.call("PATCH", "/api/v1/admin/users/9999", map[string]any{"disabled": true}); st != 404 {
		t.Fatalf("unknown user = %d", st)
	}
	if st, body, _ = w.admin.call("DELETE", "/api/v1/admin/users/"+bobID, nil); st != 204 {
		t.Fatalf("delete user = %d %v", st, body)
	}
	// The identity still exists in Kratos, so signing in starts over with an
	// empty account; nothing of the deleted one comes back.
	if st, body, _ = bob.call("GET", "/api/v1/auth/me", nil); st != 200 {
		t.Fatalf("signing in after deletion = %d %v", st, body)
	}
	_, body, _ = w.admin.call("GET", "/api/v1/admin/users", nil)
	if again := body["users"].([]any)[1].(map[string]any); again["invitedBy"] != nil {
		t.Fatalf("deleted user came back: %v", again)
	}
}

func TestAdminRoleFollowsTheIdentity(t *testing.T) {
	w := newWorld(t)
	setRole := func(identityID string, role any) {
		w.kratos.Update(identityID, func(i *kratostest.Identity) { i.Metadata = map[string]any{"role": role} })
	}
	adminOK := func(identityID string) bool {
		t.Helper()
		c := newClient(t, w.srv) // a new session, so the cache does not matter
		c.useSession(w.kratos.SignIn(identityID))
		st, body, _ := c.call("GET", "/api/v1/admin/users", nil)
		if st != 200 && (st != 403 || errCode(body) != "forbidden") {
			t.Fatalf("admin list = %d %v", st, body)
		}
		return st == 200
	}
	bob := w.kratos.AddIdentity(kratostest.Identity{Username: "bob", Email: "bob@example.com", Verified: true})
	if adminOK(bob) {
		t.Fatal("identity without a role is an admin")
	}
	for _, role := range []any{"user", "Admin", "administrator", "", nil, true, []string{"admin"}} {
		if setRole(bob, role); adminOK(bob) {
			t.Fatalf("role %#v grants admin", role)
		}
	}
	if setRole(bob, "admin"); !adminOK(bob) {
		t.Fatal("role admin does not grant admin")
	}
	if setRole(bob, "user"); adminOK(bob) {
		t.Fatal("admin survived losing the role")
	}
}

func TestDisablingUserLocksThemOut(t *testing.T) {
	w := newWorld(t)
	bob := w.newUser("bob")
	bobID := userID(t, bob)

	st, body, _ := w.admin.call("PATCH", "/api/v1/admin/users/"+bobID, map[string]any{"disabled": true})
	u, _ := body["user"].(map[string]any)
	if st != 200 || u["disabled"] != true || u["disabledAt"] == nil {
		t.Fatalf("disable = %d %v", st, body)
	}
	second := newClient(t, w.srv)
	if st, _, _ = second.signIn("bob", testPassword); st != 200 {
		t.Fatalf("kratos sign in = %d", st)
	}
	for _, c := range []*client{bob, second} {
		if st, body, _ = c.call("GET", "/api/v1/auth/me", nil); st != 403 || errCode(body) != "account_disabled" {
			t.Fatalf("disabled user = %d %v", st, body)
		}
		if st, _, _ = c.call("POST", "/api/v1/groups", map[string]string{"name": "x"}); st != 403 {
			t.Fatalf("disabled user mutation = %d", st)
		}
	}
	// They can still sign out.
	if st, _, _ = second.call("POST", "/api/v1/auth/logout", nil); st != 204 {
		t.Fatalf("disabled logout = %d", st)
	}
	if st, _, _ = w.admin.call("PATCH", "/api/v1/admin/users/"+bobID, map[string]any{"disabled": false}); st != 200 {
		t.Fatal("enable")
	}
	if got := userID(t, bob); got != bobID {
		t.Fatalf("enabled again as user %s, want %s", got, bobID)
	}
}

func TestDeletingOwnerTransfersGroups(t *testing.T) {
	w := newWorld(t)
	alice, bob := w.newUser("alice"), w.newUser("bob")
	gid := w.newGroup(alice, "Crew")
	w.addMember(alice, bob, gid, "bob")
	solo := w.newGroup(alice, "Solo")
	if st, _, _ := w.admin.call("DELETE", "/api/v1/admin/users/"+userID(t, alice), nil); st != 204 {
		t.Fatal("delete alice")
	}
	st, body, _ := bob.call("GET", "/api/v1/groups/"+gid, nil)
	if st != 200 || body["group"].(map[string]any)["role"] != "owner" {
		t.Fatalf("bob after succession = %d %v", st, body)
	}
	if st, _, _ = w.admin.call("GET", "/api/v1/groups/"+solo, nil); st != 404 {
		t.Fatalf("solo group should be gone: %d", st)
	}
}

func TestAdminSettings(t *testing.T) {
	w := newWorld(t)
	st, body, _ := w.admin.call("GET", "/api/v1/admin/settings", nil)
	si, _ := body["sync.interval"].(map[string]any)
	if st != 200 || si["value"] != "12h" || si["locked"] != false || si["source"] != "default" {
		t.Fatalf("get = %d %v", st, body)
	}
	if sk := body["steam.api_key"].(map[string]any); sk["value"].(map[string]any)["set"] != false {
		t.Fatalf("steam key = %v", sk)
	}
	st, body, _ = w.admin.call("PATCH", "/api/v1/admin/settings", map[string]any{"sync.interval": "6h"})
	if st != 200 || body["sync.interval"].(map[string]any)["source"] != "db" || body["sync.interval"].(map[string]any)["value"] != "6h" {
		t.Fatalf("patch = %d %v", st, body)
	}
	for _, tc := range []struct {
		body any
		st   int
		code string
	}{
		{map[string]any{"sync.interval": "1m"}, 400, "setting_invalid"},
		{map[string]any{"sync.interval": 5}, 400, "setting_invalid"},
		{map[string]any{"nope": "x"}, 400, "unknown_setting"},
		{map[string]any{"steam.api_key": "k"}, 409, "setting_locked"},
	} {
		st, body, _ := w.admin.call("PATCH", "/api/v1/admin/settings", tc.body)
		if st != tc.st || errCode(body) != tc.code {
			t.Errorf("%v = %d %v", tc.body, st, body)
		}
	}

}

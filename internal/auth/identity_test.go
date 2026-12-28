// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
)

func (f *fixture) countUsers(t *testing.T) (n int) {
	t.Helper()
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAdminPolicyFailsClosed(t *testing.T) {
	list := AdminPolicy{Emails: []string{"ada@example.com"}}
	for name, tc := range map[string]struct {
		policy AdminPolicy
		id     kratos.Identity
		want   bool
	}{
		"nothing set":              {AdminPolicy{}, kratos.Identity{ID: "1"}, false},
		"other role":               {AdminPolicy{}, kratos.Identity{Role: "user"}, false},
		"different case":           {AdminPolicy{}, kratos.Identity{Role: "Admin"}, false},
		"default role":             {AdminPolicy{}, kratos.Identity{Role: "admin"}, true},
		"custom role":              {AdminPolicy{RoleName: "owner"}, kratos.Identity{Role: "owner"}, true},
		"default role when custom": {AdminPolicy{RoleName: "owner"}, kratos.Identity{Role: "admin"}, false},
		"listed email":             {list, kratos.Identity{Email: "Ada@Example.com", EmailVerified: true}, true},
		"listed but unverified":    {list, kratos.Identity{Email: "ada@example.com"}, false},
		"unlisted email":           {list, kratos.Identity{Email: "eve@example.com", EmailVerified: true}, false},
		"no email":                 {AdminPolicy{Emails: []string{""}}, kratos.Identity{EmailVerified: true}, false},
	} {
		if got := tc.policy.IsAdmin(tc.id); got != tc.want {
			t.Errorf("%s: IsAdmin = %v, want %v", name, got, tc.want)
		}
	}
}

func TestLegacyUserIsLinkedOnceWithItsData(t *testing.T) {
	for name, id := range map[string]kratos.Identity{
		"same case":    {ID: "k-1", Email: "alice@example.com", EmailVerified: true, Username: "whatever"},
		"another case": {ID: "k-1", Email: "ALICE@example.com", EmailVerified: true, Username: "whatever"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := newFixture(t)
			f.addLegacyUser(t, "bob", RoleUser, "legacy-2", "bob@example.com")
			alice := f.addLegacyUser(t, "alice", RoleUser, "legacy-1", "alice@example.com")
			if _, err := f.db.Exec(`INSERT INTO store_accounts (user_id, store, external_id, display_name, next_sync_at, created_at) VALUES (?, 'steam', 'x', 'X', 0, 0)`, alice); err != nil {
				t.Fatal(err)
			}

			u, err := f.svc.ResolveIdentity(ctx, id)
			if err != nil || u.ID != alice || u.Username != "alice" || u.KratosID.String != "k-1" {
				t.Fatalf("resolved = %+v %v, want user %d", u, err, alice)
			}
			// Later visits find the link itself, whatever the traits say by then.
			again, err := f.svc.ResolveIdentity(ctx, kratos.Identity{ID: "k-1", Email: "bob@example.com", EmailVerified: true})
			if err != nil || again.ID != alice {
				t.Fatalf("second visit = %+v %v", again, err)
			}
			// A second identity cannot take over the linked user.
			other := id
			other.ID = "k-2"
			o, err := f.svc.ResolveIdentity(ctx, other)
			if err != nil || o.ID == alice {
				t.Fatalf("second identity = %+v %v", o, err)
			}
			var accounts int
			_ = f.db.QueryRow(`SELECT COUNT(*) FROM store_accounts WHERE user_id = ?`, alice).Scan(&accounts)
			if accounts != 1 {
				t.Fatal("store account lost")
			}
		})
	}
}

func TestUnprovenMatchesAreNotLinked(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	alice := f.addLegacyUser(t, "alice", RoleAdmin, "legacy-1", "alice@example.com")
	f.addLegacyUser(t, "nomail", RoleUser, "legacy-3", "")
	for name, id := range map[string]kratos.Identity{
		"unverified email":    {ID: "k-1", Email: "alice@example.com", Username: "alice"},
		"same username":       {ID: "k-2", Email: "eve@example.com", EmailVerified: true, Username: "alice"},
		"empty email":         {ID: "k-3", EmailVerified: true, Username: "nomail"},
		"old subject as name": {ID: "k-4", Username: "legacy-1"},
	} {
		before := f.countUsers(t)
		u, err := f.svc.ResolveIdentity(ctx, id)
		if err != nil || u.ID == alice || u.Role != RoleUser || f.countUsers(t) != before+1 {
			t.Errorf("%s: %+v %v, want a new plain user", name, u, err)
		}
	}
	if u, _ := f.svc.User(ctx, alice); u.KratosID.Valid || u.Role != RoleAdmin {
		t.Fatalf("alice changed: %+v", u)
	}
}

func TestAmbiguousMatchIsRefused(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.addLegacyUser(t, "alice", RoleUser, "a", "same@example.com")
	f.addLegacyUser(t, "alice2", RoleUser, "b", "Same@example.com")
	id := kratos.Identity{ID: "k", Email: "same@example.com", EmailVerified: true}
	if _, err := f.svc.ResolveIdentity(ctx, id); !errors.Is(err, ErrLinkAmbiguous) {
		t.Fatalf("ambiguous = %v", err)
	}
	if n := f.countUsers(t); n != 2 {
		t.Fatalf("users = %d", n)
	}
	// The operator settles it with ggl link-user.
	if err := f.svc.LinkUser(ctx, "ALICE", "k"); err != nil {
		t.Fatal(err)
	}
	if u, err := f.svc.ResolveIdentity(ctx, id); err != nil || u.ID != first {
		t.Fatalf("after link = %+v %v", u, err)
	}
	if err := f.svc.LinkUser(ctx, "alice2", "k"); err == nil {
		t.Fatal("an identity was linked to two users")
	}
	if err := f.svc.LinkUser(ctx, "nobody", "k2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown user = %v", err)
	}
}

func TestParallelFirstRequestsCreateOneUser(t *testing.T) {
	f := newFixture(t)
	alice := f.addLegacyUser(t, "alice", RoleUser, "legacy-1", "alice@example.com")
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			id := kratos.Identity{ID: "k-new", Username: "newbie"}
			if i%2 == 0 {
				id = kratos.Identity{ID: "k-alice", Email: "alice@example.com", EmailVerified: true}
			}
			u, err := f.svc.ResolveIdentity(context.Background(), id)
			if err != nil || (u.ID == alice) != (i%2 == 0) {
				t.Errorf("worker %d: %+v %v", i, u, err)
			}
		})
	}
	wg.Wait()
	if n := f.countUsers(t); n != 2 {
		t.Fatalf("users = %d, want 2", n)
	}
}

func TestNewUserGetsAFreeValidName(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.addUser(t, "taken", RoleUser)
	for i, tc := range []struct {
		id        kratos.Identity
		name, dsp string
	}{
		{kratos.Identity{Username: "Taken", Name: "T"}, "Taken-2", "T"},
		{kratos.Identity{Email: "grace.hopper@example.com"}, "grace.hopper", "grace.hopper"},
		{kratos.Identity{Username: "x"}, "u_x", "u_x"},
		{kratos.Identity{Username: "\u00fc\u00fc", Name: "a\u202eb"}, "user", "ab"},
		{kratos.Identity{Username: strings.Repeat("z", 60)}, strings.Repeat("z", UsernameMaxLen), strings.Repeat("z", UsernameMaxLen)},
	} {
		tc.id.ID = "k-" + string(rune('a'+i))
		u, err := f.svc.ResolveIdentity(ctx, tc.id)
		if err != nil || u.Username != tc.name || u.DisplayName != tc.dsp {
			t.Errorf("%+v = %q / %q, %v", tc.id, u.Username, u.DisplayName, err)
		}
	}
}

func TestStoredRoleFollowsTheIdentity(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	// An admin of the old version is no admin until the identity says so.
	uid := f.addLegacyUser(t, "alice", RoleAdmin, "legacy-1", "alice@example.com")
	id := kratos.Identity{ID: "k", Email: "alice@example.com", EmailVerified: true}
	for _, role := range []string{"", "admin", "user"} {
		id.Role = role
		want := RoleUser
		if role == "admin" {
			want = RoleAdmin
		}
		u, err := f.svc.ResolveIdentity(ctx, id)
		if err != nil || u.Role != want {
			t.Fatalf("role %q = %+v %v", role, u, err)
		}
		if stored, _ := f.svc.User(ctx, uid); stored.Role != want {
			t.Fatalf("stored role = %s, want %s", stored.Role, want)
		}
	}
}

// Instance invites carry an admin's authority, so they end with it for good.
func TestDemotionRevokesInstanceInvites(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	id := kratos.Identity{ID: "k", Username: "ada", Role: "admin"}
	resolve := func(role string) int64 {
		t.Helper()
		id.Role = role
		u, err := f.svc.ResolveIdentity(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	ada, other := resolve("admin"), f.addUser(t, "other", RoleAdmin)
	for _, stmt := range []string{
		`INSERT INTO groups (id, name, created_at) VALUES (1, 'G', 1)`,
		`INSERT INTO invites (id, token_hash, kind, group_id, created_by, max_uses, expires_at, revoked_at, created_at) VALUES
			(1, x'01', 'instance', NULL, ?1, 1, 9999999999, NULL, 1), (2, x'02', 'instance', NULL, ?1, 1, 9999999999, 5, 1),
			(3, x'03', 'group', 1, ?1, 1, 9999999999, NULL, 1), (4, x'04', 'instance', NULL, ?2, 1, 9999999999, NULL, 1)`,
	} {
		var args []any
		if strings.Contains(stmt, "?1") {
			args = []any{ada, other}
		}
		if _, err := f.db.Exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	revoked := func(invite int64) int64 {
		t.Helper()
		var at int64
		if err := f.db.QueryRow(`SELECT COALESCE(revoked_at, 0) FROM invites WHERE id = ?`, invite).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	if resolve("admin"); revoked(1) != 0 {
		t.Fatal("an unchanged admin lost an invite")
	}
	now := f.clock.Now().Unix()
	for _, role := range []string{"user", "admin"} {
		resolve(role)
		if a, b := revoked(1), revoked(2); a != now || b != 5 {
			t.Errorf("as %s: invites revoked at %d and %d, want %d and 5", role, a, b, now)
		}
		if revoked(3) != 0 || revoked(4) != 0 {
			t.Errorf("as %s: a group invite or another admin's invite was revoked", role)
		}
	}
}

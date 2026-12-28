// SPDX-License-Identifier: AGPL-3.0-or-later

package users

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/apierr"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/dbtest"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/groups"
)

type env struct {
	t      *testing.T
	db     *sql.DB
	q      *sqlc.Queries
	svc    *Service
	groups *groups.Service
}

func newEnv(t *testing.T) *env {
	t.Helper()
	conn := dbtest.Open(t)
	var tick atomic.Int64
	tick.Store(1_800_000_000)
	clock := func() time.Time { return time.Unix(tick.Add(1), 0) }
	return &env{t: t, db: conn, q: sqlc.New(conn), svc: New(conn, clock), groups: groups.New(conn, clock)}
}

func (e *env) user(name, role string) int64 {
	e.t.Helper()
	id, err := e.q.CreateUser(context.Background(), sqlc.CreateUserParams{
		Username: name, DisplayName: name, Role: role, CreatedAt: 1,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if !apierr.Is(err, code) {
		t.Fatalf("error = %v, want code %q", err, code)
	}
}

func ptr[T any](v T) *T { return &v }

func TestListShowsEveryUserWithGroupCount(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, bob := e.user("admin", "admin"), e.user("bob", "user")
	if _, err := e.groups.Create(ctx, admin, "G"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Patch(ctx, admin, bob, PatchInput{Disabled: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	list, err := e.svc.List(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v %v", list, err)
	}
	if list[0].Username != "admin" || list[0].GroupCount != 1 || list[0].Role != "admin" || list[0].DisabledAt != nil {
		t.Fatalf("admin = %+v", list[0])
	}
	if list[1].DisabledAt == nil {
		t.Fatalf("bob = %+v", list[1])
	}
}

func TestLastEnabledAdminCannotBeDisabled(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a1, a2 := e.user("a1", "admin"), e.user("a2", "admin")
	if _, err := e.svc.Patch(ctx, a1, a2, PatchInput{Disabled: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	// a2 is disabled, so a1 is the only enabled admin.
	_, err := e.svc.Patch(ctx, a2, a1, PatchInput{Disabled: ptr(true)})
	wantCode(t, err, "last_admin")
	// Re-enabling a2 lifts the guard.
	if _, err := e.svc.Patch(ctx, a1, a2, PatchInput{Disabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Patch(ctx, a2, a1, PatchInput{Disabled: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.Patch(ctx, a2, 9999, PatchInput{Disabled: ptr(true)})
	wantCode(t, err, "not_found")
}

func TestDisableIsIdempotentAndCannotTargetSelf(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, bob := e.user("admin", "admin"), e.user("bob", "user")
	_, err := e.svc.Patch(ctx, admin, admin, PatchInput{Disabled: ptr(true)})
	wantCode(t, err, "cannot_disable_self")
	u, err := e.svc.Patch(ctx, admin, bob, PatchInput{Disabled: ptr(true)})
	if err != nil || u.DisabledAt == nil {
		t.Fatalf("disable = %+v %v", u, err)
	}
	// Disabling twice keeps the original timestamp and stays quiet.
	again, err := e.svc.Patch(ctx, admin, bob, PatchInput{Disabled: ptr(true)})
	if err != nil || again.DisabledAt == nil || !again.DisabledAt.Equal(*u.DisabledAt) {
		t.Fatalf("second disable = %+v %v", again, err)
	}
	u, err = e.svc.Patch(ctx, admin, bob, PatchInput{Disabled: ptr(false)})
	if err != nil || u.DisabledAt != nil {
		t.Fatalf("enable = %+v %v", u, err)
	}
}

func TestMutualDisableRaceLeavesOneEnabledAdmin(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a1, a2 := e.user("a1", "admin"), e.user("a2", "admin")
	var wg sync.WaitGroup
	var ok atomic.Int32
	for _, pair := range [][2]int64{{a1, a2}, {a2, a1}} {
		wg.Go(func() {
			if _, err := e.svc.Patch(ctx, pair[0], pair[1], PatchInput{Disabled: ptr(true)}); err == nil {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	if n, _ := e.q.CountEnabledAdmins(ctx); n != 1 || ok.Load() != 1 {
		t.Fatalf("enabled admins = %d, successes = %d", n, ok.Load())
	}
}

func TestDeleteGuards(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a1, a2, bob := e.user("a1", "admin"), e.user("a2", "admin"), e.user("bob", "user")
	wantCode(t, e.svc.Delete(ctx, a1, a1), "cannot_delete_self")
	wantCode(t, e.svc.Delete(ctx, a1, 9999), "not_found")
	if err := e.svc.Delete(ctx, a1, a2); err != nil { // a1 stays
		t.Fatal(err)
	}
	wantCode(t, e.svc.Delete(ctx, bob, a1), "last_admin") // the actor is not the target, but a1 is the last admin
	if err := e.svc.Delete(ctx, a1, bob); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := e.db.QueryRow("SELECT COUNT(*) FROM users").Scan(&n); err != nil || n != 1 {
		t.Fatalf("users left = %d, %v", n, err)
	}
}

func (e *env) addMember(owner, target, groupID int64, username string) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.groups.SendJoinRequest(ctx, owner, groupID, username); err != nil {
		e.t.Fatal(err)
	}
	reqs, err := e.groups.ListJoinRequests(ctx, target)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, r := range reqs {
		if r.GroupID == groupID {
			if _, err := e.groups.AcceptJoinRequest(ctx, target, r.ID); err != nil {
				e.t.Fatal(err)
			}
			return
		}
	}
	e.t.Fatalf("missing join request for %q in group %d", username, groupID)
}

func TestDeleteRemovesUserDataAndSettlesOwnedGroups(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, owner, carol, dave := e.user("admin", "admin"), e.user("owner", "user"), e.user("carol", "user"), e.user("dave", "user")
	shared, err := e.groups.Create(ctx, owner, "Shared")
	if err != nil {
		t.Fatal(err)
	}
	e.addMember(owner, carol, shared.ID, "carol")
	e.addMember(owner, dave, shared.ID, "dave")
	solo, err := e.groups.Create(ctx, owner, "Solo")
	if err != nil {
		t.Fatal(err)
	}
	// dave's default is Shared; carol also has a second group.
	if _, err := e.db.Exec("INSERT INTO store_accounts (user_id, store, external_id, display_name, next_sync_at, created_at) VALUES (?, 'steam', 'x', 'x', 0, 0)", owner); err != nil {
		t.Fatal(err)
	}

	if err := e.svc.Delete(ctx, admin, owner); err != nil {
		t.Fatal(err)
	}
	d, err := e.groups.Get(ctx, carol, shared.ID) // longest-standing other member
	if err != nil || d.Role != groups.RoleOwner || d.MemberCount != 2 {
		t.Fatalf("shared = %+v %v", d, err)
	}
	if _, err := e.q.GetGroup(ctx, solo.ID); !apierrIsNoRows(err) {
		t.Fatalf("solo group should be deleted: %v", err)
	}
	var accounts int
	_ = e.db.QueryRow("SELECT COUNT(*) FROM store_accounts").Scan(&accounts)
	if accounts != 0 {
		t.Fatal("store accounts survived deletion")
	}
	if u, _ := e.q.GetUserByID(ctx, dave); !u.DefaultGroupID.Valid || u.DefaultGroupID.Int64 != shared.ID {
		t.Fatalf("dave default = %+v", u.DefaultGroupID)
	}
}

func TestDeleteRemovesProductsAndGamesNobodyElseOwns(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, alice, bob := e.user("admin", "admin"), e.user("alice", "user"), e.user("bob", "user")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := e.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []int64{alice, bob} { // account id = user id
		exec(`INSERT INTO store_accounts (id, user_id, store, external_id, display_name, next_sync_at, created_at) VALUES (?, ?, 'steam', ?, 'x', 0, 0)`, id, id, id)
	}
	for id, title := range map[int64]string{1: "Exclusive", 2: "Shared"} {
		exec(`INSERT INTO games (id, title, sort_title, normalized_title, created_at) VALUES (?, ?, ?, ?, 1)`, id, title, title, title)
		exec(`INSERT INTO store_products (id, store, store_product_id, title, game_id, created_at, updated_at) VALUES (?, 'steam', ?, ?, ?, 1, 1)`, id, id, title, id)
		exec(`INSERT INTO ownerships (account_id, product_id, first_seen_at, last_seen_at) VALUES (?, ?, 1, 1)`, alice, id)
	}
	exec(`INSERT INTO ownerships (account_id, product_id, first_seen_at, last_seen_at) VALUES (?, 2, 1, 1)`, bob)

	if err := e.svc.Delete(ctx, admin, alice); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"store_products", "games"} {
		var n, id int64
		if err := e.db.QueryRow("SELECT COUNT(*), COALESCE(MAX(id), 0) FROM "+table).Scan(&n, &id); err != nil {
			t.Fatal(err)
		}
		if n != 1 || id != 2 {
			t.Errorf("%s: %d rows, highest id %d; want only the shared one (2)", table, n, id)
		}
	}
	var owned int
	if err := e.db.QueryRow("SELECT COUNT(*) FROM ownerships WHERE account_id = ? AND product_id = 2", bob).Scan(&owned); err != nil || owned != 1 {
		t.Errorf("bob's ownerships = %d, %v", owned, err)
	}
}

func (e *env) invite(creator int64, kind string, groupID any, token string) {
	e.t.Helper()
	if _, err := e.db.Exec(`INSERT INTO invites (token_hash, kind, group_id, created_by, max_uses, expires_at, created_at)
		VALUES (?, ?, ?, ?, 5, 9999999999, 1)`, []byte(token), kind, groupID, creator); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) revoked(token string) bool {
	e.t.Helper()
	var at sql.NullInt64
	if err := e.db.QueryRow(`SELECT revoked_at FROM invites WHERE token_hash = ?`, []byte(token)).Scan(&at); err != nil {
		e.t.Fatal(err)
	}
	return at.Valid
}

func TestDisableRevokesTheUsersOutstandingInvites(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, bob, carol := e.user("admin", "admin"), e.user("bob", "user"), e.user("carol", "user")
	g, err := e.groups.Create(ctx, bob, "Crew")
	if err != nil {
		t.Fatal(err)
	}
	cg, err := e.groups.Create(ctx, carol, "Other")
	if err != nil {
		t.Fatal(err)
	}
	e.invite(bob, "group", g.ID, "bob-group")
	e.invite(bob, "instance", nil, "bob-instance")
	e.invite(carol, "group", cg.ID, "carol-group")
	if err := e.groups.SendJoinRequest(ctx, bob, g.ID, "carol"); err != nil {
		t.Fatal(err)
	}
	if err := e.groups.SendJoinRequest(ctx, carol, cg.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Patch(ctx, admin, bob, PatchInput{Disabled: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if !e.revoked("bob-group") || !e.revoked("bob-instance") {
		t.Fatal("disabling a user must revoke all of their invites")
	}
	if e.revoked("carol-group") {
		t.Fatal("other users' invites must be untouched")
	}
	if reqs, _ := e.groups.ListJoinRequests(ctx, carol); len(reqs) != 0 {
		t.Fatalf("disabling inviter must delete their pending join requests: %+v", reqs)
	}
	if _, err := e.svc.Patch(ctx, admin, bob, PatchInput{Disabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	if reqs, _ := e.groups.ListJoinRequests(ctx, carol); len(reqs) != 0 {
		t.Fatalf("re-enabling inviter must not restore old join requests: %+v", reqs)
	}
	if reqs, _ := e.groups.ListJoinRequests(ctx, bob); len(reqs) != 0 {
		t.Fatalf("disabling target must delete their pending join requests: %+v", reqs)
	}
}

func TestDeleteRevokesTheUsersInvitesAndGroupInvitesOfTransferredGroups(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, bob, carol := e.user("admin", "admin"), e.user("bob", "user"), e.user("carol", "user")
	dave := e.user("dave", "user")
	g, err := e.groups.Create(ctx, bob, "Crew")
	if err != nil {
		t.Fatal(err)
	}
	e.addMember(bob, carol, g.ID, "carol")
	if err := e.groups.SendJoinRequest(ctx, bob, g.ID, "dave"); err != nil {
		t.Fatal(err)
	}
	e.invite(bob, "group", g.ID, "bob-group")
	e.invite(admin, "group", g.ID, "legacy") // minted before an earlier transfer
	e.invite(bob, "instance", nil, "bob-instance")
	if err := e.svc.Delete(ctx, admin, bob); err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{"bob-group", "bob-instance", "legacy"} {
		if !e.revoked(tok) {
			t.Fatalf("invite %q survived the deletion", tok)
		}
	}
	if reqs, _ := e.groups.ListJoinRequests(ctx, dave); len(reqs) != 0 {
		t.Fatalf("join request survived owner deletion: %+v", reqs)
	}
	_ = carol
}

type fakeUnlinker struct {
	called []int64
	// existed records whether the user still existed when the unlinker ran:
	// the credentials die with the row, so unlinking must come first.
	existed []bool
	db      *sql.DB
}

func (f *fakeUnlinker) UnlinkAllForUser(_ context.Context, userID int64) {
	f.called = append(f.called, userID)
	var n int
	_ = f.db.QueryRow(`SELECT COUNT(*) FROM users WHERE id = ?`, userID).Scan(&n)
	f.existed = append(f.existed, n == 1)
}

func TestDeleteUnlinksStoreAccountsBeforeTheUserIsGone(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, bob := e.user("admin", "admin"), e.user("bob", "user")
	fu := &fakeUnlinker{db: e.db}
	svc := e.svc.WithAccountUnlinker(fu)

	// Rejected deletions must not touch the user's store accounts.
	wantCode(t, svc.Delete(ctx, admin, admin), "cannot_delete_self")
	wantCode(t, svc.Delete(ctx, admin, 9999), "not_found")
	if len(fu.called) != 0 {
		t.Fatalf("unlinked for a rejected deletion: %v", fu.called)
	}
	if err := svc.Delete(ctx, admin, bob); err != nil {
		t.Fatal(err)
	}
	if len(fu.called) != 1 || fu.called[0] != bob || !fu.existed[0] {
		t.Fatalf("unlink calls = %v existed = %v; want one call for bob while he still existed", fu.called, fu.existed)
	}
}

func TestDeleteWithoutUnlinkerStillWorks(t *testing.T) {
	e := newEnv(t)
	admin, bob := e.user("admin", "admin"), e.user("bob", "user")
	if err := e.svc.Delete(context.Background(), admin, bob); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteLastAdminDoesNotUnlink(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a1, a2 := e.user("a1", "admin"), e.user("a2", "admin")
	fu := &fakeUnlinker{db: e.db}
	svc := e.svc.WithAccountUnlinker(fu)
	if _, err := svc.Patch(ctx, a1, a2, PatchInput{Disabled: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	// a2 is now disabled, so a1 is the last enabled admin; a2 may be deleted
	// but a1 may not (and an admin cannot delete themselves anyway).
	wantCode(t, svc.Delete(ctx, a2, a1), "last_admin")
	if len(fu.called) != 0 {
		t.Fatalf("unlinked for a rejected deletion: %v", fu.called)
	}
}

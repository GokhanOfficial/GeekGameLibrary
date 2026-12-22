// SPDX-License-Identifier: AGPL-3.0-or-later

package invites

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/apierr"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/groups"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos/kratostest"
)

type env struct {
	t       *testing.T
	db      *sql.DB
	q       *sqlc.Queries
	svc     *Service
	groups  *groups.Service
	limiter *auth.LoginLimiter
	kratos  *kratostest.Server
	now     atomic.Int64
}

func (e *env) clock() time.Time { return time.Unix(e.now.Load(), 0) }

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := db.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, db: conn, q: sqlc.New(conn), kratos: kratostest.New(t)}
	e.now.Store(1_800_000_000)
	e.limiter = auth.NewLoginLimiter(auth.LimiterConfig{
		IP:  auth.LimitPolicy{FreeFailures: 3, BaseLockout: time.Minute, MaxLockout: time.Hour, Forget: time.Hour},
		Now: e.clock,
	})
	authSvc := auth.NewService(auth.ServiceDeps{DB: conn, Now: e.clock})
	e.svc = New(Deps{DB: conn, Auth: authSvc, Registrar: kratos.NewClient(e.kratos.URL, nil), Limiter: e.limiter, BaseURL: "https://ggl.example.com/", Now: e.clock})
	e.groups = groups.New(conn, e.clock)
	return e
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

func (e *env) group(owner int64) int64 {
	e.t.Helper()
	g, err := e.groups.Create(context.Background(), owner, "Crew")
	if err != nil {
		e.t.Fatal(err)
	}
	return g.ID
}

// tokenOf extracts the token from a created invite URL.
func tokenOf(t *testing.T, url string) string {
	t.Helper()
	const prefix = "https://ggl.example.com/invite/"
	if !strings.HasPrefix(url, prefix) {
		t.Fatalf("url = %q", url)
	}
	return strings.TrimPrefix(url, prefix)
}

func (e *env) groupInvite(owner, gid int64, maxUses, hours int) (Created, string) {
	e.t.Helper()
	c, err := e.svc.CreateGroupInvite(context.Background(), owner, gid, CreateInput{MaxUses: maxUses, ExpiresInHours: hours})
	if err != nil {
		e.t.Fatal(err)
	}
	return c, tokenOf(e.t, c.URL)
}

func (e *env) instanceInvite(admin int64, maxUses, hours int) (Created, string) {
	e.t.Helper()
	c, err := e.svc.CreateInstanceInvite(context.Background(), admin, CreateInput{MaxUses: maxUses, ExpiresInHours: hours})
	if err != nil {
		e.t.Fatal(err)
	}
	return c, tokenOf(e.t, c.URL)
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if !apierr.Is(err, code) {
		t.Fatalf("error = %v, want code %q", err, code)
	}
}

func signup(name string) SignupInput {
	return SignupInput{Username: name, DisplayName: name, Email: name + "@example.com", Password: "password-123"}
}

func TestTokenIsStoredOnlyAsHash(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin := e.user("admin", "admin")
	c, token := e.instanceInvite(admin, 1, 24)
	if len(token) != 43 { // 32 bytes, unpadded base64url
		t.Fatalf("token length = %d", len(token))
	}
	sum := sha256.Sum256([]byte(token))
	if _, err := e.q.GetInviteByTokenHash(ctx, sum[:]); err != nil {
		t.Fatalf("lookup by sha256: %v", err)
	}
	var stored []byte
	if err := e.db.QueryRowContext(ctx, "SELECT token_hash FROM invites WHERE id = ?", c.Invite.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stored), token) || len(stored) != 32 {
		t.Fatal("plain token stored")
	}
	if c2, _ := e.instanceInvite(admin, 1, 24); c2.URL == c.URL {
		t.Fatal("tokens must be unique")
	}
}

func TestCreateValidatesLimits(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin := e.user("admin", "admin")
	for _, in := range []CreateInput{
		{MaxUses: 0, ExpiresInHours: 1}, {MaxUses: 51, ExpiresInHours: 1},
		{MaxUses: 1, ExpiresInHours: 0}, {MaxUses: 1, ExpiresInHours: 721},
	} {
		var ve *auth.ValidationError
		if _, err := e.svc.CreateInstanceInvite(ctx, admin, in); !errors.As(err, &ve) {
			t.Fatalf("%+v accepted: %v", in, err)
		}
	}
	for _, in := range []CreateInput{{MaxUses: 1, ExpiresInHours: 1}, {MaxUses: 50, ExpiresInHours: 720}} {
		if _, err := e.svc.CreateInstanceInvite(ctx, admin, in); err != nil {
			t.Fatalf("%+v rejected: %v", in, err)
		}
	}
}

func TestGroupInviteManagementIsOwnerOnly(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	alice, bob, eve := e.user("alice", "user"), e.user("bob", "user"), e.user("eve", "user")
	gid := e.group(alice)
	if err := e.groups.SendJoinRequest(ctx, alice, gid, "bob"); err != nil {
		t.Fatal(err)
	}
	if reqs, err := e.groups.ListJoinRequests(ctx, bob); err != nil || len(reqs) != 1 {
		t.Fatalf("bob reqs = %+v %v", reqs, err)
	} else if _, err := e.groups.AcceptJoinRequest(ctx, bob, reqs[0].ID); err != nil {
		t.Fatal(err)
	}
	in := CreateInput{MaxUses: 1, ExpiresInHours: 1}

	_, err := e.svc.CreateGroupInvite(ctx, bob, gid, in)
	wantCode(t, err, "forbidden")
	_, err = e.svc.CreateGroupInvite(ctx, eve, gid, in)
	wantCode(t, err, "not_found")
	_, err = e.svc.ListGroupInvites(ctx, bob, gid)
	wantCode(t, err, "forbidden")
	_, err = e.svc.ListGroupInvites(ctx, eve, gid)
	wantCode(t, err, "not_found")

	c, _ := e.groupInvite(alice, gid, 2, 1)
	list, err := e.svc.ListGroupInvites(ctx, alice, gid)
	if err != nil || len(list) != 1 || list[0].ID != c.Invite.ID || list[0].Status != StatusActive || list[0].MaxUses != 2 {
		t.Fatalf("list = %+v %v", list, err)
	}

	wantCode(t, e.svc.RevokeGroupInvite(ctx, bob, gid, c.Invite.ID), "forbidden")
	wantCode(t, e.svc.RevokeGroupInvite(ctx, eve, gid, c.Invite.ID), "not_found")
	// An invite id from another group is not addressable through this one.
	other := e.group(bob)
	wantCode(t, e.svc.RevokeGroupInvite(ctx, bob, other, c.Invite.ID), "not_found")
	if err := e.svc.RevokeGroupInvite(ctx, alice, gid, c.Invite.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RevokeGroupInvite(ctx, alice, gid, c.Invite.ID); err != nil { // idempotent
		t.Fatal(err)
	}
	list, _ = e.svc.ListGroupInvites(ctx, alice, gid)
	if list[0].Status != StatusRevoked || list[0].RevokedAt == nil {
		t.Fatalf("revoked = %+v", list[0])
	}
}

func TestInstanceInviteListAndRevoke(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin := e.user("admin", "admin")
	alice := e.user("alice", "user")
	gid := e.group(alice)
	e.groupInvite(alice, gid, 1, 1) // group invites only show up under kind=group or all
	c, _ := e.instanceInvite(admin, 1, 1)
	list, err := e.svc.ListInvites(ctx, KindInstance)
	if err != nil || len(list) != 1 || list[0].ID != c.Invite.ID {
		t.Fatalf("list = %+v %v", list, err)
	}
	if err := e.svc.RevokeInvite(ctx, c.Invite.ID); err != nil {
		t.Fatal(err)
	}
	wantCode(t, e.svc.RevokeInvite(ctx, c.Invite.ID+1000), "not_found")
}

func TestStatusReflectsExpiryAndUse(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin := e.user("admin", "admin")
	_, tok := e.instanceInvite(admin, 1, 1)
	if _, err := e.svc.Signup(ctx, "1.1.1.1", tok, signup("one")); err != nil {
		t.Fatal(err)
	}
	e.instanceInvite(admin, 1, 1)
	e.now.Add(2 * 3600)
	list, _ := e.svc.ListInvites(ctx, KindInstance)
	statuses := map[string]bool{}
	for _, i := range list {
		statuses[i.Status] = true
	}
	if !statuses[StatusUsed] || !statuses[StatusExpired] || len(list) != 2 {
		t.Fatalf("statuses = %v", statuses)
	}
}

func TestPreviewRevealsNothingForInvalidTokens(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, alice := e.user("admin", "admin"), e.user("alice", "user")
	gid := e.group(alice)
	_, gtok := e.groupInvite(alice, gid, 1, 1)
	_, itok := e.instanceInvite(admin, 1, 1)
	rc, revoked := e.groupInvite(alice, gid, 1, 1)
	if err := e.svc.RevokeGroupInvite(ctx, alice, gid, rc.Invite.ID); err != nil {
		t.Fatal(err)
	}

	p, err := e.svc.Preview(ctx, gtok)
	if err != nil || !p.Valid || p.Kind != "group" || p.GroupName != "Crew" {
		t.Fatalf("group preview = %+v %v", p, err)
	}
	p, _ = e.svc.Preview(ctx, itok)
	if !p.Valid || p.Kind != "instance" || p.GroupName != "" {
		t.Fatalf("instance preview = %+v", p)
	}
	if _, err := e.svc.Signup(ctx, "1.1.1.1", itok, signup("neu")); err != nil {
		t.Fatal(err)
	}
	// Unknown, malformed, used-up and revoked tokens are indistinguishable.
	want := Preview{}
	for name, tok := range map[string]string{
		"unknown": strings.Repeat("A", 43), "malformed": "nope", "empty": "", "used": itok, "revoked": revoked,
	} {
		if p, err := e.svc.Preview(ctx, tok); err != nil || p != want {
			t.Fatalf("%s preview = %+v %v", name, p, err)
		}
	}
}

func TestAcceptJoinsGroupAndSetsDefault(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	alice, bob := e.user("alice", "user"), e.user("bob", "user")
	gid := e.group(alice)
	_, tok := e.groupInvite(alice, gid, 2, 1)

	g, err := e.svc.Accept(ctx, "2.2.2.2", bob, tok)
	if err != nil || g.GroupID != gid || g.GroupName != "Crew" {
		t.Fatalf("accept = %+v %v", g, err)
	}
	d, _ := e.groups.Get(ctx, bob, gid)
	if d.Role != groups.RoleMember {
		t.Fatalf("role = %s", d.Role)
	}
	u, _ := e.q.GetUserByID(ctx, bob)
	if !u.DefaultGroupID.Valid || u.DefaultGroupID.Int64 != gid {
		t.Fatalf("default group = %+v", u.DefaultGroupID)
	}
	// Already a member: conflict, and the use is not spent.
	_, err = e.svc.Accept(ctx, "2.2.2.2", bob, tok)
	wantCode(t, err, "already_member")
	list, _ := e.svc.ListGroupInvites(ctx, alice, gid)
	if list[0].UseCount != 1 {
		t.Fatalf("use count = %d", list[0].UseCount)
	}
}

func TestAcceptRejectsInstanceInvites(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, bob := e.user("admin", "admin"), e.user("bob", "user")
	_, tok := e.instanceInvite(admin, 1, 1)
	_, err := e.svc.Accept(ctx, "2.2.2.2", bob, tok)
	wantCode(t, err, "instance_invite")
	if p, _ := e.svc.Preview(ctx, tok); !p.Valid {
		t.Fatal("rejected accept must not consume the instance invite")
	}
}

func TestAcceptRejectsInvalidInvites(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	alice, bob, carol := e.user("alice", "user"), e.user("bob", "user"), e.user("carol", "user")
	gid := e.group(alice)
	c, revoked := e.groupInvite(alice, gid, 1, 1)
	_ = e.svc.RevokeGroupInvite(ctx, alice, gid, c.Invite.ID)
	_, expired := e.groupInvite(alice, gid, 1, 1)
	_, single := e.groupInvite(alice, gid, 1, 2)
	if _, err := e.svc.Accept(ctx, "3.3.3.3", bob, single); err != nil {
		t.Fatal(err)
	}
	e.now.Add(90 * 60) // expires `expired` (1h) but not `single` (2h)

	for name, tok := range map[string]string{"revoked": revoked, "expired": expired, "used up": single, "unknown": strings.Repeat("B", 43)} {
		_, err := e.svc.Accept(ctx, "3.3.3.3", carol, tok)
		if !apierr.Is(err, "invite_invalid") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// Nothing leaked into membership.
	if _, err := e.groups.Get(ctx, carol, gid); !apierr.Is(err, "not_found") {
		t.Fatalf("carol joined: %v", err)
	}
}

func TestSignupCreatesUserAndJoinsGroup(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	alice := e.user("alice", "user")
	gid := e.group(alice)
	_, tok := e.groupInvite(alice, gid, 1, 1)

	u, err := e.svc.Signup(ctx, "4.4.4.4", tok, signup("newbie"))
	if err != nil {
		t.Fatal(err)
	}
	if u.Role != "user" || !u.InvitedBy.Valid || u.InvitedBy.Int64 != alice || !u.KratosID.Valid {
		t.Fatalf("user = %+v", u)
	}
	d, err := e.groups.Get(ctx, u.ID, gid)
	if err != nil || d.Role != groups.RoleMember {
		t.Fatalf("membership = %+v %v", d, err)
	}
	got, _ := e.q.GetUserByID(ctx, u.ID)
	if !got.DefaultGroupID.Valid || got.DefaultGroupID.Int64 != gid {
		t.Fatalf("default group = %+v", got.DefaultGroupID)
	}
	// Single use: the same link now fails.
	_, err = e.svc.Signup(ctx, "4.4.4.4", tok, signup("second"))
	wantCode(t, err, "invite_invalid")
}

func TestInstanceSignupHasNoGroup(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin := e.user("admin", "admin")
	_, tok := e.instanceInvite(admin, 1, 1)
	u, err := e.svc.Signup(ctx, "4.4.4.4", tok, signup("friend"))
	if err != nil || u.Role != "user" || !u.InvitedBy.Valid || u.InvitedBy.Int64 != admin {
		t.Fatalf("user = %+v %v", u, err)
	}
	if u.DefaultGroupID.Valid {
		t.Fatal("instance signup must not set a default group")
	}
	if n, _ := e.q.CountGroupMembers(ctx, 1); n != 0 {
		t.Fatal("unexpected membership")
	}
}

func TestFailedSignupDoesNotConsumeInvite(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin := e.user("admin", "admin")
	_, tok := e.instanceInvite(admin, 1, 1)

	_, err := e.svc.Signup(ctx, "5.5.5.5", tok, signup("ADMIN")) // taken, case-insensitive
	if !errors.Is(err, auth.ErrUsernameTaken) {
		t.Fatalf("taken = %v", err)
	}
	var ve *auth.ValidationError
	if _, err = e.svc.Signup(ctx, "5.5.5.5", tok, SignupInput{Username: "ok-name", DisplayName: "x", Email: "ok@example.com", Password: "short"}); !errors.As(err, &ve) {
		t.Fatalf("weak password = %v", err)
	}
	if p, _ := e.svc.Preview(ctx, tok); !p.Valid {
		t.Fatal("failed signups consumed the invite")
	}
	if _, err := e.svc.Signup(ctx, "5.5.5.5", tok, signup("fresh")); err != nil {
		t.Fatal(err)
	}
}

// The consume step must be atomic: with N concurrent signups on an invite
// with M uses, exactly M succeed and use_count never exceeds max_uses.
func TestConcurrentSignupsRespectMaxUses(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin := e.user("admin", "admin")
	const maxUses, workers = 3, 12
	c, tok := e.instanceInvite(admin, maxUses, 1)
	// Keep the limiter out of the way: this test is about the invite counter.
	var wg sync.WaitGroup
	var ok, invalid atomic.Int32
	for i := range workers {
		wg.Go(func() {
			_, err := e.svc.Signup(ctx, fmt.Sprintf("10.0.0.%d", i), tok, signup(fmt.Sprintf("racer%d", i)))
			switch {
			case err == nil:
				ok.Add(1)
			case apierr.Is(err, "invite_invalid"):
				invalid.Add(1)
			default:
				t.Errorf("worker %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	if ok.Load() != maxUses || invalid.Load() != workers-maxUses {
		t.Fatalf("ok=%d invalid=%d", ok.Load(), invalid.Load())
	}
	var count int
	_ = e.db.QueryRowContext(ctx, "SELECT use_count FROM invites WHERE id = ?", c.Invite.ID).Scan(&count)
	if count != maxUses {
		t.Fatalf("use_count = %d", count)
	}
	var users int
	_ = e.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE username LIKE 'racer%'").Scan(&users)
	if users != maxUses {
		t.Fatalf("created users = %d", users)
	}
}

func TestConcurrentAcceptsRespectMaxUses(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	alice := e.user("alice", "user")
	gid := e.group(alice)
	const maxUses, workers = 2, 8
	_, tok := e.groupInvite(alice, gid, maxUses, 1)
	ids := make([]int64, workers)
	for i := range ids {
		ids[i] = e.user(fmt.Sprintf("u%d", i), "user")
	}
	var wg sync.WaitGroup
	var ok atomic.Int32
	for i := range workers {
		wg.Go(func() {
			if _, err := e.svc.Accept(ctx, fmt.Sprintf("10.0.1.%d", i), ids[i], tok); err == nil {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	if ok.Load() != maxUses {
		t.Fatalf("successful accepts = %d, want %d", ok.Load(), maxUses)
	}
	if n, _ := e.q.CountGroupMembers(ctx, gid); n != 1+maxUses {
		t.Fatalf("members = %d", n)
	}
}

func TestInvalidInviteAttemptsAreRateLimited(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	bob := e.user("bob", "user")
	var rl *auth.RateLimitedError
	var err error
	for range 10 {
		_, err = e.svc.Signup(ctx, "6.6.6.6", strings.Repeat("C", 43), signup("x-user"))
		if errors.As(err, &rl) {
			break
		}
		wantCode(t, err, "invite_invalid")
	}
	if rl == nil || rl.RetryAfter <= 0 {
		t.Fatalf("never rate limited: %v", err)
	}
	// Accept shares the bucket, but other clients are unaffected.
	if _, err := e.svc.Accept(ctx, "6.6.6.6", bob, strings.Repeat("C", 43)); !errors.As(err, &rl) {
		t.Fatalf("accept from limited ip = %v", err)
	}
	if _, err := e.svc.Accept(ctx, "7.7.7.7", bob, strings.Repeat("C", 43)); !apierr.Is(err, "invite_invalid") {
		t.Fatalf("accept from other ip = %v", err)
	}
}

// The guarded UPDATE is the last line of defense independent of the
// service-level checks: it must refuse used-up, revoked and expired invites.
func TestConsumeQueryGuards(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin := e.user("admin", "admin")
	now := e.clock().Unix()
	mk := func(maxUses, expiresAt int64, revoked bool) int64 {
		c, _ := e.instanceInvite(admin, 1, 1)
		if _, err := e.db.ExecContext(ctx, "UPDATE invites SET max_uses = ?, expires_at = ?, revoked_at = ? WHERE id = ?",
			maxUses, expiresAt, sql.NullInt64{Int64: now, Valid: revoked}, c.Invite.ID); err != nil {
			t.Fatal(err)
		}
		return c.Invite.ID
	}
	consume := func(id int64) int64 {
		n, err := e.q.ConsumeInvite(ctx, sqlc.ConsumeInviteParams{ID: id, ExpiresAt: now})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	once := mk(1, now+60, false)
	if consume(once) != 1 || consume(once) != 0 {
		t.Fatal("single-use invite must be consumable exactly once")
	}
	if consume(mk(5, now+60, true)) != 0 {
		t.Fatal("revoked invite consumed")
	}
	if consume(mk(5, now, false)) != 0 {
		t.Fatal("expired invite consumed")
	}
}

// --- Authority at use time (invites carry their creator's authority) ---

// setGroupRole changes a membership role directly, bypassing the services (and
// their revocation), to prove the use-time check on its own.
func (e *env) setGroupRole(gid, uid int64, role string) {
	e.t.Helper()
	if _, err := e.db.Exec(`UPDATE group_members SET role = 'member' WHERE group_id = ? AND role = 'owner'`, gid); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE group_members SET role = ? WHERE group_id = ? AND user_id = ?`, role, gid, uid); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) useCount(id int64) (n int) {
	e.t.Helper()
	if err := e.db.QueryRow(`SELECT use_count FROM invites WHERE id = ?`, id).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestGroupInviteDiesWhenCreatorIsNoLongerOwner(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	alice, bob, joiner := e.user("alice", "user"), e.user("bob", "user"), e.user("joiner", "user")
	gid := e.group(alice)
	if _, err := e.db.Exec(`INSERT INTO group_members (group_id, user_id, role, joined_at) VALUES (?, ?, 'member', 1)`, gid, bob); err != nil {
		t.Fatal(err)
	}
	c, tok := e.groupInvite(alice, gid, 5, 24)
	e.setGroupRole(gid, bob, "owner") // alice is demoted behind the invite's back

	if p, _ := e.svc.Preview(ctx, tok); p.Valid {
		t.Fatal("preview must not offer an invite whose creator lost ownership")
	}
	_, err := e.svc.Accept(ctx, "1.1.1.1", joiner, tok)
	wantCode(t, err, "invite_invalid")
	_, err = e.svc.Signup(ctx, "1.1.1.2", tok, signup("fresh"))
	wantCode(t, err, "invite_invalid")
	if e.useCount(c.Invite.ID) != 0 {
		t.Fatal("a rejected invite must not be spent")
	}
	var n int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM users WHERE username = 'fresh'`).Scan(&n)
	if n != 0 {
		t.Fatal("signup created a user from an unauthorized invite")
	}
	// Regaining ownership restores the creator's authority (the row is unrevoked).
	e.setGroupRole(gid, alice, "owner")
	if _, err := e.svc.Accept(ctx, "1.1.1.3", joiner, tok); err != nil {
		t.Fatalf("owner again: %v", err)
	}
}

func TestGroupInviteDiesWhenCreatorLeftTheGroupIsDisabledOrDeleted(t *testing.T) {
	for name, mutate := range map[string]func(e *env, gid, creator int64){
		"left": func(e *env, gid, creator int64) {
			_, _ = e.db.Exec(`DELETE FROM group_members WHERE group_id = ? AND user_id = ?`, gid, creator)
		},
		"disabled": func(e *env, _, creator int64) {
			_, _ = e.db.Exec(`UPDATE users SET disabled_at = 5 WHERE id = ?`, creator)
		},
		"deleted": func(e *env, _, creator int64) { _, _ = e.db.Exec(`DELETE FROM users WHERE id = ?`, creator) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			ctx := context.Background()
			alice, joiner := e.user("alice", "user"), e.user("joiner", "user")
			gid := e.group(alice)
			bob := e.user("bob", "user")
			if _, err := e.db.Exec(`INSERT INTO group_members (group_id, user_id, role, joined_at) VALUES (?, ?, 'member', 1)`, gid, bob); err != nil {
				t.Fatal(err)
			}
			_, tok := e.groupInvite(alice, gid, 5, 24)
			if name == "deleted" {
				// FK ON DELETE SET NULL keeps the invite row with no creator.
				e.setGroupRole(gid, bob, "owner")
			}
			mutate(e, gid, alice)
			_, err := e.svc.Accept(ctx, "1.1.1.1", joiner, tok)
			wantCode(t, err, "invite_invalid")
			_, err = e.svc.Signup(ctx, "1.1.1.2", tok, signup("fresh"))
			wantCode(t, err, "invite_invalid")
		})
	}
}

func TestInstanceInviteNeedsAnEnabledAdminCreator(t *testing.T) {
	for name, mutate := range map[string]func(e *env, admin int64){
		"demoted":  func(e *env, a int64) { _, _ = e.db.Exec(`UPDATE users SET role = 'user' WHERE id = ?`, a) },
		"disabled": func(e *env, a int64) { _, _ = e.db.Exec(`UPDATE users SET disabled_at = 5 WHERE id = ?`, a) },
		"deleted":  func(e *env, a int64) { _, _ = e.db.Exec(`DELETE FROM users WHERE id = ?`, a) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			ctx := context.Background()
			admin := e.user("admin", "admin")
			c, tok := e.instanceInvite(admin, 3, 24)
			if _, err := e.svc.Signup(ctx, "1.1.1.1", tok, signup("first")); err != nil {
				t.Fatalf("valid while the admin is intact: %v", err)
			}
			mutate(e, admin)
			if p, _ := e.svc.Preview(ctx, tok); p.Valid {
				t.Fatal("preview offered an unauthorized invite")
			}
			_, err := e.svc.Signup(ctx, "1.1.1.2", tok, signup("second"))
			wantCode(t, err, "invite_invalid")
			if got := e.useCount(c.Invite.ID); got != 1 {
				t.Fatalf("use_count = %d, want 1", got)
			}
		})
	}
}

func TestAdminListsAndRevokesEveryInviteKind(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, alice := e.user("admin", "admin"), e.user("alice", "user")
	gid := e.group(alice)
	ci, itok := e.instanceInvite(admin, 1, 24)
	cg, gtok := e.groupInvite(alice, gid, 1, 24)

	for kind, want := range map[string]int{"": 1, KindInstance: 1, KindGroup: 1, KindAll: 2} {
		list, err := e.svc.ListInvites(ctx, kind)
		if err != nil || len(list) != want {
			t.Fatalf("ListInvites(%q) = %d invites, %v; want %d", kind, len(list), err, want)
		}
	}
	if _, err := e.svc.ListInvites(ctx, "bogus"); err == nil {
		t.Fatal("unknown kind must be rejected")
	}
	all, _ := e.svc.ListInvites(ctx, KindAll)
	var seen int
	for _, inv := range all {
		switch inv.ID {
		case cg.Invite.ID:
			seen++
			if inv.Kind != KindGroup || inv.GroupID == nil || *inv.GroupID != gid || inv.GroupName != "Crew" || inv.CreatedBy != "alice" {
				t.Fatalf("group invite = %+v", inv)
			}
		case ci.Invite.ID:
			seen++
			if inv.Kind != KindInstance || inv.GroupID != nil {
				t.Fatalf("instance invite = %+v", inv)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("both invites must be listed, saw %d", seen)
	}

	if err := e.svc.RevokeInvite(ctx, cg.Invite.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RevokeInvite(ctx, cg.Invite.ID); err != nil { // idempotent
		t.Fatal(err)
	}
	wantCode(t, e.svc.RevokeInvite(ctx, 9999), "not_found")
	if p, _ := e.svc.Preview(ctx, gtok); p.Valid {
		t.Fatal("revoked group invite still valid")
	}
	if err := e.svc.RevokeInvite(ctx, ci.Invite.ID); err != nil {
		t.Fatal(err)
	}
	if p, _ := e.svc.Preview(ctx, itok); p.Valid {
		t.Fatal("revoked instance invite still valid")
	}
}

func TestGroupInviteAcceptCleansUpPendingJoinRequest(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	alice, bob := e.user("alice", "user"), e.user("bob", "user")
	gid := e.group(alice)

	if err := e.groups.SendJoinRequest(ctx, alice, gid, "bob"); err != nil {
		t.Fatal(err)
	}
	if reqs, err := e.groups.ListJoinRequests(ctx, bob); err != nil || len(reqs) != 1 {
		t.Fatalf("pending reqs before link accept = %+v %v", reqs, err)
	}

	_, tok := e.groupInvite(alice, gid, 2, 1)
	if _, err := e.svc.Accept(ctx, "127.0.0.1", bob, tok); err != nil {
		t.Fatal(err)
	}
	if reqs, err := e.groups.ListJoinRequests(ctx, bob); err != nil || len(reqs) != 0 {
		t.Fatalf("pending reqs survived group invite accept: %+v %v", reqs, err)
	}
}

func TestSignupRefusedByKratosGivesTheUseBack(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin := e.user("admin", "admin")
	c, tok := e.instanceInvite(admin, 1, 24)
	// An identity without a local user: only Kratos knows the address is taken.
	e.kratos.AddIdentity(kratostest.Identity{Username: "someone", Email: "taken@example.com"})

	in := signup("fresh")
	in.Email = "Taken@example.com"
	_, err := e.svc.Signup(ctx, "1.1.1.1", tok, in)
	wantCode(t, err, "account_exists")

	for _, tc := range []struct{ email, password, code string }{
		{"no-at-sign", "password-123", "email_invalid"},
		{"fresh@example.com", "breached-password", "password_rejected"},
	} {
		in := signup("fresh")
		in.Email, in.Password = tc.email, tc.password
		var ve *auth.ValidationError
		if _, err := e.svc.Signup(ctx, "1.1.1.2", tok, in); !errors.As(err, &ve) || ve.Code != tc.code {
			t.Fatalf("%s = %v", tc.code, err)
		}
	}
	e.kratos.SetDown(true)
	if _, err := e.svc.Signup(ctx, "1.1.1.3", tok, signup("fresh")); !errors.Is(err, kratos.ErrUnavailable) {
		t.Fatalf("kratos down = %v", err)
	}
	e.kratos.SetDown(false)
	if got := e.useCount(c.Invite.ID); got != 0 {
		t.Fatalf("failed signups cost %d uses", got)
	}
	var n int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("users = %d, %v; want only the admin", n, err)
	}
	if _, err := e.svc.Signup(ctx, "1.1.1.4", tok, signup("fresh")); err != nil {
		t.Fatalf("the invite must still work: %v", err)
	}
}

func TestSignupNeedsARegistrar(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin := e.user("admin", "admin")
	_, tok := e.instanceInvite(admin, 1, 24)
	central := New(Deps{DB: e.db, Auth: auth.NewService(auth.ServiceDeps{DB: e.db}), Limiter: e.limiter, Now: e.clock})
	if central.SignupAllowed() || !e.svc.SignupAllowed() {
		t.Fatal("SignupAllowed must follow the registrar")
	}
	_, err := central.Signup(ctx, "1.1.1.1", tok, signup("fresh"))
	wantCode(t, err, "registration_disabled")

	e.kratos.DisableRegistration()
	_, err = e.svc.Signup(ctx, "1.1.1.1", tok, signup("fresh"))
	wantCode(t, err, "registration_disabled")
	if p, _ := e.svc.Preview(ctx, tok); !p.Valid {
		t.Fatal("the invite was spent")
	}
}

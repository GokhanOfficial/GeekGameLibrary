// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
)

func TestUpdateProfile(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	uid := f.addUser(t, "alice", RoleUser)
	tr, dark, hue, name := "tr", "dark", int64(200), "  Alice A. "
	u, err := f.svc.UpdateProfile(ctx, uid, ProfileUpdate{DisplayName: &name, LocaleSet: true, Locale: &tr, Theme: &dark, AvatarHue: &hue})
	if err != nil || u.DisplayName != "Alice A." || u.Locale.String != "tr" || u.Theme != "dark" || u.AvatarHue != 200 {
		t.Fatalf("UpdateProfile = %+v %v", u, err)
	}
	// Partial update keeps other fields; explicit null clears the locale.
	u, err = f.svc.UpdateProfile(ctx, uid, ProfileUpdate{LocaleSet: true})
	if err != nil || u.Locale.Valid || u.Theme != "dark" || u.DisplayName != "Alice A." {
		t.Fatalf("partial update = %+v %v", u, err)
	}
	bad := []ProfileUpdate{
		{LocaleSet: true, Locale: ptr("de")},
		{Theme: ptr("neon")},
		{AvatarHue: ptr(int64(360))},
		{AvatarHue: ptr(int64(-1))},
		{DisplayName: ptr("")},
	}
	for i, b := range bad {
		var ve *ValidationError
		if _, err := f.svc.UpdateProfile(ctx, uid, b); !errors.As(err, &ve) {
			t.Errorf("bad update %d = %v", i, err)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestJanitorDeletesExpired(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	uid := f.addUser(t, "alice", RoleUser)
	now := f.clock.Now().Unix()
	if _, err := f.db.Exec(`INSERT INTO pending_auth (token_hash, user_id, store, expires_at, created_at) VALUES (x'01', ?, 'gog', ?, 0), (x'02', ?, 'gog', ?, 0)`, uid, now-1, uid, now+600); err != nil {
		t.Fatal(err)
	}
	j := NewJanitor(f.db, testLimiter(f.clock), f.clock.Now, nil)
	if err := j.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var pending int
	_ = f.db.QueryRow(`SELECT COUNT(*) FROM pending_auth`).Scan(&pending)
	if pending != 1 {
		t.Fatalf("pending = %d, want 1", pending)
	}

	// Run stops when the context ends.
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { j.Run(runCtx, time.Hour); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestUpdateProfileDefaultGroup(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	uid := f.addUser(t, "alice", RoleUser)
	other := f.addUser(t, "bob", RoleUser)
	mkGroup := func(owner int64) int64 {
		gid, err := f.q.CreateGroup(ctx, sqlc.CreateGroupParams{Name: "G", CreatedAt: 1})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.q.AddGroupMember(ctx, sqlc.AddGroupMemberParams{GroupID: gid, UserID: owner, Role: "owner", JoinedAt: 1}); err != nil {
			t.Fatal(err)
		}
		return gid
	}
	mine, theirs := mkGroup(uid), mkGroup(other)

	u, err := f.svc.UpdateProfile(ctx, uid, ProfileUpdate{DefaultGroupSet: true, DefaultGroupID: &mine})
	if err != nil || !u.DefaultGroupID.Valid || u.DefaultGroupID.Int64 != mine {
		t.Fatalf("set default = %+v %v", u, err)
	}
	// A group I am not in (or that does not exist) is rejected the same way, and nothing changes.
	name := "Changed"
	for _, gid := range []int64{theirs, theirs + 1000} {
		var ve *ValidationError
		_, err = f.svc.UpdateProfile(ctx, uid, ProfileUpdate{DisplayName: &name, DefaultGroupSet: true, DefaultGroupID: &gid})
		if !errors.As(err, &ve) || ve.Code != "default_group_invalid" {
			t.Fatalf("foreign default = %v", err)
		}
	}
	if u, _ := f.svc.User(ctx, uid); u.DisplayName == "Changed" || u.DefaultGroupID.Int64 != mine {
		t.Fatalf("rejected update leaked changes: %+v", u)
	}
	// Absent leaves it alone; explicit null clears it.
	if u, _ := f.svc.UpdateProfile(ctx, uid, ProfileUpdate{Theme: new("dark")}); !u.DefaultGroupID.Valid {
		t.Fatal("default cleared by unrelated update")
	}
	u, err = f.svc.UpdateProfile(ctx, uid, ProfileUpdate{DefaultGroupSet: true})
	if err != nil || u.DefaultGroupID.Valid {
		t.Fatalf("clear default = %+v %v", u, err)
	}
}

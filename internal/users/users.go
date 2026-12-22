// SPDX-License-Identifier: AGPL-3.0-or-later

// Package users implements instance-admin user management: listing,
// disabling and deletion, with the guards that keep the instance
// administrable (D8): the last enabled admin cannot be disabled or deleted,
// and admins cannot disable or delete themselves. Every guard is checked
// inside the write transaction, so concurrent requests cannot race past it.
// Roles are not managed here: they come from the Kratos identity (D34).
package users

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/apierr"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/groups"
)

// AccountUnlinker forgets a user's store accounts at the stores, best effort.
// It must log and swallow failures; it removes no rows.
type AccountUnlinker interface {
	UnlinkAllForUser(ctx context.Context, userID int64)
}

// Service implements admin user operations.
type Service struct {
	db       *sql.DB
	q        *sqlc.Queries
	now      func() time.Time
	unlinker AccountUnlinker
}

// WithAccountUnlinker returns a copy of s that unlinks a user's store
// accounts at the stores before deleting the user.
func (s *Service) WithAccountUnlinker(u AccountUnlinker) *Service {
	c := *s
	c.unlinker = u
	return &c
}

// New returns a Service. now defaults to time.Now.
func New(db *sql.DB, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{db: db, q: sqlc.New(db), now: now}
}

// User is the admin view of an account.
type User struct {
	ID          int64
	Username    string
	DisplayName string
	Role        string
	AvatarHue   int64
	InvitedBy   *int64
	CreatedAt   time.Time
	DisabledAt  *time.Time
	GroupCount  int64
}

func toUser(id int64, username, displayName, role string, hue int64, invitedBy sql.NullInt64, createdAt int64, disabledAt sql.NullInt64, groupCount int64) User {
	u := User{
		ID: id, Username: username, DisplayName: displayName, Role: role, AvatarHue: hue,
		CreatedAt: time.Unix(createdAt, 0).UTC(), GroupCount: groupCount,
	}
	if invitedBy.Valid {
		u.InvitedBy = &invitedBy.Int64
	}
	if disabledAt.Valid {
		t := time.Unix(disabledAt.Int64, 0).UTC()
		u.DisabledAt = &t
	}
	return u
}

// List returns all users, oldest first.
func (s *Service) List(ctx context.Context) ([]User, error) {
	rows, err := s.q.ListUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("users: list: %w", err)
	}
	out := make([]User, 0, len(rows))
	for _, r := range rows {
		out = append(out, toUser(r.ID, r.Username, r.DisplayName, r.Role, r.AvatarHue, r.InvitedBy, r.CreatedAt, r.DisabledAt, r.GroupCount))
	}
	return out, nil
}

// PatchInput is a partial admin update; nil fields are left unchanged.
type PatchInput struct {
	Disabled *bool
}

func errLastAdmin() error {
	return apierr.Conflict("last_admin", "At least one enabled admin must remain.")
}

// Patch changes a user's disabled state. The state is read on every request,
// so disabling takes effect at once for sessions that are already open.
func (s *Service) Patch(ctx context.Context, actorID, targetID int64, in PatchInput) (User, error) {
	err := s.inTx(ctx, func(q *sqlc.Queries) error {
		t, err := q.GetUserByID(ctx, targetID)
		if errors.Is(err, sql.ErrNoRows) {
			return apierr.ErrNotFound()
		}
		if err != nil {
			return fmt.Errorf("users: get: %w", err)
		}
		enabledAdmin := t.Role == auth.RoleAdmin && !t.DisabledAt.Valid
		disabling := in.Disabled != nil && *in.Disabled

		if disabling && targetID == actorID {
			return apierr.Conflict("cannot_disable_self", "You cannot disable your own account.")
		}
		if enabledAdmin && disabling {
			n, err := q.CountEnabledAdmins(ctx)
			if err != nil {
				return fmt.Errorf("users: count admins: %w", err)
			}
			if n <= 1 {
				return errLastAdmin()
			}
		}
		if in.Disabled != nil && *in.Disabled != t.DisabledAt.Valid {
			var at sql.NullInt64
			if *in.Disabled {
				at = sql.NullInt64{Int64: s.now().Unix(), Valid: true}
			}
			if err := q.SetUserDisabledAt(ctx, sqlc.SetUserDisabledAtParams{DisabledAt: at, ID: targetID}); err != nil {
				return fmt.Errorf("users: set disabled: %w", err)
			}
		}
		if disabling {
			// Invite links and pending join requests carry their creator's
			// authority, which a disabled user no longer has. Re-enabling does
			// not bring them back.
			if err := s.revokeInvites(ctx, q, targetID); err != nil {
				return err
			}
			if err := q.DeleteGroupJoinRequestsByUser(ctx, targetID); err != nil {
				return fmt.Errorf("users: revoke join requests: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return User{}, err
	}
	r, err := s.q.GetAdminUser(ctx, targetID)
	if err != nil {
		return User{}, fmt.Errorf("users: reload: %w", err)
	}
	return toUser(r.ID, r.Username, r.DisplayName, r.Role, r.AvatarHue, r.InvitedBy, r.CreatedAt, r.DisabledAt, r.GroupCount), nil
}

// Delete removes a user and, through foreign keys, their store
// accounts, credentials and ownerships. Groups they own pass to the
// longest-standing other member or are deleted when nobody else is in them.
// Before the rows go, the stores are told to forget the user's linked
// accounts (best effort), because the credentials needed for that are
// deleted with them.
func (s *Service) Delete(ctx context.Context, actorID, targetID int64) error {
	if s.unlinker != nil {
		// Run the guards first so a rejected deletion leaves the accounts linked.
		if err := s.checkDeletable(ctx, s.q, actorID, targetID); err != nil {
			return err
		}
		s.unlinker.UnlinkAllForUser(ctx, targetID)
	}
	return s.inTx(ctx, func(q *sqlc.Queries) error {
		if err := s.checkDeletable(ctx, q, actorID, targetID); err != nil {
			return err
		}
		if err := s.revokeInvites(ctx, q, targetID); err != nil {
			return err
		}
		if err := groups.ResolveOwnedGroups(ctx, q, targetID, s.now()); err != nil {
			return err
		}
		if _, err := q.DeleteUser(ctx, targetID); err != nil {
			return fmt.Errorf("users: delete: %w", err)
		}
		return nil
	})
}

// checkDeletable applies the deletion guards inside the caller's transaction.
func (s *Service) checkDeletable(ctx context.Context, q *sqlc.Queries, actorID, targetID int64) error {
	t, err := q.GetUserByID(ctx, targetID)
	if errors.Is(err, sql.ErrNoRows) {
		return apierr.ErrNotFound()
	}
	if err != nil {
		return fmt.Errorf("users: get: %w", err)
	}
	if targetID == actorID {
		return apierr.Conflict("cannot_delete_self", "You cannot delete your own account.")
	}
	if t.Role == auth.RoleAdmin && !t.DisabledAt.Valid {
		n, err := q.CountEnabledAdmins(ctx)
		if err != nil {
			return fmt.Errorf("users: count admins: %w", err)
		}
		if n <= 1 {
			return errLastAdmin()
		}
	}
	return nil
}

func (s *Service) revokeInvites(ctx context.Context, q *sqlc.Queries, userID int64) error {
	if _, err := q.RevokeUserInvites(ctx, sqlc.RevokeUserInvitesParams{
		RevokedAt: sql.NullInt64{Int64: s.now().Unix(), Valid: true}, CreatedBy: sql.NullInt64{Int64: userID, Valid: true},
	}); err != nil {
		return fmt.Errorf("users: revoke invites: %w", err)
	}
	return nil
}

func (s *Service) inTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("users: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(s.q.WithTx(tx)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("users: commit: %w", err)
	}
	return nil
}

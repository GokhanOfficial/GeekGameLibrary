// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
)

var (
	// ErrNotFound means the resource does not exist or is not the caller's.
	ErrNotFound = errors.New("auth: not found")
	// ErrUsernameTaken means the username exists (case-insensitively).
	ErrUsernameTaken = errors.New("auth: username taken")
)

// RateLimitedError means too many failed attempts; retry after RetryAfter.
type RateLimitedError struct {
	RetryAfter time.Duration
}

func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("auth: rate limited, retry after %s", e.RetryAfter)
}

// ServiceDeps are the collaborators of Service.
type ServiceDeps struct {
	DB     *sql.DB
	Admins AdminPolicy
	Now    func() time.Time // defaults to time.Now
	Log    *slog.Logger     // defaults to slog.Default()
}

// Service implements account operations. HTTP handlers stay thin and call it.
type Service struct {
	db     *sql.DB
	q      *sqlc.Queries
	admins AdminPolicy
	now    func() time.Time
	log    *slog.Logger
}

// NewService returns a Service.
func NewService(d ServiceDeps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	return &Service{db: d.DB, q: sqlc.New(d.DB), admins: d.Admins, now: d.Now, log: d.Log}
}

// User returns a user by id, or ErrNotFound.
func (s *Service) User(ctx context.Context, id int64) (sqlc.User, error) {
	u, err := s.q.GetUserByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return sqlc.User{}, ErrNotFound
	}
	if err != nil {
		return sqlc.User{}, fmt.Errorf("auth: get user: %w", err)
	}
	return u, nil
}

// Supported profile values.
var (
	Locales = []string{"en", "tr"}
	Themes  = []string{"light", "dark", "system"}
)

// ProfileUpdate is a partial profile change; nil fields are left unchanged.
// LocaleSet with a nil Locale clears the locale (follow the browser).
type ProfileUpdate struct {
	DisplayName *string
	LocaleSet   bool
	Locale      *string
	Theme       *string
	AvatarHue   *int64
	// DefaultGroupSet with a nil DefaultGroupID clears the default group;
	// otherwise the user must be a member of that group.
	DefaultGroupSet bool
	DefaultGroupID  *int64
	HideObscure     *bool
}

// UpdateProfile applies a partial profile update and returns the new user.
func (s *Service) UpdateProfile(ctx context.Context, userID int64, up ProfileUpdate) (sqlc.User, error) {
	var name string
	if up.DisplayName != nil {
		n, err := ValidateDisplayName(*up.DisplayName)
		if err != nil {
			return sqlc.User{}, err
		}
		name = n
	}
	if up.LocaleSet && up.Locale != nil && !contains(Locales, *up.Locale) {
		return sqlc.User{}, &ValidationError{"locale", "locale_invalid", "Locale must be one of: en, tr."}
	}
	if up.Theme != nil && !contains(Themes, *up.Theme) {
		return sqlc.User{}, &ValidationError{"theme", "theme_invalid", "Theme must be one of: light, dark, system."}
	}
	if up.AvatarHue != nil && (*up.AvatarHue < 0 || *up.AvatarHue > 359) {
		return sqlc.User{}, &ValidationError{"avatarHue", "avatar_hue_invalid", "Avatar hue must be between 0 and 359."}
	}
	err := s.inTx(ctx, func(q *sqlc.Queries) error {
		u, err := q.GetUserByID(ctx, userID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("auth: get user: %w", err)
		}
		p := sqlc.UpdateUserProfileParams{
			DisplayName: u.DisplayName, Locale: u.Locale, Theme: u.Theme, AvatarHue: u.AvatarHue, HideObscure: u.HideObscure, ID: u.ID,
		}
		if up.DisplayName != nil {
			p.DisplayName = name
		}
		if up.LocaleSet {
			p.Locale = sql.NullString{}
			if up.Locale != nil {
				p.Locale = sql.NullString{String: *up.Locale, Valid: true}
			}
		}
		if up.Theme != nil {
			p.Theme = *up.Theme
		}
		if up.AvatarHue != nil {
			p.AvatarHue = *up.AvatarHue
		}
		if up.HideObscure != nil {
			if *up.HideObscure {
				p.HideObscure = 1
			} else {
				p.HideObscure = 0
			}
		}
		if err := q.UpdateUserProfile(ctx, p); err != nil {
			return fmt.Errorf("auth: update profile: %w", err)
		}
		if up.DefaultGroupSet {
			return setDefaultGroup(ctx, q, u.ID, up.DefaultGroupID)
		}
		return nil
	})
	if err != nil {
		return sqlc.User{}, err
	}
	return s.User(ctx, userID)
}

// setDefaultGroup validates membership and stores the user's default group.
// A missing group and a group the user is not in are indistinguishable.
func setDefaultGroup(ctx context.Context, q *sqlc.Queries, userID int64, groupID *int64) error {
	var v sql.NullInt64
	if groupID != nil {
		_, err := q.GetMembership(ctx, sqlc.GetMembershipParams{GroupID: *groupID, UserID: userID})
		if errors.Is(err, sql.ErrNoRows) {
			return &ValidationError{"defaultGroupId", "default_group_invalid", "Choose a group you belong to."}
		}
		if err != nil {
			return fmt.Errorf("auth: check membership: %w", err)
		}
		v = sql.NullInt64{Int64: *groupID, Valid: true}
	}
	if err := q.SetUserDefaultGroup(ctx, sqlc.SetUserDefaultGroupParams{DefaultGroupID: v, ID: userID}); err != nil {
		return fmt.Errorf("auth: set default group: %w", err)
	}
	return nil
}

// inTx runs fn in a write transaction (the driver begins IMMEDIATE).
func (s *Service) inTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("auth: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(s.q.WithTx(tx)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("auth: commit: %w", err)
	}
	return nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

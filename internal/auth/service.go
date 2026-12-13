// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
)

var (
	// ErrInvalidCredentials covers unknown user, wrong password and disabled
	// account alike, so responses do not reveal which one applied.
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	// ErrAlreadySetUp means first-run setup was attempted after a user exists.
	ErrAlreadySetUp = errors.New("auth: instance is already set up")
	// ErrSetupTokenInvalid means the instance requires a setup token
	// (GGL_SETUP_TOKEN) and the request carried none or a wrong one.
	ErrSetupTokenInvalid = errors.New("auth: setup token missing or invalid")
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
	DB      *sql.DB
	Hasher  *Hasher
	Limiter *LoginLimiter
	Now     func() time.Time // defaults to time.Now
	Log     *slog.Logger     // defaults to slog.Default()
	// SetupToken, when non-empty, must accompany first-run setup.
	SetupToken string
}

// Service implements account operations. HTTP handlers stay thin and call it.
type Service struct {
	db      *sql.DB
	q       *sqlc.Queries
	hasher  *Hasher
	limiter *LoginLimiter
	now     func() time.Time
	log     *slog.Logger

	setupTokenHash [sha256.Size]byte // SHA-256 of the configured token; zero value unused
	setupToken     bool
}

// NewService returns a Service.
func NewService(d ServiceDeps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	s := &Service{db: d.DB, q: sqlc.New(d.DB), hasher: d.Hasher, limiter: d.Limiter, now: d.Now, log: d.Log}
	if d.SetupToken != "" {
		s.setupToken, s.setupTokenHash = true, sha256.Sum256([]byte(d.SetupToken))
	}
	return s
}

// SetupTokenRequired reports whether first-run setup needs a setup token.
func (s *Service) SetupTokenRequired() bool { return s.setupToken }

// checkSetupToken compares the supplied token with the configured one. Both
// sides are hashed first, so neither the length nor a matching prefix leaks
// through timing. Guesses share one global budget in addition to the
// per-IP one: an attacker cannot spread them over many addresses. The
// returned attempt must be settled by the caller.
func (s *Service) checkSetupToken(ip, token string) (*Attempt, error) {
	att, retry, ok := s.limiter.begin(ipKey(ip), setupLimitKey)
	if !ok {
		return nil, &RateLimitedError{RetryAfter: retry}
	}
	got := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(got[:], s.setupTokenHash[:]) != 1 {
		att.Fail()
		return nil, ErrSetupTokenInvalid
	}
	return att, nil
}

// setupLimitKey is the limiter's username bucket for setup token guesses; '#'
// cannot occur in usernames.
const setupLimitKey = "#setup"

// NewUser is the input for creating an account.
type NewUser struct {
	Username    string
	DisplayName string
	Password    string
	Role        string // RoleAdmin or RoleUser
	InvitedBy   *int64
}

// PrepareUser validates u and hashes the password, returning insert
// parameters. Hashing is slow, so do it before opening a write transaction,
// then call InsertUser inside it (for example together with consuming an
// invite and joining a group).
func (s *Service) PrepareUser(ctx context.Context, u NewUser) (sqlc.CreateUserParams, error) {
	if err := ValidateUsername(u.Username); err != nil {
		return sqlc.CreateUserParams{}, err
	}
	name, err := ValidateDisplayName(u.DisplayName)
	if err != nil {
		return sqlc.CreateUserParams{}, err
	}
	if err := ValidatePassword(u.Password); err != nil {
		return sqlc.CreateUserParams{}, err
	}
	if u.Role != RoleAdmin && u.Role != RoleUser {
		return sqlc.CreateUserParams{}, fmt.Errorf("auth: unknown role %q", u.Role)
	}
	hash, err := s.hasher.Hash(ctx, u.Password)
	if err != nil {
		return sqlc.CreateUserParams{}, err
	}
	now := s.now().Unix()
	p := sqlc.CreateUserParams{
		Username:          u.Username,
		DisplayName:       name,
		PasswordHash:      hash,
		Role:              u.Role,
		PasswordChangedAt: now,
		CreatedAt:         now,
	}
	if u.InvitedBy != nil {
		p.InvitedBy = sql.NullInt64{Int64: *u.InvitedBy, Valid: true}
	}
	return p, nil
}

// InsertUser inserts a prepared user with q (which may be bound to a
// transaction) and returns its id. A duplicate username gives
// ErrUsernameTaken.
func InsertUser(ctx context.Context, q *sqlc.Queries, p sqlc.CreateUserParams) (int64, error) {
	id, err := q.CreateUser(ctx, p)
	if err != nil {
		if isUniqueViolation(err) {
			return 0, ErrUsernameTaken
		}
		return 0, fmt.Errorf("auth: insert user: %w", err)
	}
	return id, nil
}

func isUniqueViolation(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && (se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE || se.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY)
}

// NeedsSetup reports whether no user exists yet.
func (s *Service) NeedsSetup(ctx context.Context) (bool, error) {
	n, err := s.q.CountUsers(ctx)
	if err != nil {
		return false, fmt.Errorf("auth: count users: %w", err)
	}
	return n == 0, nil
}

// SetupInput is the first-run form.
type SetupInput struct {
	Username    string
	DisplayName string
	Password    string
	// Token is the setup token; checked only when the instance has one.
	Token string
	// IP is the client address, for rate-limiting token guesses.
	IP string
}

// Setup creates the first user as admin. The emptiness check and the insert
// run in one immediate (write-locked) transaction, so concurrent attempts
// cannot create two admins; every loser gets ErrAlreadySetUp.
func (s *Service) Setup(ctx context.Context, in SetupInput) (sqlc.User, error) {
	if needs, err := s.NeedsSetup(ctx); err != nil {
		return sqlc.User{}, err
	} else if !needs {
		return sqlc.User{}, ErrAlreadySetUp // cheap early exit before hashing
	}
	if s.setupToken {
		att, err := s.checkSetupToken(in.IP, in.Token)
		if err != nil {
			return sqlc.User{}, err
		}
		defer att.Succeed() // a correct token clears the global bucket
	}
	p, err := s.PrepareUser(ctx, NewUser{Username: in.Username, DisplayName: in.DisplayName, Password: in.Password, Role: RoleAdmin})
	if err != nil {
		return sqlc.User{}, err
	}
	var id int64
	err = s.inTx(ctx, func(q *sqlc.Queries) error {
		n, err := q.CountUsers(ctx)
		if err != nil {
			return fmt.Errorf("auth: count users: %w", err)
		}
		if n > 0 {
			return ErrAlreadySetUp
		}
		id, err = InsertUser(ctx, q, p)
		return err
	})
	if err != nil {
		return sqlc.User{}, err
	}
	return s.User(ctx, id)
}

// Login checks a username and password for the client at ip. It applies the
// login rate limit, spends equal time on unknown usernames, rejects disabled
// accounts, and upgrades the stored hash when parameters changed.
func (s *Service) Login(ctx context.Context, ip, username, password string) (sqlc.User, error) {
	// The attempt is reserved before any hashing, so parallel requests count
	// against the budget while still in flight, not only once they have failed.
	att, retry, ok := s.limiter.Begin(ip, username)
	if !ok {
		return sqlc.User{}, &RateLimitedError{RetryAfter: retry}
	}
	defer att.Release() // no-op once settled; covers errors and a busy hasher
	if len(password) > PasswordMaxBytes {
		att.Fail()
		return sqlc.User{}, ErrInvalidCredentials
	}
	var (
		u     sqlc.User
		found bool
	)
	if ValidateUsername(username) == nil {
		var err error
		u, err = s.q.GetUserByUsername(ctx, username)
		switch {
		case err == nil:
			found = true
		case !errors.Is(err, sql.ErrNoRows):
			return sqlc.User{}, fmt.Errorf("auth: get user: %w", err)
		}
	}
	if !found || u.PasswordHash == "" {
		if err := s.hasher.VerifyDummy(ctx, password); err != nil {
			return sqlc.User{}, err
		}
		att.Fail()
		return sqlc.User{}, ErrInvalidCredentials
	}
	match, rehash, err := s.hasher.Verify(ctx, password, u.PasswordHash)
	if err != nil {
		return sqlc.User{}, fmt.Errorf("auth: verify password for user %d: %w", u.ID, err)
	}
	if !match {
		att.Fail()
		return sqlc.User{}, ErrInvalidCredentials
	}
	if u.DisabledAt.Valid {
		return sqlc.User{}, ErrInvalidCredentials
	}
	att.Succeed()
	if rehash {
		s.upgradeHash(ctx, u.ID, password)
	}
	return u, nil
}

func (s *Service) upgradeHash(ctx context.Context, userID int64, password string) {
	hash, err := s.hasher.Hash(ctx, password)
	if err == nil {
		err = s.q.UpdateUserPasswordHash(ctx, sqlc.UpdateUserPasswordHashParams{PasswordHash: hash, ID: userID})
	}
	if err != nil {
		s.log.WarnContext(ctx, "password rehash failed", "user_id", userID, "err", err)
	}
}

// ChangePassword verifies the current password, sets the new one and revokes
// every other session of the user in the same transaction. Failed current
// password checks count against the user's login rate limit bucket.
func (s *Service) ChangePassword(ctx context.Context, p Principal, current, next string) error {
	limitKey := "#" + strconv.FormatInt(p.UserID, 10) // '#' cannot occur in usernames
	att, retry, ok := s.limiter.Begin("", limitKey)
	if !ok {
		return &RateLimitedError{RetryAfter: retry}
	}
	defer att.Release()
	u, err := s.User(ctx, p.UserID)
	if err != nil {
		return err
	}
	if u.PasswordHash == "" {
		return ErrPasswordNotSet
	}
	match := false
	if len(current) <= PasswordMaxBytes {
		match, _, err = s.hasher.Verify(ctx, current, u.PasswordHash)
		if err != nil {
			return fmt.Errorf("auth: verify password for user %d: %w", u.ID, err)
		}
	}
	if !match {
		att.Fail()
		return ErrInvalidCredentials
	}
	att.Succeed()
	if err := ValidatePassword(next); err != nil {
		return err
	}
	hash, err := s.hasher.Hash(ctx, next)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(q *sqlc.Queries) error {
		if err := q.UpdateUserPassword(ctx, sqlc.UpdateUserPasswordParams{
			PasswordHash: hash, PasswordChangedAt: s.now().Unix(), ID: u.ID,
		}); err != nil {
			return fmt.Errorf("auth: update password: %w", err)
		}
		return revokeAll(ctx, q, u.ID, &p.SessionID)
	})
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

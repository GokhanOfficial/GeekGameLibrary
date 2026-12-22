// SPDX-License-Identifier: AGPL-3.0-or-later

// Package invites implements instance and group invite links (D8). A link
// carries a random 32-byte token; only its SHA-256 is stored, and the URL is
// returned exactly once, at creation. Consuming an invite is a guarded UPDATE
// inside the same transaction as the membership or user insert, so concurrent
// uses can never exceed max_uses and a failed insert never spends a use.
package invites

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/apierr"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/groups"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
)

// Invite kinds.
const (
	KindInstance = "instance"
	KindGroup    = "group"
)

// KindAll selects both kinds when listing as an admin.
const KindAll = "all"

// Invite statuses as listed to owners and admins.
const (
	StatusActive  = "active"
	StatusExpired = "expired"
	StatusRevoked = "revoked"
	StatusUsed    = "used"
)

// Creation limits.
const (
	MaxUsesLimit        = 50
	MaxExpiryHoursLimit = 720
	tokenBytes          = 32
	tokenLen            = 43 // unpadded base64url of 32 bytes
)

// Registrar creates the identity behind an invited account. kratos.Client
// implements it.
type Registrar interface {
	Register(ctx context.Context, in kratos.Registration) (identityID string, err error)
}

// Deps are the collaborators of Service.
type Deps struct {
	DB   *sql.DB
	Auth *auth.Service
	// Registrar is nil when accounts are created elsewhere (a central Kratos):
	// invite links then only work for people who can already sign in.
	Registrar Registrar
	// Limiter budgets invalid-invite attempts per client IP. It must not be the
	// login limiter, so spraying invite tokens cannot lock logins out.
	Limiter *auth.LoginLimiter
	BaseURL string // public URL; links are relative paths when empty
	Now     func() time.Time
}

// Service implements invite operations.
type Service struct {
	db      *sql.DB
	q       *sqlc.Queries
	auth    *auth.Service
	reg     Registrar
	limiter *auth.LoginLimiter
	baseURL string
	now     func() time.Time
}

// New returns a Service.
func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{
		db: d.DB, q: sqlc.New(d.DB), auth: d.Auth, reg: d.Registrar, limiter: d.Limiter,
		baseURL: strings.TrimRight(d.BaseURL, "/"), now: d.Now,
	}
}

// CreateInput is the creation request.
type CreateInput struct {
	MaxUses        int
	ExpiresInHours int
}

// Invite is an invite as listed. It never contains the token.
type Invite struct {
	ID        int64
	Status    string
	MaxUses   int64
	UseCount  int64
	ExpiresAt time.Time
	RevokedAt *time.Time
	CreatedAt time.Time
	CreatedBy string // creator's display name; empty when the creator was deleted
	Kind      string // KindInstance or KindGroup
	GroupID   *int64 // group invites only
	GroupName string // group invites only
}

// Created is a new invite plus its one-time URL.
type Created struct {
	Invite Invite
	URL    string
}

func validate(in CreateInput) error {
	if in.MaxUses < 1 || in.MaxUses > MaxUsesLimit {
		return &auth.ValidationError{Field: "maxUses", Code: "invite_max_uses_invalid", Message: "Max uses must be between 1 and 50."}
	}
	if in.ExpiresInHours < 1 || in.ExpiresInHours > MaxExpiryHoursLimit {
		return &auth.ValidationError{Field: "expiresInHours", Code: "invite_expiry_invalid", Message: "Expiry must be between 1 and 720 hours."}
	}
	return nil
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func newToken() (string, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("invites: token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func (s *Service) url(token string) string { return s.baseURL + "/invite/" + token }

// CreateGroupInvite creates an invite to the group (owner only).
func (s *Service) CreateGroupInvite(ctx context.Context, actorID, groupID int64, in CreateInput) (Created, error) {
	if err := validate(in); err != nil {
		return Created{}, err
	}
	return s.create(ctx, actorID, in, KindGroup, sql.NullInt64{Int64: groupID, Valid: true}, func(q *sqlc.Queries) error {
		return requireGroupOwner(ctx, q, actorID, groupID)
	})
}

// CreateInstanceInvite creates an instance sign-up invite. The caller must
// already be authorized as an admin.
func (s *Service) CreateInstanceInvite(ctx context.Context, actorID int64, in CreateInput) (Created, error) {
	if err := validate(in); err != nil {
		return Created{}, err
	}
	return s.create(ctx, actorID, in, KindInstance, sql.NullInt64{}, nil)
}

func (s *Service) create(ctx context.Context, actorID int64, in CreateInput, kind string, groupID sql.NullInt64, check func(*sqlc.Queries) error) (Created, error) {
	token, err := newToken()
	if err != nil {
		return Created{}, err
	}
	now := s.now()
	expires := now.Add(time.Duration(in.ExpiresInHours) * time.Hour)
	var (
		id      int64
		creator string
	)
	err = s.inTx(ctx, func(q *sqlc.Queries) error {
		if check != nil {
			if err := check(q); err != nil {
				return err
			}
		}
		var err error
		id, err = q.CreateInvite(ctx, sqlc.CreateInviteParams{
			TokenHash: hashToken(token), Kind: kind, GroupID: groupID,
			CreatedBy: sql.NullInt64{Int64: actorID, Valid: true},
			MaxUses:   int64(in.MaxUses), ExpiresAt: expires.Unix(), CreatedAt: now.Unix(),
		})
		if err != nil {
			return fmt.Errorf("invites: create: %w", err)
		}
		u, err := q.GetUserByID(ctx, actorID)
		if err != nil {
			return fmt.Errorf("invites: load creator: %w", err)
		}
		creator = u.DisplayName
		return nil
	})
	if err != nil {
		return Created{}, err
	}
	return Created{
		Invite: Invite{
			ID: id, Status: StatusActive, MaxUses: int64(in.MaxUses),
			ExpiresAt: time.Unix(expires.Unix(), 0).UTC(), CreatedAt: time.Unix(now.Unix(), 0).UTC(),
			CreatedBy: creator, Kind: kind, GroupID: nullToPtr(groupID),
		},
		URL: s.url(token),
	}, nil
}

func nullToPtr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	return &n.Int64
}

func requireGroupOwner(ctx context.Context, q *sqlc.Queries, userID, groupID int64) error {
	mem, err := q.GetMembership(ctx, sqlc.GetMembershipParams{GroupID: groupID, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return apierr.ErrNotFound()
	}
	if err != nil {
		return fmt.Errorf("invites: membership: %w", err)
	}
	if mem.Role != groups.RoleOwner {
		return apierr.Forbidden("forbidden", "Only the group owner can do this.")
	}
	return nil
}

// ListGroupInvites lists a group's invites, newest first (owner only).
func (s *Service) ListGroupInvites(ctx context.Context, actorID, groupID int64) ([]Invite, error) {
	if err := requireGroupOwner(ctx, s.q, actorID, groupID); err != nil {
		return nil, err
	}
	rows, err := s.q.ListGroupInvites(ctx, sql.NullInt64{Int64: groupID, Valid: true})
	if err != nil {
		return nil, fmt.Errorf("invites: list: %w", err)
	}
	out := make([]Invite, 0, len(rows))
	now := s.now().Unix()
	for _, r := range rows {
		inv := toInvite(now, r.ID, r.MaxUses, r.UseCount, r.ExpiresAt, r.RevokedAt, r.CreatedAt, r.CreatorName)
		inv.Kind, inv.GroupID = KindGroup, &groupID
		out = append(out, inv)
	}
	return out, nil
}

// ListInvites lists invites for the instance admin, newest first. kind is
// KindInstance (also the default for ""), KindGroup or KindAll.
func (s *Service) ListInvites(ctx context.Context, kind string) ([]Invite, error) {
	filter := kind
	switch kind {
	case "", KindInstance:
		filter = KindInstance
	case KindGroup:
	case KindAll:
		filter = ""
	default:
		return nil, &auth.ValidationError{Field: "kind", Code: "invite_kind_invalid", Message: "Kind must be one of: all, instance, group."}
	}
	rows, err := s.q.ListInvites(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("invites: list: %w", err)
	}
	out := make([]Invite, 0, len(rows))
	now := s.now().Unix()
	for _, r := range rows {
		inv := toInvite(now, r.ID, r.MaxUses, r.UseCount, r.ExpiresAt, r.RevokedAt, r.CreatedAt, r.CreatorName)
		inv.Kind, inv.GroupID, inv.GroupName = r.Kind, nullToPtr(r.GroupID), r.GroupName.String
		out = append(out, inv)
	}
	return out, nil
}

func toInvite(now, id, maxUses, useCount, expiresAt int64, revokedAt sql.NullInt64, createdAt int64, creator sql.NullString) Invite {
	inv := Invite{
		ID: id, MaxUses: maxUses, UseCount: useCount,
		ExpiresAt: time.Unix(expiresAt, 0).UTC(), CreatedAt: time.Unix(createdAt, 0).UTC(),
		CreatedBy: creator.String,
	}
	switch {
	case revokedAt.Valid:
		t := time.Unix(revokedAt.Int64, 0).UTC()
		inv.RevokedAt = &t
		inv.Status = StatusRevoked
	case useCount >= maxUses:
		inv.Status = StatusUsed
	case expiresAt <= now:
		inv.Status = StatusExpired
	default:
		inv.Status = StatusActive
	}
	return inv
}

// RevokeGroupInvite revokes one of the group's invites (owner only). Revoking
// twice is fine.
func (s *Service) RevokeGroupInvite(ctx context.Context, actorID, groupID, inviteID int64) error {
	return s.inTx(ctx, func(q *sqlc.Queries) error {
		if err := requireGroupOwner(ctx, q, actorID, groupID); err != nil {
			return err
		}
		n, err := q.RevokeGroupInvite(ctx, sqlc.RevokeGroupInviteParams{
			RevokedAt: sql.NullInt64{Int64: s.now().Unix(), Valid: true}, ID: inviteID,
			GroupID: sql.NullInt64{Int64: groupID, Valid: true},
		})
		if err != nil {
			return fmt.Errorf("invites: revoke: %w", err)
		}
		if n == 0 {
			return apierr.ErrNotFound()
		}
		return nil
	})
}

// RevokeInvite revokes any invite, either kind (instance admin). Revoking
// twice is fine.
func (s *Service) RevokeInvite(ctx context.Context, inviteID int64) error {
	n, err := s.q.RevokeInvite(ctx, sqlc.RevokeInviteParams{
		RevokedAt: sql.NullInt64{Int64: s.now().Unix(), Valid: true}, ID: inviteID,
	})
	if err != nil {
		return fmt.Errorf("invites: revoke: %w", err)
	}
	if n == 0 {
		return apierr.ErrNotFound()
	}
	return nil
}

// Preview is the public view of an invite link. An invalid link (unknown,
// malformed, expired, revoked or used up) is the zero value: it reveals
// nothing about why.
type Preview struct {
	Kind      string
	GroupName string
	Valid     bool
}

// Preview describes a link without consuming it.
func (s *Service) Preview(ctx context.Context, token string) (Preview, error) {
	row, ok, err := s.find(ctx, s.q, token)
	if err != nil {
		return Preview{}, err
	}
	if !ok || !row.valid(s.now()) {
		return Preview{}, nil
	}
	return Preview{Kind: row.Kind, GroupName: row.GroupName.String, Valid: true}, nil
}

type inviteRow sqlc.GetInviteByTokenHashRow

// valid reports whether the link may be used right now. Besides revocation,
// use count and expiry, the creator must still hold the authority the invite
// was minted with: a group invite needs its creator to be an enabled user who
// still owns the group, an instance invite an enabled admin. Deleted creators
// (NULL) never qualify. Checked at use time inside the consuming transaction,
// so a link cannot outlive its creator's role.
func (r inviteRow) valid(now time.Time) bool {
	return !r.RevokedAt.Valid && r.UseCount < r.MaxUses && r.ExpiresAt > now.Unix() && r.creatorAuthorized()
}

func (r inviteRow) creatorAuthorized() bool {
	if !r.CreatedBy.Valid || !r.CreatorRole.Valid || r.CreatorDisabledAt.Valid {
		return false
	}
	switch r.Kind {
	case KindInstance:
		return r.CreatorRole.String == auth.RoleAdmin
	case KindGroup:
		return r.CreatorGroupRole.String == groups.RoleOwner
	}
	return false
}

func (s *Service) find(ctx context.Context, q *sqlc.Queries, token string) (inviteRow, bool, error) {
	if len(token) != tokenLen {
		return inviteRow{}, false, nil
	}
	row, err := q.GetInviteByTokenHash(ctx, hashToken(token))
	if errors.Is(err, sql.ErrNoRows) {
		return inviteRow{}, false, nil
	}
	if err != nil {
		return inviteRow{}, false, fmt.Errorf("invites: lookup: %w", err)
	}
	return inviteRow(row), true, nil
}

func errInvalid() error {
	return apierr.NotFound("invite_invalid", "This invite link is invalid or has expired.")
}

// consume spends one use inside tx. Zero rows means another request won the
// race (or the invite lapsed): the link is invalid.
func (s *Service) consume(ctx context.Context, q *sqlc.Queries, id int64) error {
	n, err := q.ConsumeInvite(ctx, sqlc.ConsumeInviteParams{ID: id, ExpiresAt: s.now().Unix()})
	if err != nil {
		return fmt.Errorf("invites: consume: %w", err)
	}
	if n == 0 {
		return errInvalid()
	}
	return nil
}

// begin reserves one invite attempt for the client IP against the invite
// budget (separate from login). Settle it with settle.
func (s *Service) begin(ip string) (*auth.Attempt, error) {
	att, retry, ok := s.limiter.Begin(ip, "")
	if !ok {
		return nil, &auth.RateLimitedError{RetryAfter: retry}
	}
	return att, nil
}

// settle records an invalid-invite attempt as a failure against the client IP
// and gives every other outcome's reservation back.
func settle(att *auth.Attempt, err error) {
	if apierr.Is(err, "invite_invalid") {
		att.Fail()
		return
	}
	att.Release()
}

// Joined is the group a user joined through an invite.
type Joined struct {
	GroupID   int64
	GroupName string
}

// Accept lets a signed-in user join the invite's group. Instance invites are
// for new accounts only. Invalid-link attempts are rate-limited per client IP.
func (s *Service) Accept(ctx context.Context, ip string, userID int64, token string) (_ Joined, err error) {
	att, err := s.begin(ip)
	if err != nil {
		return Joined{}, err
	}
	defer func() { settle(att, err) }()
	var out Joined
	err = s.inTx(ctx, func(q *sqlc.Queries) error {
		row, ok, err := s.find(ctx, q, token)
		if err != nil {
			return err
		}
		if !ok || !row.valid(s.now()) {
			return errInvalid()
		}
		if row.Kind != KindGroup {
			return apierr.Conflict("instance_invite", "This invite creates new accounts; sign out to use it.")
		}
		if err := s.consume(ctx, q, row.ID); err != nil {
			return err
		}
		if err := groups.Join(ctx, q, row.GroupID.Int64, userID, groups.RoleMember, s.now()); err != nil {
			return err
		}
		out = Joined{GroupID: row.GroupID.Int64, GroupName: row.GroupName.String}
		return nil
	})
	if err != nil {
		return Joined{}, err
	}
	return out, nil
}

// SignupInput is the account form submitted with an invite.
type SignupInput struct {
	Username    string
	DisplayName string
	Email       string
	Password    string
}

// SignupAllowed reports whether invite links can create accounts.
func (s *Service) SignupAllowed() bool { return s.reg != nil }

// Signup registers an identity from an invite, creates its user and, for group
// invites, joins the group. The use is spent before Kratos is called, so
// parallel sign-ups cannot exceed max_uses, and given back when the
// registration fails, so a taken username or a weak password never costs one.
// Kratos is only reached with a valid invite. The caller still has to sign in.
func (s *Service) Signup(ctx context.Context, ip, token string, in SignupInput) (_ sqlc.User, err error) {
	if s.reg == nil {
		return sqlc.User{}, apierr.Forbidden("registration_disabled", "Accounts are managed by the sign-in service. Sign in to use this invite.")
	}
	att, err := s.begin(ip)
	if err != nil {
		return sqlc.User{}, err
	}
	defer func() { settle(att, err) }()

	if row, ok, err := s.find(ctx, s.q, token); err != nil {
		return sqlc.User{}, err
	} else if !ok || !row.valid(s.now()) {
		return sqlc.User{}, errInvalid()
	}
	reg, err := s.validateSignup(ctx, in)
	if err != nil {
		return sqlc.User{}, err
	}

	var inv inviteRow
	err = s.inTx(ctx, func(q *sqlc.Queries) error {
		row, ok, err := s.find(ctx, q, token)
		if err != nil {
			return err
		}
		if !ok || !row.valid(s.now()) {
			return errInvalid()
		}
		inv = row
		return s.consume(ctx, q, row.ID)
	})
	if err != nil {
		return sqlc.User{}, err
	}

	identityID, err := s.reg.Register(ctx, reg)
	if err != nil {
		// The refund must survive a client that hung up meanwhile.
		if rerr := s.q.RefundInvite(context.WithoutCancel(ctx), inv.ID); rerr != nil {
			return sqlc.User{}, fmt.Errorf("invites: refund: %w", errors.Join(rerr, err))
		}
		return sqlc.User{}, registerError(err)
	}

	// From here on the identity exists, so finish even if the client is gone.
	// Should this fail, the person can still sign in and gets a plain account.
	ctx = context.WithoutCancel(ctx)
	var user sqlc.User
	err = s.inTx(ctx, func(q *sqlc.Queries) error {
		id, err := s.auth.InsertIdentityUser(ctx, q, kratos.Identity{ID: identityID, Email: reg.Email, Username: reg.Username, Name: reg.Name}, nullToPtr(inv.CreatedBy))
		if err != nil {
			return err
		}
		if inv.Kind == KindGroup {
			if err := groups.Join(ctx, q, inv.GroupID.Int64, id, groups.RoleMember, s.now()); err != nil {
				return err
			}
		}
		user, err = q.GetUserByID(ctx, id)
		if err != nil {
			return fmt.Errorf("invites: load user: %w", err)
		}
		return nil
	})
	if err != nil {
		return sqlc.User{}, err
	}
	return user, nil
}

func (s *Service) validateSignup(ctx context.Context, in SignupInput) (kratos.Registration, error) {
	if err := auth.ValidateUsername(in.Username); err != nil {
		return kratos.Registration{}, err
	}
	name, err := auth.ValidateDisplayName(in.DisplayName)
	if err != nil {
		return kratos.Registration{}, err
	}
	email := strings.TrimSpace(in.Email)
	if len(email) > 320 || !strings.Contains(email, "@") {
		return kratos.Registration{}, errEmail()
	}
	if err := auth.ValidatePassword(in.Password); err != nil {
		return kratos.Registration{}, err
	}
	switch _, err := s.q.GetUserByUsername(ctx, in.Username); {
	case err == nil:
		return kratos.Registration{}, auth.ErrUsernameTaken
	case !errors.Is(err, sql.ErrNoRows):
		return kratos.Registration{}, fmt.Errorf("invites: check username: %w", err)
	}
	return kratos.Registration{Email: email, Username: in.Username, Name: name, Password: in.Password}, nil
}

func errEmail() error {
	return &auth.ValidationError{Field: "email", Code: "email_invalid", Message: "Enter a valid email address."}
}

// registerError translates a Kratos refusal to an API error.
func registerError(err error) error {
	switch {
	case errors.Is(err, kratos.ErrIdentityExists):
		return apierr.Conflict("account_exists", "An account with this email or username already exists.")
	case errors.Is(err, kratos.ErrEmailInvalid):
		return errEmail()
	case errors.Is(err, kratos.ErrPasswordRejected):
		return &auth.ValidationError{Field: "password", Code: "password_rejected", Message: "This password is not allowed. Choose a different one."}
	case errors.Is(err, kratos.ErrRegistrationDisabled):
		return apierr.Forbidden("registration_disabled", "The sign-in service does not accept new accounts.")
	case errors.Is(err, kratos.ErrRegistrationRejected):
		return &auth.ValidationError{Field: "username", Code: "registration_rejected", Message: "The sign-in service rejected these details."}
	}
	return err
}

func (s *Service) inTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("invites: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(s.q.WithTx(tx)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("invites: commit: %w", err)
	}
	return nil
}

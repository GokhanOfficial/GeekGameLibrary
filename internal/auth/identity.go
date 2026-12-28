// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
)

// DefaultAdminRoleName is the metadata_public.role value that grants admin.
const DefaultAdminRoleName = "admin"

var (
	// ErrAccountDisabled means the identity belongs to a disabled user.
	ErrAccountDisabled = errors.New("auth: account is disabled")
	// ErrLinkAmbiguous means more than one existing user matches the identity.
	// Linking stops rather than guess whose data it is.
	ErrLinkAmbiguous = errors.New("auth: several users match the identity")
)

// AdminPolicy decides who is an instance admin. It fails closed: an identity
// is an admin only when it matches one of the two rules.
type AdminPolicy struct {
	// RoleName is compared with metadata_public.role, which only the Kratos
	// admin API can write. Empty means DefaultAdminRoleName.
	RoleName string
	// Emails is a fallback list. It only counts for verified addresses, because
	// users can edit their own email trait.
	Emails []string
}

// IsAdmin applies the policy.
func (p AdminPolicy) IsAdmin(id kratos.Identity) bool {
	role := p.RoleName
	if role == "" {
		role = DefaultAdminRoleName
	}
	if id.Role == role {
		return true
	}
	return id.EmailVerified && id.Email != "" &&
		slices.ContainsFunc(p.Emails, func(e string) bool { return strings.EqualFold(e, id.Email) })
}

func (p AdminPolicy) role(id kratos.Identity) string {
	if p.IsAdmin(id) {
		return RoleAdmin
	}
	return RoleUser
}

// ResolveIdentity returns the user behind a Kratos identity. An identity seen
// for the first time is linked to the matching user of the former OIDC
// sign-in, or gets a new user. The stored role follows the identity: the
// returned one is always decided from id, and the column is updated to match
// because group and invite rules read it.
func (s *Service) ResolveIdentity(ctx context.Context, id kratos.Identity) (sqlc.User, error) {
	if id.ID == "" {
		return sqlc.User{}, errors.New("auth: identity without id")
	}
	u, err := s.q.GetUserByKratosID(ctx, kratosID(id.ID))
	if errors.Is(err, sql.ErrNoRows) {
		u, err = s.adoptIdentity(ctx, id)
	}
	if err != nil {
		return sqlc.User{}, fmt.Errorf("auth: resolve identity: %w", err)
	}
	if role := s.admins.role(id); u.Role != role {
		if err := s.changeRole(ctx, u, role); err != nil {
			return sqlc.User{}, fmt.Errorf("auth: update role: %w", err)
		}
		s.log.InfoContext(ctx, "user role changed by identity", "user_id", u.ID, "role", role)
		u.Role = role
	}
	if u.DisabledAt.Valid {
		return sqlc.User{}, ErrAccountDisabled
	}
	return u, nil
}

// changeRole stores a new role. A former admin's instance invites are revoked
// with it, so they do not come back to life if the role returns.
func (s *Service) changeRole(ctx context.Context, u sqlc.User, role string) error {
	return db.InTx(ctx, s.db, func(q *sqlc.Queries) error {
		if err := q.UpdateUserRole(ctx, sqlc.UpdateUserRoleParams{Role: role, ID: u.ID}); err != nil {
			return err
		}
		if u.Role != RoleAdmin {
			return nil
		}
		_, err := q.RevokeUserInstanceInvites(ctx, sqlc.RevokeUserInstanceInvitesParams{
			RevokedAt: sql.NullInt64{Int64: s.now().Unix(), Valid: true},
			CreatedBy: sql.NullInt64{Int64: u.ID, Valid: true},
		})
		return err
	})
}

// adoptIdentity links or creates the user for an identity in one write
// transaction, so parallel first requests cannot create two users.
func (s *Service) adoptIdentity(ctx context.Context, id kratos.Identity) (sqlc.User, error) {
	var (
		out    sqlc.User
		linked bool
	)
	err := db.InTx(ctx, s.db, func(q *sqlc.Queries) error {
		var err error
		if out, err = q.GetUserByKratosID(ctx, kratosID(id.ID)); err == nil || !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		userID, err := findLegacyUser(ctx, q, id)
		if err != nil {
			return err
		}
		if userID != 0 {
			linked = true
			n, err := q.LinkUserToKratos(ctx, sqlc.LinkUserToKratosParams{KratosID: kratosID(id.ID), ID: userID})
			if err != nil {
				return fmt.Errorf("link user: %w", err)
			}
			if n != 1 {
				return fmt.Errorf("link user %d: already linked", userID)
			}
		} else if userID, err = s.InsertIdentityUser(ctx, q, id, nil); err != nil {
			return err
		}
		out, err = q.GetUserByID(ctx, userID)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrLinkAmbiguous) {
			s.log.WarnContext(ctx, "identity matches several existing users; link it with ggl link-user", "identity_id", id.ID)
		}
		return sqlc.User{}, err
	}
	if linked {
		s.log.InfoContext(ctx, "existing user linked to identity", "user_id", out.ID, "identity_id", id.ID)
	}
	return out, nil
}

// findLegacyUser looks for the user this identity had before Kratos, by verified
// email. Zero means there is none.
func findLegacyUser(ctx context.Context, q *sqlc.Queries, id kratos.Identity) (int64, error) {
	if !id.EmailVerified || id.Email == "" {
		return 0, nil
	}
	ids, err := q.ListUnlinkedUsersByLegacyEmail(ctx, id.Email)
	if err != nil {
		return 0, fmt.Errorf("find user by email: %w", err)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	return only(ids)
}

func only(ids []int64) (int64, error) {
	if len(ids) != 1 {
		return 0, ErrLinkAmbiguous
	}
	return ids[0], nil
}

// InsertIdentityUser creates the user for a new identity with q, which may be
// bound to a transaction. A taken username gets a numeric suffix.
func (s *Service) InsertIdentityUser(ctx context.Context, q *sqlc.Queries, id kratos.Identity, invitedBy *int64) (int64, error) {
	base := sanitizeUsername(id.Username, id.Email)
	p := sqlc.CreateUserParams{
		DisplayName: sanitizeDisplayName(id.Name, base),
		Role:        s.admins.role(id),
		CreatedAt:   s.now().Unix(),
		AvatarHue:   avatarHue(id.ID),
		KratosID:    kratosID(id.ID),
	}
	if invitedBy != nil {
		p.InvitedBy = sql.NullInt64{Int64: *invitedBy, Valid: true}
	}
	for attempt := range 25 {
		p.Username = usernameCandidate(base, attempt)
		_, err := q.GetUserByUsername(ctx, p.Username)
		if err == nil {
			continue // taken
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("auth: check username: %w", err)
		}
		uid, err := q.CreateUser(ctx, p)
		if err != nil {
			return 0, fmt.Errorf("auth: insert user: %w", err)
		}
		return uid, nil
	}
	return 0, ErrUsernameTaken
}

// LinkUser points an existing user at a Kratos identity. It is the operator's
// manual path (ggl link-user) for accounts no automatic rule can match.
func (s *Service) LinkUser(ctx context.Context, username, identityID string) error {
	return db.InTx(ctx, s.db, func(q *sqlc.Queries) error {
		u, err := q.GetUserByUsername(ctx, username)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("auth: get user: %w", err)
		}
		other, err := q.GetUserByKratosID(ctx, kratosID(identityID))
		if err == nil && other.ID != u.ID {
			return fmt.Errorf("identity is already linked to user %q; delete that user in the admin panel first", other.Username)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("auth: get user by identity: %w", err)
		}
		if _, err := q.SetUserKratosID(ctx, sqlc.SetUserKratosIDParams{KratosID: kratosID(identityID), ID: u.ID}); err != nil {
			return fmt.Errorf("auth: link user: %w", err)
		}
		return nil
	})
}

func kratosID(id string) sql.NullString { return sql.NullString{String: id, Valid: id != ""} }

func avatarHue(identityID string) int64 {
	sum := sha256.Sum256([]byte(identityID))
	return int64((int(sum[0])<<8 | int(sum[1])) % 360)
}

func usernameCandidate(base string, attempt int) string {
	if attempt == 0 {
		return base
	}
	var suffix string
	if attempt < 15 {
		suffix = "-" + strconv.Itoa(attempt+1)
	} else {
		var b [3]byte
		_, _ = rand.Read(b[:])
		suffix = "-" + hex.EncodeToString(b[:])
	}
	maxBase := UsernameMaxLen - len(suffix)
	if len(base) > maxBase {
		base = base[:maxBase]
	}
	return base + suffix
}

// sanitizeUsername derives a valid 3..32 char username from identity traits.
func sanitizeUsername(preferred, email string) string {
	candidates := []string{preferred}
	if local, _, ok := strings.Cut(email, "@"); ok {
		candidates = append(candidates, local)
	}
	for _, raw := range candidates {
		cleaned := cleanUsernameChars(raw)
		if len(cleaned) >= UsernameMinLen {
			if len(cleaned) > UsernameMaxLen {
				cleaned = cleaned[:UsernameMaxLen]
			}
			return cleaned
		}
		if len(cleaned) > 0 {
			padded := "u_" + cleaned
			for len(padded) < UsernameMinLen {
				padded += "0"
			}
			return padded
		}
	}
	return "user"
}

func cleanUsernameChars(raw string) string {
	raw = strings.TrimSpace(raw)
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-':
			b.WriteByte(c)
		case c == ' ':
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "._-")
}

// sanitizeDisplayName derives a valid 1..64 char display name from identity traits.
func sanitizeDisplayName(raw, fallback string) string {
	raw = strings.TrimSpace(raw)
	var b strings.Builder
	count := 0
	for _, r := range raw {
		if invalidDisplayRune(r) {
			continue
		}
		if count >= DisplayNameMaxChars {
			break
		}
		b.WriteRune(r)
		count++
	}
	out := strings.TrimSpace(b.String())
	if out != "" && utf8.ValidString(out) {
		return out
	}
	if fallback != "" {
		return fallback
	}
	return "User"
}

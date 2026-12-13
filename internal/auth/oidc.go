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
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
)

var (
	// ErrPasswordNotSet means an OIDC-only user attempted a local password change.
	ErrPasswordNotSet = errors.New("auth: account has no local password")
	// ErrAccountDisabled means a disabled user attempted to sign in via OIDC.
	ErrAccountDisabled = errors.New("auth: account is disabled")
	// ErrOIDCRegistrationDisabled means a new OIDC identity tried to sign in
	// while auto-registration is turned off.
	ErrOIDCRegistrationDisabled = errors.New("auth: oidc registration is disabled")
)

// OIDCIdentity is the verified identity returned by an OIDC provider.
type OIDCIdentity struct {
	Issuer      string `json:"issuer"`
	Subject     string `json:"subject"`
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
	Email       string `json:"email"`
}

// OIDCLoginResult is returned by ResolveOrCreateOIDCUser.
type OIDCLoginResult struct {
	User             sqlc.User
	NeedsSetupToken  bool
	SuggestedUser    string
	SuggestedDisplay string
}

// OIDCSetupInput completes first-run admin setup for a verified OIDC identity.
type OIDCSetupInput struct {
	Identity    OIDCIdentity
	Username    string // optional override
	DisplayName string // optional override
	Token       string
	IP          string
}

// ResolveOrCreateOIDCUser resolves an existing user linked to (issuer, subject),
// or provisions a new one. When no users exist yet and a setup token is
// configured, it returns NeedsSetupToken=true without creating a user so the
// caller can prompt for GGL_SETUP_TOKEN first.
func (s *Service) ResolveOrCreateOIDCUser(ctx context.Context, id OIDCIdentity, autoRegister bool) (OIDCLoginResult, error) {
	if id.Issuer == "" || id.Subject == "" {
		return OIDCLoginResult{}, fmt.Errorf("auth: missing oidc issuer or subject")
	}

	u, err := s.q.GetUserByOIDCIdentity(ctx, sqlc.GetUserByOIDCIdentityParams{
		Issuer:  id.Issuer,
		Subject: id.Subject,
	})
	if err == nil {
		if u.DisabledAt.Valid {
			return OIDCLoginResult{}, ErrAccountDisabled
		}
		return OIDCLoginResult{User: u}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return OIDCLoginResult{}, fmt.Errorf("auth: lookup oidc user: %w", err)
	}

	var (
		createdID       int64
		existingUser    *sqlc.User
		needsSetupToken bool
	)
	baseUser := SanitizeOIDCUsername(id.Username, id.Email)
	displayName := SanitizeOIDCDisplayName(id.DisplayName, baseUser)

	err = s.inTx(ctx, func(q *sqlc.Queries) error {
		// Re-check inside the write transaction in case two callbacks raced.
		if found, err := q.GetUserByOIDCIdentity(ctx, sqlc.GetUserByOIDCIdentityParams{
			Issuer:  id.Issuer,
			Subject: id.Subject,
		}); err == nil {
			if found.DisabledAt.Valid {
				return ErrAccountDisabled
			}
			existingUser = &found
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("auth: lookup oidc user: %w", err)
		}

		n, err := q.CountUsers(ctx)
		if err != nil {
			return fmt.Errorf("auth: count users: %w", err)
		}

		role := RoleUser
		if n == 0 {
			if s.setupToken {
				needsSetupToken = true
				return nil
			}
			role = RoleAdmin
		} else if !autoRegister {
			return ErrOIDCRegistrationDisabled
		}

		uid, err := s.insertOIDCUserTx(ctx, q, baseUser, displayName, role, id)
		if err != nil {
			return err
		}
		createdID = uid
		return nil
	})
	if err != nil {
		return OIDCLoginResult{}, err
	}
	if existingUser != nil {
		return OIDCLoginResult{User: *existingUser}, nil
	}
	if needsSetupToken {
		return OIDCLoginResult{
			NeedsSetupToken:  true,
			SuggestedUser:    baseUser,
			SuggestedDisplay: displayName,
		}, nil
	}
	created, err := s.User(ctx, createdID)
	if err != nil {
		return OIDCLoginResult{}, err
	}
	return OIDCLoginResult{User: created}, nil
}

// CompleteOIDCSetup verifies the setup token and creates the first instance
// admin linked to the verified OIDC identity.
func (s *Service) CompleteOIDCSetup(ctx context.Context, in OIDCSetupInput) (sqlc.User, error) {
	if in.Identity.Issuer == "" || in.Identity.Subject == "" {
		return sqlc.User{}, fmt.Errorf("auth: missing oidc issuer or subject")
	}
	if needs, err := s.NeedsSetup(ctx); err != nil {
		return sqlc.User{}, err
	} else if !needs {
		return sqlc.User{}, ErrAlreadySetUp
	}
	if s.setupToken {
		att, err := s.checkSetupToken(in.IP, in.Token)
		if err != nil {
			return sqlc.User{}, err
		}
		defer att.Succeed()
	}

	username := strings.TrimSpace(in.Username)
	if username == "" {
		username = SanitizeOIDCUsername(in.Identity.Username, in.Identity.Email)
	}
	if err := ValidateUsername(username); err != nil {
		return sqlc.User{}, err
	}

	displayName := in.DisplayName
	if strings.TrimSpace(displayName) == "" {
		displayName = SanitizeOIDCDisplayName(in.Identity.DisplayName, username)
	}
	displayName, err := ValidateDisplayName(displayName)
	if err != nil {
		return sqlc.User{}, err
	}

	var createdID int64
	err = s.inTx(ctx, func(q *sqlc.Queries) error {
		n, err := q.CountUsers(ctx)
		if err != nil {
			return fmt.Errorf("auth: count users: %w", err)
		}
		if n > 0 {
			return ErrAlreadySetUp
		}
		uid, err := s.insertOIDCUserTx(ctx, q, username, displayName, RoleAdmin, in.Identity)
		if err != nil {
			return err
		}
		createdID = uid
		return nil
	})
	if err != nil {
		return sqlc.User{}, err
	}
	return s.User(ctx, createdID)
}

func (s *Service) insertOIDCUserTx(ctx context.Context, q *sqlc.Queries, baseUsername, displayName, role string, id OIDCIdentity) (int64, error) {
	now := s.now().Unix()
	var uid int64
	for attempt := 0; attempt < 25; attempt++ {
		candidate := usernameCandidate(baseUsername, attempt)
		var err error
		uid, err = InsertUser(ctx, q, sqlc.CreateUserParams{
			Username:          candidate,
			DisplayName:       displayName,
			PasswordHash:      "", // OIDC-only account: no local password
			Role:              role,
			PasswordChangedAt: now,
			CreatedAt:         now,
		})
		if errors.Is(err, ErrUsernameTaken) {
			continue
		}
		if err != nil {
			return 0, err
		}
		break
	}
	if uid == 0 {
		return 0, ErrUsernameTaken
	}

	// Give the new user a deterministic, varied avatar hue from their subject.
	hue := oidcAvatarHue(id.Issuer, id.Subject)
	if err := q.UpdateUserProfile(ctx, sqlc.UpdateUserProfileParams{
		DisplayName: displayName,
		Theme:       "system",
		AvatarHue:   hue,
		ID:          uid,
	}); err != nil {
		return 0, fmt.Errorf("auth: set oidc avatar hue: %w", err)
	}

	if err := q.CreateOIDCIdentity(ctx, sqlc.CreateOIDCIdentityParams{
		UserID:    uid,
		Issuer:    id.Issuer,
		Subject:   id.Subject,
		Email:     id.Email,
		CreatedAt: now,
	}); err != nil {
		return 0, fmt.Errorf("auth: link oidc identity: %w", err)
	}
	return uid, nil
}

func oidcAvatarHue(issuer, subject string) int64 {
	sum := sha256.Sum256([]byte(issuer + "\x00" + subject))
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

// SanitizeOIDCUsername derives a valid 3..32 char username from OIDC claims.
func SanitizeOIDCUsername(preferred, email string) string {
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

// SanitizeOIDCDisplayName derives a valid 1..64 char display name from OIDC claims.
func SanitizeOIDCDisplayName(raw, fallback string) string {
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

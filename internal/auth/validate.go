// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Password and name limits.
const (
	PasswordMinChars    = 10
	PasswordMaxBytes    = 256
	UsernameMinLen      = 3
	UsernameMaxLen      = 32
	DisplayNameMaxChars = 64
)

// ValidationError is a user-facing input error. Code is stable and meant for
// i18n lookups in the UI; Message is a safe English fallback.
type ValidationError struct {
	Field   string
	Code    string
	Message string
}

func (e *ValidationError) Error() string { return e.Field + ": " + e.Message }

// ValidatePassword enforces the password policy: at least PasswordMinChars
// characters, at most PasswordMaxBytes bytes, valid UTF-8.
func ValidatePassword(pw string) error {
	switch {
	case !utf8.ValidString(pw):
		return &ValidationError{"password", "password_invalid", "Password contains invalid characters."}
	case len(pw) > PasswordMaxBytes:
		return &ValidationError{"password", "password_too_long", "Password must be at most 256 bytes."}
	case utf8.RuneCountInString(pw) < PasswordMinChars:
		return &ValidationError{"password", "password_too_short", "Password must be at least 10 characters."}
	}
	return nil
}

// ValidateUsername enforces 3 to 32 characters from [A-Za-z0-9_.-].
// Uniqueness is case-insensitive and enforced by the database.
func ValidateUsername(u string) error {
	if len(u) < UsernameMinLen || len(u) > UsernameMaxLen {
		return &ValidationError{"username", "username_length", "Username must be 3 to 32 characters."}
	}
	for i := 0; i < len(u); i++ {
		c := u[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-' {
			continue
		}
		return &ValidationError{"username", "username_chars", "Username may contain only letters, digits, '_', '.' and '-'."}
	}
	return nil
}

// ValidateDisplayName trims n and checks it is 1 to 64 characters without
// controls, formatting characters or line and paragraph separators.
func ValidateDisplayName(n string) (string, error) {
	raw := n
	n = strings.TrimSpace(n)
	if n == "" || !utf8.ValidString(n) || utf8.RuneCountInString(n) > DisplayNameMaxChars {
		return "", &ValidationError{"displayName", "display_name_length", "Display name must be 1 to 64 characters."}
	}
	for _, r := range raw {
		if invalidDisplayRune(r) {
			return "", &ValidationError{"displayName", "display_name_chars", "Display name contains invalid characters."}
		}
	}
	return n, nil
}

func invalidDisplayRune(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"errors"
	"strings"
	"testing"
)

func TestValidatePassword(t *testing.T) {
	good := []string{"0123456789", "ğüşiöçĞÜŞİ", strings.Repeat("a", 256)}
	bad := []string{"", "short", "123456789", strings.Repeat("a", 257), strings.Repeat("ğ", 129), "abcdefghi\xff"}
	for _, p := range good {
		if err := ValidatePassword(p); err != nil {
			t.Errorf("ValidatePassword(%q) = %v", p, err)
		}
	}
	for _, p := range bad {
		var ve *ValidationError
		if err := ValidatePassword(p); !errors.As(err, &ve) || ve.Field != "password" {
			t.Errorf("ValidatePassword(%q) = %v, want ValidationError", p, err)
		}
	}
}

func TestValidateUsername(t *testing.T) {
	good := []string{"abc", "Alice_01", "a.b-c", strings.Repeat("x", 32)}
	bad := []string{"", "ab", strings.Repeat("x", 33), "with space", "ümit", "a/b", "a@b", " abc"}
	for _, u := range good {
		if err := ValidateUsername(u); err != nil {
			t.Errorf("ValidateUsername(%q) = %v", u, err)
		}
	}
	for _, u := range bad {
		if err := ValidateUsername(u); err == nil {
			t.Errorf("ValidateUsername(%q) should fail", u)
		}
	}
}

func TestValidateDisplayName(t *testing.T) {
	if n, err := ValidateDisplayName("  Gökhan  "); err != nil || n != "Gökhan" {
		t.Fatalf("got %q %v", n, err)
	}
	for _, n := range []string{"", "   ", strings.Repeat("x", 65), "a\x00b", "a\nb", "a\u202eb", "a\u200bb", "a\u2028b", "a\u2029b", "a\u2028", "\u2029b"} {
		if _, err := ValidateDisplayName(n); err == nil {
			t.Errorf("ValidateDisplayName(%q) should fail", n)
		}
	}
}

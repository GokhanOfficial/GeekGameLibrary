// SPDX-License-Identifier: AGPL-3.0-or-later

// Package textfold prepares text for searching.
package textfold

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Fold lowercases and strips accents so that "ı"/"i" and "é"/"e" match. It
// mirrors fold in web/src/api/mock/library.ts, including Turkish casing of "I"/"İ".
func Fold(s string) string {
	s = strings.ToLowerSpecial(unicode.TurkishCase, s)
	s = norm.NFD.String(strings.ReplaceAll(s, "ı", "i"))
	return strings.Map(func(r rune) rune {
		if r >= 0x0300 && r <= 0x036F { // combining diacritical marks
			return -1
		}
		return r
	}, s)
}

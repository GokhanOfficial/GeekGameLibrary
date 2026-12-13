// SPDX-License-Identifier: AGPL-3.0-or-later

// Package matching attaches store products to canonical games.
//
// The fallback matcher compares normalized titles (decision D15). Its bias is
// toward not merging: two products that merely look alike stay separate
// games, because the admin can merge them by hand but a wrong automatic merge
// would show a friend as owning a game they do not have. IGDB-based matching
// arrives later and runs before this one.
package matching

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Normalize reduces a product title to a comparison key.
//
// Steps: Unicode compatibility decomposition with accents dropped, lower
// case, trademark symbols removed, apostrophes dropped, every other
// punctuation mark treated as a space, "&" read as "and", a leading article
// removed, multi-letter Roman numerals through XX turned into digits, and trailing
// packaging editions removed.
//
// Editions that are the same game with extra content are removed ("Game of
// the Year Edition", "Deluxe Edition", "Complete Edition"). Words that mark a
// different product are kept ("Remastered", "Definitive Edition", "Enhanced
// Edition", "HD", "Redux", "Remake"), and so are sequels and subtitles,
// because digits and every other word stay in the key: "Borderlands 2" and
// "Borderlands 3" never match.
func Normalize(title string) string {
	toks := tokenize(title)
	if len(toks) == 0 {
		return ""
	}
	if len(toks) > 1 && isArticle(toks[0]) {
		toks = toks[1:]
	}
	toks = stripEditions(toks)
	for i := 1; i < len(toks); i++ { // never convert the first token
		if n, ok := romans[toks[i]]; ok {
			toks[i] = n
		}
	}
	return strings.Join(toks, " ")
}

// SortTitle returns the title without a leading "The", "A" or "An", for
// alphabetical ordering. The case and punctuation of the rest are kept.
func SortTitle(title string) string {
	t := strings.TrimSpace(title)
	if sp := strings.IndexFunc(t, unicode.IsSpace); sp > 0 {
		if isArticle(strings.ToLower(t[:sp])) {
			if rest := strings.TrimSpace(t[sp:]); rest != "" {
				return rest
			}
		}
	}
	return t
}

func isArticle(s string) bool { return s == "the" || s == "a" || s == "an" }

// tokenize lower-cases, folds accents and splits into alphanumeric tokens.
func tokenize(title string) []string {
	// Symbols go first: NFKD would turn "™" into the letters "TM".
	title = strings.Map(func(r rune) rune {
		switch r {
		case '\u2122', '\u00ae', '\u00a9', '\u2120', '\u200b':
			return -1
		}
		return r
	}, title)
	var b strings.Builder
	for _, r := range norm.NFKD.String(title) {
		switch {
		case unicode.Is(unicode.Mn, r): // combining accent left by NFKD
			continue
		case r == '\'' || r == '’' || r == '‘' || r == '`' || r == '´':
			continue // "Assassin's" -> "assassins"
		case r == '&':
			b.WriteString(" and ")
		case r == 'ı': // dotless i
			b.WriteByte('i')
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(unicode.ToLower(r))
		default:
			b.WriteByte(' ')
		}
	}
	return strings.Fields(b.String())
}

// A single letter can be part of a name, as in "Mega Man X".
var romans = map[string]string{
	"ii": "2", "iii": "3", "iv": "4", "vi": "6", "vii": "7", "viii": "8", "ix": "9",
	"xi": "11", "xii": "12", "xiii": "13", "xiv": "14", "xv": "15", "xvi": "16", "xvii": "17", "xviii": "18",
	"xix": "19", "xx": "20",
}

// editionQualifiers are words that, in front of "edition", describe packaging
// of the same game. "game of the year" is handled as a phrase.
var editionQualifiers = map[string]bool{
	"standard": true, "deluxe": true, "digital": true, "ultimate": true, "gold": true, "premium": true,
	"platinum": true, "collectors": true, "collector": true, "complete": true, "special": true,
	"limited": true, "goty": true,
}

var gotyPhrase = []string{"game", "of", "the", "year"}

// stripEditions removes trailing packaging editions, repeatedly, and always
// leaves at least one token.
func stripEditions(toks []string) []string {
	for len(toks) > 1 {
		n := editionSuffixLen(toks)
		if n == 0 || n >= len(toks) {
			return toks
		}
		toks = toks[:len(toks)-n]
	}
	return toks
}

// editionSuffixLen returns how many trailing tokens form a packaging edition
// phrase: "<qualifier...> edition", or a bare "goty" / "game of the year"
// (a bare "deluxe" or "complete" is more likely part of the name).
func editionSuffixLen(toks []string) int {
	i := len(toks)
	hasEdition := toks[i-1] == "edition"
	if hasEdition {
		i--
	}
	consumed := 0
	for i > 0 {
		if i >= len(gotyPhrase) && endsWith(toks[:i], gotyPhrase...) {
			i -= len(gotyPhrase)
		} else if editionQualifiers[toks[i-1]] {
			i--
		} else {
			break
		}
		consumed++
	}
	if consumed == 0 {
		return 0
	}
	if !hasEdition && toks[len(toks)-1] != "goty" && !endsWith(toks, gotyPhrase...) {
		return 0
	}
	return len(toks) - i
}

func endsWith(toks []string, tail ...string) bool {
	if len(toks) < len(tail) {
		return false
	}
	off := len(toks) - len(tail)
	for i, w := range tail {
		if toks[off+i] != w {
			return false
		}
	}
	return true
}

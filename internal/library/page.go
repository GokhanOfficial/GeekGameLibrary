// SPDX-License-Identifier: AGPL-3.0-or-later

package library

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
)

// Page size limits of the paginated listing (D31).
const (
	DefaultPageLimit = 60
	MaxPageLimit     = 200
)

// Ownership filter values.
const (
	OwnAll      = "all"
	OwnMine     = "mine"
	OwnMissing  = "missing"
	OwnEveryone = "everyone"
)

// Sort keys.
const (
	SortByTitle    = "title"
	SortByRecent   = "recent"
	SortByPlaytime = "playtime"
)

// PageQuery selects one page of a library. The caller validates the values;
// zero values mean no filtering, title order and the default limit.
type PageQuery struct {
	Limit, Offset int
	Own           string   // group scopes only
	Stores        []string // any of
	Owners        []int64  // any of; group scopes only
	Search        string
	Sort          string
	Locale        string // "en" (default) or "tr"; title collation
	HideObscure   bool
}

// OwnershipCounts are the sizes of the ownership filters.
type OwnershipCounts struct {
	All      int `json:"all"`
	Mine     int `json:"mine"`
	Missing  int `json:"missing"`
	Everyone int `json:"everyone"`
}

// Page is one page of a filtered and sorted library. The "base set" is every
// visible game of the scope, without the obscure ones when HideObscure is on.
type Page struct {
	Summary       Summary         `json:"summary"`
	Counts        OwnershipCounts `json:"counts"`        // over the base set
	PresentStores []string        `json:"presentStores"` // over the base set
	ObscureCount  int             `json:"obscureCount"`  // in the scope, before HideObscure
	Total         int             `json:"total"`         // size of the base set
	FilteredTotal int             `json:"filteredTotal"` // games matching all filters
	Games         []Card          `json:"games"`
	Offset        int             `json:"offset"`
	Limit         int             `json:"limit"`
	HasMore       bool            `json:"hasMore"`
	NextOffset    *int            `json:"nextOffset"`
	Body          []byte          `json:"-"` // encoded once for both the ETag and HTTP response
	ETag          string          `json:"-"`
}

// fold lowercases and strips accents so that "ı"/"i" and "é"/"e" match. It
// mirrors fold in web/src/api/mock/library.ts, including Turkish casing of "I"/"İ".
func fold(s string) string {
	s = strings.ToLowerSpecial(unicode.TurkishCase, s)
	s = norm.NFD.String(strings.ReplaceAll(s, "ı", "i"))
	return strings.Map(func(r rune) rune {
		if r >= 0x0300 && r <= 0x036F { // combining diacritical marks
			return -1
		}
		return r
	}, s)
}

// Cache genre matches within a search. Games often share a genre list.
func matches(g *sqlc.LibGameIndexRow, needle string, genres map[string]bool) bool {
	has := func(s string) bool { return strings.Contains(fold(s), needle) }
	if has(g.Title) || (g.Title != g.SortTitle && has(g.SortTitle)) {
		return true
	}
	if hit, ok := genres[g.Genres]; ok {
		return hit
	}
	hit := slices.ContainsFunc(parseGenres(g.Genres), has)
	genres[g.Genres] = hit
	return hit
}

type ranked struct {
	id, value int64
	title     string
	key       []byte
}

var english = sync.Pool{New: func() any { return collate.New(language.English, collate.Loose, collate.Numeric) }}
var turkish = sync.Pool{New: func() any { return collate.New(language.Turkish, collate.Loose, collate.Numeric) }}

// Compare numeric fields first. Only games tied on the primary value need
// title keys. The buffer must live through the sort and is local to this call.
func sortEntries(entries []ranked, locale string) {
	pool := &english
	if locale == "tr" {
		pool = &turkish
	}
	col := pool.Get().(*collate.Collator)
	defer pool.Put(col)
	var buf collate.Buffer
	key := func(r *ranked) []byte {
		if r.key == nil {
			r.key = col.KeyFromString(&buf, r.title)
		}
		return r.key
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := &entries[i], &entries[j]
		if a.value != b.value {
			return a.value > b.value
		}
		return cmp.Or(bytes.Compare(key(a), key(b)), cmp.Compare(a.id, b.id)) < 0
	})
}

// Page returns one page of a scope's library. Cards, and their signed image
// URLs, are built for the returned games only.
func (s *Service) Page(ctx context.Context, userID int64, sc Scope, q PageQuery) (*Page, error) {
	v, err := s.view(ctx, userID, sc)
	if err != nil {
		return nil, err
	}
	if q.Limit <= 0 {
		q.Limit = DefaultPageLimit
	}
	q.Limit = min(q.Limit, MaxPageLimit)
	q.Offset = max(q.Offset, 0)

	p := &Page{Summary: v.summary, Offset: q.Offset, Limit: q.Limit}
	needle := fold(strings.TrimSpace(q.Search))
	members := len(v.summary.Members)
	var present, want storeMask
	for _, st := range q.Stores {
		want |= storeBit(st)
	}
	genres := map[string]bool{}
	matched := make([]ranked, 0, len(v.ids))
	for ids := range slices.Chunk(v.ids, gameBatchSize) {
		games, err := s.q.LibGameIndex(ctx, sqlc.LibGameIndexParams{Ids: ids, Needle: needle})
		if err != nil {
			return nil, err
		}
		for i := range games {
			g := &games[i]
			a := v.games[g.ID]
			if obscureIndex(g, a, v.now) {
				p.ObscureCount++
				if q.HideObscure {
					continue
				}
			}
			mine := a.mine != 0
			everyone := members > 0 && len(a.owners) >= members
			p.Total++
			if mine {
				p.Counts.Mine++
			} else {
				p.Counts.Missing++
			}
			if everyone {
				p.Counts.Everyone++
			}
			present |= a.visibleStores
			if sc.Group {
				if (q.Own == OwnMine && !mine) || (q.Own == OwnMissing && mine) || (q.Own == OwnEveryone && !everyone) {
					continue
				}
				if len(q.Owners) > 0 && !slices.ContainsFunc(q.Owners, func(u int64) bool { return a.owner(u) != nil }) {
					continue
				}
			}
			if len(q.Stores) > 0 && a.visibleStores&want == 0 {
				continue
			}
			if needle != "" && !matches(g, needle, genres) {
				continue
			}
			r := ranked{id: g.ID, title: g.SortTitle}
			switch q.Sort {
			case SortByRecent:
				r.value = a.lastPlayed
			case SortByPlaytime:
				r.value = -1
				if a.hasPlay {
					r.value = a.playtime
				}
			}
			matched = append(matched, r)
		}
	}
	p.Counts.All = p.Total
	p.PresentStores = present.list()
	p.FilteredTotal = len(matched)

	start := min(q.Offset, len(matched))
	end := start + min(q.Limit, len(matched)-start)
	p.Games = make([]Card, 0, end-start)
	if start < end {
		sortEntries(matched, q.Locale)
		page := matched[start:end]
		ids := make([]int64, len(page))
		for i, r := range page {
			ids[i] = r.id
		}
		games, err := s.q.LibGamesByIDs(ctx, ids)
		if err != nil {
			return nil, err
		}
		byID := make(map[int64]*sqlc.Game, len(games))
		for i := range games {
			byID[games[i].ID] = &games[i]
		}
		for _, id := range ids {
			if g := byID[id]; g != nil {
				p.Games = append(p.Games, s.card(*g, v.games[id], v.order, v.now))
			}
		}
	}
	if end < len(matched) {
		p.HasMore, p.NextOffset = true, &end
	}
	p.Body, err = json.Marshal(p)
	if err != nil {
		return nil, err
	}
	p.Body = append(p.Body, '\n')
	hash := sha256.Sum256(p.Body)
	p.ETag = hex.EncodeToString(hash[:16])
	return p, nil
}

// SPDX-License-Identifier: AGPL-3.0-or-later

package igdb

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const (
	slugBatch   = 50
	nameBatch   = 50
	titleBatch  = 25
	searchLimit = 10
	maxTitleLen = 200
	// maxSearchFailures searches failing in a row count as an outage.
	maxSearchFailures = 3
	platformPC        = 6
	gameTypeBundle    = 3
	gameTypeExpanded  = 10
	titleFields       = "fields id,name,slug,version_parent.id," +
		"version_parent.version_parent.id,version_parent.version_parent.game_type,version_parent.version_parent.parent_game," +
		"version_parent.game_type,version_parent.parent_game,game_type,parent_game,platforms,alternative_names.name;"
)

// notAGame are the game_type (formerly category) values that are never the game
// a library product stands for: DLC, expansion, bundle, mod, episode, season,
// fork, pack and update.
var notAGame = map[int64]bool{1: true, 2: true, 3: true, 5: true, 6: true, 7: true, 12: true, 13: true, 14: true}

// enumID is an enum value IGDB sends as a number or as an expanded {id}.
type enumID struct{ ID int64 }

// UnmarshalJSON accepts both shapes.
func (e *enumID) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || b[0] != '{' {
		return json.Unmarshal(b, &e.ID)
	}
	var o struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}
	e.ID = o.ID
	return nil
}

type titleRow struct {
	ID            int64          `json:"id"`
	Name          string         `json:"name"`
	Slug          string         `json:"slug"`
	VersionParent *versionParent `json:"version_parent"`
	ParentGame    int64          `json:"parent_game"`
	Category      *enumID        `json:"category"`
	GameType      *enumID        `json:"game_type"`
	Platforms     []int64        `json:"platforms"`
	AltNames      []struct {
		Name string `json:"name"`
	} `json:"alternative_names"`
}

// titleQuery is one distinct title to resolve.
type titleQuery struct {
	inputs []string // the caller's spellings
	clean  string
	key    string // normalize(clean)
	base   string // clean without packaging editions
	slugs  []string
	names  []string // lower case
}

// SearchError reports titles whose search failed, or was skipped because
// searches kept failing. The results of the other titles are valid.
type SearchError struct {
	Titles []string
	Err    error
}

func (e *SearchError) Error() string {
	return fmt.Sprintf("%d title searches failed: %v", len(e.Titles), e.Err)
}

func (e *SearchError) Unwrap() error { return e.Err }

// LookupByTitles resolves product titles to IGDB game ids, for products no
// external id resolves. normalize reduces a title to its comparison key. The
// result is keyed by the titles as given; unresolved ones are absent.
//
// It first asks, in batches, for games with a matching slug or name. With
// allowSearch it then searches, title by title, for those that had no candidate
// at all; when only searches fail, the error is a *SearchError and the result
// holds everything else. A candidate matches by name, alternative name or slug.
// A title whose matches are several different games (a remake with the same
// name, say) stays unresolved, unless only one of them is on PC.
func (c *Client) LookupByTitles(ctx context.Context, titles []string, normalize func(string) string, allowSearch bool) (map[string]int64, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	var queries []*titleQuery
	byClean := map[string]*titleQuery{}
	for _, t := range titles {
		clean := cleanTitle(t)
		if q := byClean[clean]; q != nil {
			q.inputs = append(q.inputs, t)
			continue
		}
		key := normalize(clean)
		if key == "" || len(clean) > maxTitleLen {
			continue
		}
		base := withoutEdition(clean, key, normalize)
		q := &titleQuery{
			inputs: []string{t}, clean: clean, key: key, base: base,
			slugs: titleSlugs(clean, base, key),
			// Games sharing a name have different slugs ("name--1"), so the
			// names are asked for too: otherwise ambiguity would go unnoticed.
			names: distinct(strings.ToLower(clean), strings.ToLower(base), key),
		}
		byClean[clean] = q
		queries = append(queries, q)
	}

	out := map[string]int64{}
	assign := func(q *titleQuery, id int64) {
		for _, in := range q.inputs {
			out[in] = id
		}
	}
	var unseen []*titleQuery
	for start := 0; start < len(queries); {
		slugCount, nameCount := 0, 0
		end := start
		for ; end < len(queries); end++ {
			q := queries[end]
			if end > start && (end-start >= titleBatch || slugCount+len(q.slugs) > slugBatch || nameCount+len(q.names) > nameBatch) {
				break
			}
			slugCount += len(q.slugs)
			nameCount += len(q.names)
		}
		if err := c.lookupTitleBatch(ctx, queries[start:end], normalize, assign, &unseen); err != nil {
			return nil, err
		}
		start = end
	}

	if !allowSearch {
		return out, nil
	}
	var failed []string
	var lastErr error
	inARow := 0
	for _, q := range unseen {
		if inARow == maxSearchFailures {
			failed = append(failed, q.inputs...)
			continue
		}
		id, err := c.searchTitle(ctx, q, normalize)
		if ctx.Err() != nil {
			return nil, fmt.Errorf("igdb: %w", ctx.Err())
		}
		if err != nil {
			failed, lastErr = append(failed, q.inputs...), err
			inARow++
			continue
		}
		inARow = 0
		if id > 0 {
			assign(q, id)
		}
	}
	if lastErr != nil {
		return out, &SearchError{Titles: failed, Err: lastErr}
	}
	return out, nil
}

// searchTitle searches for the title as written and, while no result matches,
// for its base game and its key. It returns 0 when none of them names one game.
func (c *Client) searchTitle(ctx context.Context, q *titleQuery, normalize func(string) string) (int64, error) {
	var texts []string
	for _, text := range []string{q.clean, q.base, q.key} {
		if !slices.ContainsFunc(texts, func(t string) bool { return strings.EqualFold(t, text) }) {
			texts = append(texts, text)
		}
	}
	for _, text := range texts {
		rows, err := c.titleRows(ctx, fmt.Sprintf("search %s; %s limit %d;", Quote(text), titleFields, searchLimit))
		if err != nil {
			return 0, err
		}
		if id, matched := pickGame(rows, q, normalize); matched {
			return id, nil
		}
	}
	return 0, nil
}

// lookupTitleBatch queries IGDB for batch. If IGDB returns a full page
// (pageLimit rows), a second candidate may have been truncated, so multi-title
// batches are bisected rather than dropping innocent neighbors; a single title
// that alone fills a page is treated as ambiguous and left unresolved.
func (c *Client) lookupTitleBatch(ctx context.Context, batch []*titleQuery, normalize func(string) string, assign func(*titleQuery, int64), unseen *[]*titleQuery) error {
	var slugs, names []string
	seenSlug, seenName := map[string]bool{}, map[string]bool{}
	for _, q := range batch {
		for _, s := range q.slugs {
			if !seenSlug[s] {
				seenSlug[s] = true
				slugs = append(slugs, Quote(s))
			}
		}
		for _, n := range q.names {
			if !seenName[n] {
				seenName[n] = true
				names = append(names, "name ~ "+Quote(n))
			}
		}
	}
	where := strings.Join(names, " | ")
	if len(slugs) > 0 {
		where = "slug = (" + strings.Join(slugs, ",") + ") | " + where
	}
	rows, err := c.titleRows(ctx, fmt.Sprintf("%s where %s; limit %d;", titleFields, where, pageLimit))
	if err != nil {
		return err
	}
	if len(rows) >= pageLimit {
		if len(batch) == 1 {
			return nil
		}
		mid := len(batch) / 2
		if err := c.lookupTitleBatch(ctx, batch[:mid], normalize, assign, unseen); err != nil {
			return err
		}
		return c.lookupTitleBatch(ctx, batch[mid:], normalize, assign, unseen)
	}
	for _, q := range batch {
		switch id, matched := pickGame(rows, q, normalize); {
		case id > 0:
			assign(q, id)
		case !matched:
			*unseen = append(*unseen, q)
		}
	}
	return nil
}

func (c *Client) titleRows(ctx context.Context, body string) ([]titleRow, error) {
	data, err := c.query(ctx, "games", body)
	if err != nil {
		return nil, err
	}
	var rows []titleRow
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, fmt.Errorf("igdb: games: malformed response: %w", ErrUpstream)
	}
	return rows, nil
}

// pickGame returns the single canonical game the matching rows stand for, or 0.
// Rows named exactly like the title win over those that only share its key ("The
// Forest" and "Forest"). matched reports whether any row matched, which tells an
// ambiguous title from an unknown one.
func pickGame(rows []titleRow, q *titleQuery, normalize func(string) string) (id int64, matched bool) {
	var candidates, exact []titleRow
	for _, r := range rows {
		if r.ID <= 0 || !r.isGame() || !r.matches(q, normalize) {
			continue
		}
		candidates = append(candidates, r)
		if strings.EqualFold(cleanTitle(r.Name), q.clean) {
			exact = append(exact, r)
		}
	}
	if len(exact) > 0 {
		candidates = exact
	}
	all, pc := map[int64]bool{}, map[int64]bool{}
	for _, r := range candidates {
		canon := canonicalID(r.ID, r.VersionParent, r.ParentGame, r.kind())
		all[canon] = true
		if slices.Contains(r.Platforms, platformPC) {
			pc[canon] = true
		}
	}
	matched = len(all) > 0
	if len(all) > 1 {
		all = pc
	}
	if len(all) != 1 {
		return 0, matched
	}
	for k := range all {
		id = k
	}
	return id, matched
}

func (r titleRow) kind() int64 {
	if r.GameType != nil {
		return r.GameType.ID
	}
	if r.Category != nil {
		return r.Category.ID
	}
	return -1
}

func (r titleRow) isGame() bool {
	// Complete/GOTY editions of a single game are sometimes tagged as bundle (3)
	// with version_parent pointing at the base game; multi-game bundles have no
	// version_parent and stay rejected.
	if r.kind() == gameTypeBundle && r.VersionParent != nil && r.VersionParent.ID > 0 {
		return true
	}
	return (r.GameType == nil || !notAGame[r.GameType.ID]) && (r.Category == nil || !notAGame[r.Category.ID])
}

func (r titleRow) matches(q *titleQuery, normalize func(string) string) bool {
	if normalize(r.Name) == q.key || slices.Contains(q.slugs, r.Slug) {
		return true
	}
	for _, a := range r.AltNames {
		if normalize(a.Name) == q.key {
			return true
		}
	}
	return false
}

// cleanTitle drops what only decorates a store title (trademark signs, the
// query wildcard, control characters) and straightens apostrophes.
func cleanTitle(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '™' || r == '®' || r == '©' || r == '℠' || r == '​' || r == '*':
			return -1
		case r == '’' || r == '‘':
			return '\''
		case unicode.IsControl(r):
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// withoutEdition returns the shortest leading part of a title that still has
// its key: the title less the packaging editions normalize ignores, but with
// the article, apostrophes and Roman numerals the key lacks.
func withoutEdition(clean, key string, normalize func(string) string) string {
	const separators = " :-–—,|([" // may stand between a title and its edition
	for i, r := range clean {
		if !strings.ContainsRune(separators, r) {
			continue
		}
		if part := strings.TrimRight(clean[:i], separators); part != "" && normalize(part) == key {
			return part
		}
	}
	return clean
}

// titleSlugs are the IGDB slugs a title is likely to have: from the title as
// written and without its edition, with apostrophes dropped or read as a
// separator, and from its key.
func titleSlugs(clean, base, key string) []string {
	return distinct(
		slugify(strings.ReplaceAll(clean, "'", "")),
		slugify(clean),
		slugify(strings.ReplaceAll(base, "'", "")),
		slugify(base),
		slugify(key),
	)
}

// distinct drops empty and repeated values.
func distinct(values ...string) []string {
	var out []string
	for _, v := range values {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// slugify lower-cases, folds accents and joins the words with hyphens. A title
// with letters outside ASCII gets no slug: dropping them would leave a slug
// that names something else.
func slugify(s string) string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(strings.ReplaceAll(s, "&", " and ")) {
		r = unicode.ToLower(r)
		switch {
		case unicode.Is(unicode.Mn, r):
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			return ""
		default:
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), "-")
}

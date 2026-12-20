// SPDX-License-Identifier: AGPL-3.0-or-later

// Package library builds the personal and group library views.
//
// Visibility (docs/architecture.md): a game is in a group's library when at
// least one active member owns it through a non-missing ownership and that
// member has not hidden it. Hiding only removes the hiding member from the
// owners of that game; the game stays while someone else owns it un-hidden.
// A personal library ignores hidden games. Only the requester sees their own
// account names and launch links.
package library

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/imgproxy"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

// ErrNotFound covers unknown scopes, groups the caller is not in, and games
// that are not visible in the scope. Callers cannot tell these apart.
var ErrNotFound = errors.New("library: not found")

// MaxRecent is the length limit of the recently added list.
const MaxRecent = 20

// Obscure-game classification thresholds (D30).
const (
	// ObscureMaxRatingCount is the upper bound on IGDB total_rating_count for
	// an obscure/shovelware candidate (must also have 0 critic reviews, 0 hypes
	// and 0 age ratings).
	ObscureMaxRatingCount = 2
	// ObscurePlaytimeProtectMinutes exempts a game when any visible owner has
	// at least 10 hours of playtime. Steam trading-card idling typically lands
	// in the 3–9 hour range, whereas genuinely played games exceed 10 hours.
	ObscurePlaytimeProtectMinutes = 600
	// ObscureRecentPlayWindow exempts a game played by any visible owner within
	// the last 180 days.
	ObscureRecentPlayWindow = 180 * 24 * time.Hour
)

// Scope identifies a library: the caller's own or one of their groups.
type Scope struct {
	Group   bool
	GroupID int64
}

// ParseScope reads "me" or "group-{id}".
func ParseScope(s string) (Scope, bool) {
	if s == "me" {
		return Scope{}, true
	}
	rest, ok := strings.CutPrefix(s, "group-")
	if !ok {
		return Scope{}, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != rest {
		return Scope{}, false
	}
	return Scope{Group: true, GroupID: id}, true
}

func (s Scope) String() string {
	if s.Group {
		return "group-" + strconv.FormatInt(s.GroupID, 10)
	}
	return "me"
}

// API types (docs/api.md).

type Member struct {
	UserID      int64  `json:"userId"`
	DisplayName string `json:"displayName"`
	AvatarHue   int64  `json:"avatarHue"`
	GameCount   int64  `json:"gameCount"`
}

type Summary struct {
	Scope     string   `json:"scope"`
	Kind      string   `json:"kind"`
	GroupID   *int64   `json:"groupId"`
	Name      string   `json:"name"`
	Members   []Member `json:"members"`
	GameCount int64    `json:"gameCount"`
}

type CardOwner struct {
	UserID int64    `json:"userId"`
	Stores []string `json:"stores"`
}

type Card struct {
	ID              int64       `json:"id"`
	Title           string      `json:"title"`
	SortTitle       string      `json:"sortTitle"`
	CoverURL        *string     `json:"coverUrl"`
	HeroURL         *string     `json:"heroUrl"`
	Owners          []CardOwner `json:"owners"`
	Mine            bool        `json:"mine"`
	MyStores        []string    `json:"myStores"`
	PlaytimeMinutes *int64      `json:"playtimeMinutes"`
	LastPlayedAt    *time.Time  `json:"lastPlayedAt"`
	Genres          []string    `json:"genres"`
	ReleaseYear     *int64      `json:"releaseYear"`
	Summary         *string     `json:"summary"`
	ReleaseDate     *string     `json:"releaseDate"`
	Obscure         bool        `json:"obscure"`
}

type Snapshot struct {
	Summary     Summary   `json:"summary"`
	Games       []Card    `json:"games"`
	GeneratedAt time.Time `json:"generatedAt"`
	// ETag identifies the content (everything but GeneratedAt).
	ETag string `json:"-"`
}

type RecentAddition struct {
	GameID   int64     `json:"gameId"`
	Title    string    `json:"title"`
	HeroURL  *string   `json:"heroUrl"`
	CoverURL *string   `json:"coverUrl"`
	UserID   int64     `json:"userId"`
	UserIDs  []int64   `json:"userIds"`
	Store    string    `json:"store"`
	AddedAt  time.Time `json:"addedAt"`
}

type OwnerEntry struct {
	Store           string     `json:"store"`
	AccountName     *string    `json:"accountName"`
	PlaytimeMinutes *int64     `json:"playtimeMinutes"`
	LastPlayedAt    *time.Time `json:"lastPlayedAt"`
	LaunchURL       *string    `json:"launchUrl"`
}

type DetailOwner struct {
	UserID      int64        `json:"userId"`
	DisplayName string       `json:"displayName"`
	AvatarHue   int64        `json:"avatarHue"`
	Entries     []OwnerEntry `json:"entries"`
}

type StoreLink struct {
	Store string `json:"store"`
	URL   string `json:"url"`
}

// TimeToBeat holds average IGDB completion estimates in seconds.
type TimeToBeat struct {
	Hastily    *int64 `json:"hastily"`
	Normally   *int64 `json:"normally"`
	Completely *int64 `json:"completely"`
	Count      int64  `json:"count"`
	Source     string `json:"source"`
}

// Detail is GameDetail: the card fields plus the extras. Owners shadows the
// card's shorter owners list, as in docs/api.md.
type Detail struct {
	ID                int64         `json:"id"`
	Title             string        `json:"title"`
	SortTitle         string        `json:"sortTitle"`
	CoverURL          *string       `json:"coverUrl"`
	HeroURL           *string       `json:"heroUrl"`
	Owners            []DetailOwner `json:"owners"`
	Mine              bool          `json:"mine"`
	MyStores          []string      `json:"myStores"`
	PlaytimeMinutes   *int64        `json:"playtimeMinutes"`
	MyPlaytimeMinutes *int64        `json:"myPlaytimeMinutes"`
	LastPlayedAt      *time.Time    `json:"lastPlayedAt"`
	Genres            []string      `json:"genres"`
	ReleaseYear       *int64        `json:"releaseYear"`
	Summary           *string       `json:"summary"`
	ReleaseDate       *string       `json:"releaseDate"`
	Obscure           bool          `json:"obscure"`
	TimeToBeat        *TimeToBeat   `json:"timeToBeat"`
	StoreLinks        []StoreLink   `json:"storeLinks"`
	HiddenByMe        bool          `json:"hiddenByMe"`
}

// Service reads libraries.
type Service struct {
	db   *sql.DB
	q    *sqlc.Queries
	sign func(string) *string // signs an image source URL
	now  func() time.Time
}

// New returns a Service. now may be nil.
func New(db *sql.DB, signer *imgproxy.Signer, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{db: db, q: sqlc.New(db), sign: signer.OptionalURL, now: now}
}

// ownRow is one non-missing ownership of a game by a member.
type ownRow struct {
	game, user int64
	store      string
	playtime   sql.NullInt64
	lastPlayed sql.NullInt64
	hidden     bool
	// Detail-only fields.
	accountName, launchRef, storeURL string
}

type scopeData struct {
	name    string
	members []sqlc.LibGroupMembersRow
	rows    []sqlc.LibGroupRowsRow
}

func (s *Service) loadRows(ctx context.Context, userID int64, sc Scope) (scopeData, error) {
	d, err := s.loadScopeMeta(ctx, userID, sc)
	if err != nil {
		return d, err
	}
	if sc.Group {
		d.rows, err = s.q.LibGroupRows(ctx, sc.GroupID)
	} else {
		var rows []sqlc.LibPersonalRowsRow
		rows, err = s.q.LibPersonalRows(ctx, userID)
		d.rows = make([]sqlc.LibGroupRowsRow, len(rows))
		for i, r := range rows {
			d.rows[i] = sqlc.LibGroupRowsRow(r)
		}
	}
	if err != nil {
		return d, fmt.Errorf("library: rows: %w", err)
	}
	return d, nil
}

type storeMask uint8

func storeBit(store string) storeMask {
	for i, st := range stores.All {
		if string(st) == store {
			return 1 << i
		}
	}
	return 0
}

func (set storeMask) list() []string {
	out := make([]string, 0, len(stores.All))
	for i, st := range stores.All {
		if set&(1<<i) != 0 {
			out = append(out, string(st))
		}
	}
	return out
}

type owner struct {
	user, playtime int64
	stores         storeMask
}

// agg accumulates the visible owners of one game.
type agg struct {
	owners               []owner
	mine, visibleStores  storeMask
	playtime, lastPlayed int64
	hasPlay, hasLast     bool
}

func (a *agg) owner(user int64) *owner {
	for i := range a.owners {
		if a.owners[i].user == user {
			return &a.owners[i]
		}
	}
	return nil
}

func (a *agg) add(r ownRow, viewer int64) {
	bit := storeBit(r.store)
	if r.user == viewer {
		a.mine |= bit
	}
	if r.hidden {
		return
	}
	a.visibleStores |= bit
	o := a.owner(r.user)
	if o == nil {
		a.owners = append(a.owners, owner{user: r.user})
		o = &a.owners[len(a.owners)-1]
	}
	o.stores |= bit
	if r.playtime.Valid {
		a.playtime += r.playtime.Int64
		o.playtime += r.playtime.Int64
		a.hasPlay = true
	}
	if r.lastPlayed.Valid && r.lastPlayed.Int64 > 0 && (!a.hasLast || r.lastPlayed.Int64 > a.lastPlayed) {
		a.lastPlayed, a.hasLast = r.lastPlayed.Int64, true
	}
}

func (a *agg) maxOwnerPlaytime() int64 {
	var best int64
	for _, o := range a.owners {
		best = max(best, o.playtime)
	}
	return best
}

func (a *agg) visible() bool { return len(a.owners) > 0 }

// isObscure classifies a game as obscure/shovelware only when IGDB metadata has
// been positively fetched and shows minimal recognition, and no visible owner
// in the scope has played it extensively or recently (D30).
func isObscure(g sqlc.Game, a *agg, now time.Time) bool {
	return obscureIndex(&sqlc.LibGameIndexRow{IgdbID: g.IgdbID, IgdbRatingCount: g.IgdbRatingCount,
		IgdbCriticCount: g.IgdbCriticCount, IgdbHypes: g.IgdbHypes, IgdbAgeRatingsCount: g.IgdbAgeRatingsCount}, a, now)
}

func obscureIndex(g *sqlc.LibGameIndexRow, a *agg, now time.Time) bool {
	if !g.IgdbID.Valid || !g.IgdbRatingCount.Valid || g.IgdbRatingCount.Int64 < 0 {
		return false
	}
	if g.IgdbRatingCount.Int64 > ObscureMaxRatingCount {
		return false
	}
	if g.IgdbCriticCount.Valid && g.IgdbCriticCount.Int64 > 0 {
		return false
	}
	if g.IgdbHypes.Valid && g.IgdbHypes.Int64 > 0 {
		return false
	}
	if g.IgdbAgeRatingsCount.Valid && g.IgdbAgeRatingsCount.Int64 > 0 {
		return false
	}
	if a.maxOwnerPlaytime() >= ObscurePlaytimeProtectMinutes {
		return false
	}
	if a.hasLast && a.lastPlayed >= now.Add(-ObscureRecentPlayWindow).Unix() {
		return false
	}
	return true
}

func (s *Service) card(g sqlc.Game, a *agg, order map[int64]int, now time.Time) Card {
	c := Card{
		ID: g.ID, Title: g.Title, SortTitle: g.SortTitle,
		CoverURL: s.img(g.CoverUrl), HeroURL: s.img(g.HeroUrl),
		Mine: a.mine != 0, MyStores: a.mine.list(),
		Genres: parseGenres(g.Genres), ReleaseYear: releaseYear(g.ReleaseDate),
		Summary: optString(g.Summary), ReleaseDate: optString(g.ReleaseDate),
		Obscure: isObscure(g, a, now),
	}
	slices.SortFunc(a.owners, func(x, y owner) int {
		return cmp.Or(cmp.Compare(order[x.user], order[y.user]), cmp.Compare(x.user, y.user))
	})
	c.Owners = make([]CardOwner, 0, len(a.owners))
	for _, o := range a.owners {
		c.Owners = append(c.Owners, CardOwner{UserID: o.user, Stores: o.stores.list()})
	}
	if a.hasPlay {
		p := a.playtime
		c.PlaytimeMinutes = &p
	}
	if a.hasLast {
		t := time.Unix(a.lastPlayed, 0).UTC()
		c.LastPlayedAt = &t
	}
	return c
}

func (s *Service) img(n sql.NullString) *string {
	if !n.Valid {
		return nil
	}
	return s.sign(n.String)
}

// optString maps a NULL or empty column to JSON null.
func optString(n sql.NullString) *string {
	if !n.Valid || n.String == "" {
		return nil
	}
	return &n.String
}

func parseGenres(raw string) []string {
	out := []string{}
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	if out == nil {
		out = []string{}
	}
	return out
}

func releaseYear(n sql.NullString) *int64 {
	if !n.Valid || len(n.String) < 4 {
		return nil
	}
	y, err := strconv.ParseInt(n.String[:4], 10, 64)
	if err != nil || y < 1950 || y > 2200 {
		return nil
	}
	return &y
}

func memberOrder(members []sqlc.LibGroupMembersRow) map[int64]int {
	m := make(map[int64]int, len(members))
	for i, mm := range members {
		m[mm.ID] = i
	}
	return m
}

// The common case is a small group. Reserve two owners per game together
// and let append grow individual slices for larger groups.
func aggregate(rows []sqlc.LibGroupRowsRow, viewer int64) map[int64]*agg {
	aggs := make(map[int64]*agg, len(rows)/2)
	pool := make([]agg, len(rows))
	owners := make([]owner, len(rows))
	for _, r := range rows {
		id := r.GameID.Int64
		a := aggs[id]
		if a == nil {
			a = &pool[len(aggs)]
			if len(owners) >= 2 {
				a.owners = owners[:0:2]
				owners = owners[2:]
			}
			aggs[id] = a
		}
		a.add(ownRow{user: r.UserID, store: r.Store, playtime: r.PlaytimeMinutes, lastPlayed: r.LastPlayedAt, hidden: r.Hidden != 0}, viewer)
	}
	return aggs
}

type scopeView struct {
	summary Summary
	order   map[int64]int
	ids     []int64
	games   map[int64]*agg
	now     time.Time
}

func (s *Service) view(ctx context.Context, userID int64, sc Scope) (*scopeView, error) {
	d, err := s.loadRows(ctx, userID, sc)
	if err != nil {
		return nil, err
	}
	aggs := aggregate(d.rows, userID)
	v := &scopeView{summary: s.summary(sc, d, userID), order: memberOrder(d.members), ids: make([]int64, 0, len(aggs)), games: aggs, now: s.now().UTC()}
	for id, a := range aggs {
		if !a.visible() {
			continue
		}
		v.ids = append(v.ids, id)
		for _, o := range a.owners {
			if i, ok := v.order[o.user]; ok {
				v.summary.Members[i].GameCount++
			}
		}
	}
	v.summary.GameCount = int64(len(v.ids))
	return v, nil
}

// Stay below SQLite's variable limit even for unusually large libraries.
const gameBatchSize = 4000

// Snapshot returns the whole library of a scope for the caller.
func (s *Service) Snapshot(ctx context.Context, userID int64, sc Scope) (*Snapshot, error) {
	v, err := s.view(ctx, userID, sc)
	if err != nil {
		return nil, err
	}
	cards := make([]Card, 0, len(v.ids))
	for ids := range slices.Chunk(v.ids, gameBatchSize) {
		games, err := s.q.LibGamesByIDs(ctx, ids)
		if err != nil {
			return nil, err
		}
		for i := range games {
			g := &games[i]
			cards = append(cards, s.card(*g, v.games[g.ID], v.order, v.now))
		}
	}
	v.summary.GameCount = int64(len(cards))
	slices.SortFunc(cards, func(x, y Card) int {
		if c := strings.Compare(strings.ToLower(x.SortTitle), strings.ToLower(y.SortTitle)); c != 0 {
			return c
		}
		return int(x.ID - y.ID)
	})

	snap := &Snapshot{Summary: v.summary, Games: cards, GeneratedAt: v.now}
	snap.ETag, err = contentTag(struct {
		S Summary `json:"s"`
		G []Card  `json:"g"`
	}{snap.Summary, snap.Games})
	return snap, err
}

func (s *Service) summary(sc Scope, d scopeData, _ int64) Summary {
	sum := Summary{Scope: sc.String(), Kind: "personal", Name: d.name, Members: make([]Member, 0, len(d.members))}
	if sc.Group {
		sum.Kind = "group"
		id := sc.GroupID
		sum.GroupID = &id
	}
	for _, m := range d.members {
		sum.Members = append(sum.Members, Member{UserID: m.ID, DisplayName: m.DisplayName, AvatarHue: m.AvatarHue})
	}
	return sum
}

// contentTag is the ETag value of a response body.
func contentTag(v any) (string, error) {
	h := sha256.New()
	if err := json.NewEncoder(h).Encode(v); err != nil {
		return "", fmt.Errorf("library: etag: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)[:16]), nil
}

// addition is the ownership that represents a game in the recently added list.
type addition struct {
	game, user, at int64
	store          string
	// postImport marks an ownership that appeared after its account's first
	// sync: a new purchase or claim, not part of the initial bulk import.
	postImport bool
}

// compareAdditions orders post-import additions before initial-import ones,
// then newer before older.
func compareAdditions(a, b addition) int {
	if a.postImport != b.postImport {
		if a.postImport {
			return -1
		}
		return 1
	}
	return cmp.Compare(b.at, a.at)
}

// Recent lists the games most recently added to the scope, one per game. New
// purchases come first, so linking an account with a large existing library
// does not push them out of the list. With hideObscure, obscure games (D30) are
// left out before the list is cut to MaxRecent.
func (s *Service) Recent(ctx context.Context, userID int64, sc Scope, hideObscure bool) ([]RecentAddition, error) {
	d, err := s.loadRows(ctx, userID, sc)
	if err != nil {
		return nil, err
	}
	// A sync stamps all new rows with one time, so an account's earliest
	// first_seen_at is its initial import. Hidden rows count here too.
	imported := map[int64]int64{}
	for _, r := range d.rows {
		if at, ok := imported[r.AccountID]; r.FirstSeenAt > 0 && (!ok || r.FirstSeenAt < at) {
			imported[r.AccountID] = r.FirstSeenAt
		}
	}
	rank := make(map[string]int, len(stores.All))
	for i, st := range stores.All {
		rank[string(st)] = i
	}
	type gameUser struct{ game, user int64 }
	perUser := map[gameUser]addition{}
	for _, r := range d.rows {
		if r.Hidden != 0 || r.FirstSeenAt <= 0 {
			continue
		}
		n := addition{game: r.GameID.Int64, user: r.UserID, at: r.FirstSeenAt, store: r.Store, postImport: r.FirstSeenAt > imported[r.AccountID]}
		key := gameUser{r.GameID.Int64, r.UserID}
		old, ok := perUser[key]
		if !ok || cmp.Or(compareAdditions(n, old), cmp.Compare(rank[n.store], rank[old.store])) < 0 {
			perUser[key] = n
		}
	}
	if hideObscure && len(perUser) > 0 {
		aggs, now := aggregate(d.rows, userID), s.now().UTC()
		for ids := range slices.Chunk(slices.Collect(maps.Keys(aggs)), gameBatchSize) {
			rows, err := s.q.LibGameIndex(ctx, sqlc.LibGameIndexParams{Ids: ids})
			if err != nil {
				return nil, err
			}
			for i := range rows {
				g := &rows[i]
				if obscureIndex(g, aggs[g.ID], now) {
					delete(aggs, g.ID)
				}
			}
		}
		maps.DeleteFunc(perUser, func(k gameUser, _ addition) bool { return aggs[k.game] == nil })
	}
	best := map[int64]addition{}
	for _, n := range perUser {
		old, ok := best[n.game]
		if !ok || cmp.Or(compareAdditions(n, old), cmp.Compare(n.user, old.user), cmp.Compare(rank[n.store], rank[old.store])) < 0 {
			best[n.game] = n
		}
	}
	adds := slices.SortedFunc(maps.Values(best), func(a, b addition) int {
		return cmp.Or(compareAdditions(a, b), cmp.Compare(b.game, a.game))
	})
	if len(adds) > MaxRecent {
		adds = adds[:MaxRecent]
	}
	out := make([]RecentAddition, 0, len(adds))
	if len(adds) == 0 {
		return out, nil
	}
	wantGames := make(map[int64]struct{}, len(adds))
	for _, a := range adds {
		if a.postImport {
			wantGames[a.game] = struct{}{}
		}
	}
	var postRows []addition
	postByGame := make(map[int64][]addition, len(wantGames))
	if len(wantGames) > 0 {
		for _, n := range perUser {
			if !n.postImport {
				continue
			}
			postRows = append(postRows, n)
			if _, ok := wantGames[n.game]; ok {
				postByGame[n.game] = append(postByGame[n.game], n)
			}
		}
		slices.SortFunc(postRows, func(a, b addition) int {
			return cmp.Compare(b.at, a.at)
		})
	}
	ids := make([]int64, len(adds))
	for i, a := range adds {
		ids[i] = a.game
	}
	games, err := s.q.LibGamesByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("library: recent games: %w", err)
	}
	byID := make(map[int64]sqlc.Game, len(games))
	for _, g := range games {
		byID[g.ID] = g
	}
	for _, a := range adds {
		g, ok := byID[a.game]
		if !ok {
			continue
		}
		out = append(out, RecentAddition{
			GameID: g.ID, Title: g.Title, HeroURL: s.img(g.HeroUrl), CoverURL: s.img(g.CoverUrl),
			UserID: a.user, UserIDs: consecutiveUsers(a, postRows, postByGame[a.game]), Store: a.store, AddedAt: time.Unix(a.at, 0).UTC(),
		})
	}
	return out, nil
}

// consecutiveUsers returns the distinct users who added a.game consecutively
// with no other visible post-import game strictly between their addition and
// a.at, ordered newest first (tie-breaking by user id, so result[0] == a.user).
func consecutiveUsers(a addition, postRows, gameRows []addition) []int64 {
	if !a.postImport || len(gameRows) <= 1 {
		return []int64{a.user}
	}
	start := sort.Search(len(postRows), func(i int) bool { return postRows[i].at < a.at })
	var barrier int64
	for _, r := range postRows[start:] {
		if r.game != a.game {
			barrier = r.at
			break
		}
	}
	var group []addition
	for _, r := range gameRows {
		if r.at >= barrier {
			group = append(group, r)
		}
	}
	slices.SortFunc(group, func(x, y addition) int {
		return cmp.Or(compareAdditions(x, y), cmp.Compare(x.user, y.user))
	})
	ids := make([]int64, len(group))
	for i, r := range group {
		ids[i] = r.user
	}
	return ids
}

// List returns the library switcher: the personal library first, then the
// caller's groups in join order.
func (s *Service) List(ctx context.Context, userID int64) ([]Summary, error) {
	me, err := s.q.LibUserBrief(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("library: user: %w", err)
	}
	personal, err := s.q.LibPersonalGameCount(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("library: count: %w", err)
	}
	out := []Summary{{
		Scope: "me", Kind: "personal", Members: []Member{{UserID: me.ID, DisplayName: me.DisplayName, AvatarHue: me.AvatarHue, GameCount: personal}},
		GameCount: personal,
	}}

	groups, err := s.q.LibMyGroups(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("library: groups: %w", err)
	}
	if len(groups) == 0 {
		return out, nil
	}
	members, err := s.q.LibMembersOfMyGroups(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("library: members: %w", err)
	}
	counts, err := s.q.LibGameCounts(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("library: counts: %w", err)
	}
	type key struct{ group, user int64 }
	mc := make(map[key]int64, len(counts))
	gc := make(map[int64]int64, len(groups))
	for _, c := range counts {
		if c.IsGroup != 0 {
			gc[c.GroupID] = c.Games
		} else {
			mc[key{c.GroupID, c.UserID}] = c.Games
		}
	}
	byGroup := map[int64][]Member{}
	for _, m := range members {
		byGroup[m.GroupID] = append(byGroup[m.GroupID], Member{
			UserID: m.UserID, DisplayName: m.DisplayName, AvatarHue: m.AvatarHue, GameCount: mc[key{m.GroupID, m.UserID}],
		})
	}
	for _, g := range groups {
		id := g.ID
		ms := byGroup[id]
		if ms == nil {
			ms = []Member{}
		}
		out = append(out, Summary{Scope: Scope{Group: true, GroupID: id}.String(), Kind: "group", GroupID: &id, Name: g.Name, Members: ms, GameCount: gc[id]})
	}
	return out, nil
}

func gameTimeToBeat(g sqlc.Game) *TimeToBeat {
	if !g.TtbCheckedAt.Valid || !g.TtbCount.Valid || g.TtbCount.Int64 <= 0 {
		return nil
	}
	duration := func(v sql.NullInt64) *int64 {
		if !v.Valid || v.Int64 <= 0 {
			return nil
		}
		return &v.Int64
	}
	ttb := TimeToBeat{
		Hastily: duration(g.TtbHastilyS), Normally: duration(g.TtbNormallyS), Completely: duration(g.TtbCompletelyS),
		Count: g.TtbCount.Int64, Source: "igdb",
	}
	if ttb.Hastily == nil && ttb.Normally == nil && ttb.Completely == nil {
		return nil
	}
	return &ttb
}

// Game returns one game as seen from a scope.
func (s *Service) Game(ctx context.Context, userID int64, sc Scope, gameID int64) (*Detail, error) {
	d, err := s.loadScopeMeta(ctx, userID, sc)
	if err != nil {
		return nil, err
	}
	g, err := s.q.LibGetGame(ctx, gameID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("library: game: %w", err)
	}

	var rows []ownRow
	if sc.Group {
		es, err := s.q.LibGroupEntries(ctx, sqlc.LibGroupEntriesParams{GroupID: sc.GroupID, GameID: sql.NullInt64{Int64: gameID, Valid: true}})
		if err != nil {
			return nil, fmt.Errorf("library: entries: %w", err)
		}
		for _, e := range es {
			rows = append(rows, ownRow{game: gameID, user: e.UserID, store: e.Store, playtime: e.PlaytimeMinutes, lastPlayed: e.LastPlayedAt,
				hidden: e.Hidden != 0, accountName: e.AccountName, launchRef: e.LaunchRef.String, storeURL: e.StoreUrl.String})
		}
	} else {
		es, err := s.q.LibPersonalEntries(ctx, sqlc.LibPersonalEntriesParams{UserID: userID, GameID: sql.NullInt64{Int64: gameID, Valid: true}})
		if err != nil {
			return nil, fmt.Errorf("library: entries: %w", err)
		}
		for _, e := range es {
			rows = append(rows, ownRow{game: gameID, user: e.UserID, store: e.Store, playtime: e.PlaytimeMinutes, lastPlayed: e.LastPlayedAt,
				accountName: e.AccountName, launchRef: e.LaunchRef.String, storeURL: e.StoreUrl.String})
		}
	}

	a := &agg{}
	var myPlaytime int64
	var hasMyPlay bool
	for _, r := range rows {
		a.add(r, userID)
		if r.user == userID && r.playtime.Valid {
			myPlaytime += r.playtime.Int64
			hasMyPlay = true
		}
	}
	if !a.visible() {
		return nil, ErrNotFound
	}
	order := memberOrder(d.members)
	card := s.card(g, a, order, s.now().UTC())
	det := &Detail{
		ID: card.ID, Title: card.Title, SortTitle: card.SortTitle, CoverURL: card.CoverURL, HeroURL: card.HeroURL,
		Mine: card.Mine, MyStores: card.MyStores, PlaytimeMinutes: card.PlaytimeMinutes, LastPlayedAt: card.LastPlayedAt,
		Genres: card.Genres, ReleaseYear: card.ReleaseYear,
		Summary: card.Summary, ReleaseDate: card.ReleaseDate,
		Obscure:    card.Obscure,
		TimeToBeat: gameTimeToBeat(g),
		StoreLinks: []StoreLink{}, Owners: []DetailOwner{},
	}
	if hasMyPlay {
		det.MyPlaytimeMinutes = &myPlaytime
	}
	info := map[int64]sqlc.LibGroupMembersRow{}
	for _, m := range d.members {
		info[m.ID] = m
	}
	entries := map[int64][]OwnerEntry{}
	linkByStore := map[string]string{}
	for _, r := range rows {
		if r.hidden {
			continue
		}
		e := OwnerEntry{Store: r.store}
		if r.playtime.Valid {
			p := r.playtime.Int64
			e.PlaytimeMinutes = &p
		}
		if r.lastPlayed.Valid && r.lastPlayed.Int64 > 0 {
			t := time.Unix(r.lastPlayed.Int64, 0).UTC()
			e.LastPlayedAt = &t
		}
		if r.user == userID {
			name := r.accountName
			e.AccountName = &name
			if lu := safeLaunchURL(r.launchRef); lu != "" {
				e.LaunchURL = &lu
			}
		}
		entries[r.user] = append(entries[r.user], e)
		if _, ok := linkByStore[r.store]; !ok {
			if u := safeHTTPS(r.storeURL); u != "" {
				linkByStore[r.store] = u
			}
		}
	}
	for _, co := range card.Owners {
		m := info[co.UserID]
		det.Owners = append(det.Owners, DetailOwner{UserID: co.UserID, DisplayName: m.DisplayName, AvatarHue: m.AvatarHue, Entries: entries[co.UserID]})
	}
	for _, st := range stores.All {
		if u, ok := linkByStore[string(st)]; ok {
			det.StoreLinks = append(det.StoreLinks, StoreLink{Store: string(st), URL: u})
		}
	}
	n, err := s.q.LibIsHidden(ctx, sqlc.LibIsHiddenParams{UserID: userID, GameID: gameID})
	if err != nil {
		return nil, fmt.Errorf("library: hidden: %w", err)
	}
	det.HiddenByMe = n > 0
	return det, nil
}

// loadScopeMeta checks membership and loads the member list without rows.
func (s *Service) loadScopeMeta(ctx context.Context, userID int64, sc Scope) (scopeData, error) {
	var d scopeData
	if !sc.Group {
		me, err := s.q.LibUserBrief(ctx, userID)
		if err != nil {
			return d, fmt.Errorf("library: user: %w", err)
		}
		d.members = []sqlc.LibGroupMembersRow{{ID: me.ID, DisplayName: me.DisplayName, AvatarHue: me.AvatarHue}}
		return d, nil
	}
	g, err := s.q.LibGroupName(ctx, sqlc.LibGroupNameParams{ID: sc.GroupID, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	if err != nil {
		return d, fmt.Errorf("library: group: %w", err)
	}
	d.name = g.Name
	if d.members, err = s.q.LibGroupMembers(ctx, sc.GroupID); err != nil {
		return d, fmt.Errorf("library: members: %w", err)
	}
	return d, nil
}

// launchSchemes are the URI schemes store launchers register. Anything else
// stored in launch_ref is not offered as a link.
var launchSchemes = map[string]bool{
	"steam": true, "goggalaxy": true, "com.epicgames.launcher": true, "amazon-games": true,
}

func safeLaunchURL(ref string) string {
	u, err := url.Parse(strings.TrimSpace(ref))
	if err != nil || !launchSchemes[strings.ToLower(u.Scheme)] || len(ref) > 2048 {
		return ""
	}
	return strings.TrimSpace(ref)
}

func safeHTTPS(ref string) string {
	u, err := url.Parse(strings.TrimSpace(ref))
	if err != nil || u.Scheme != "https" || u.Host == "" || len(ref) > 2048 {
		return ""
	}
	return strings.TrimSpace(ref)
}

// Hide removes the caller from the owners of the game in group views. The
// caller must own the game.
func (s *Service) Hide(ctx context.Context, userID, gameID int64) error {
	n, err := s.q.LibOwnsGame(ctx, sqlc.LibOwnsGameParams{UserID: userID, GameID: sql.NullInt64{Int64: gameID, Valid: true}})
	if err != nil {
		return fmt.Errorf("library: owns: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	if err := s.q.LibHideGame(ctx, sqlc.LibHideGameParams{UserID: userID, GameID: gameID, CreatedAt: s.now().Unix()}); err != nil {
		return fmt.Errorf("library: hide: %w", err)
	}
	return nil
}

// Unhide reverses Hide. It is idempotent.
func (s *Service) Unhide(ctx context.Context, userID, gameID int64) error {
	if err := s.q.LibUnhideGame(ctx, sqlc.LibUnhideGameParams{UserID: userID, GameID: gameID}); err != nil {
		return fmt.Errorf("library: unhide: %w", err)
	}
	return nil
}

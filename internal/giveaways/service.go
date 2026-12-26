// SPDX-License-Identifier: AGPL-3.0-or-later

// Package giveaways stores and reads source snapshots of free-to-keep games.
package giveaways

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/imgproxy"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/itad"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/library"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/safe"
)

const (
	refreshTimeout = 5 * time.Minute
	manualInterval = 5 * time.Minute
	retention      = 7 * 24 * time.Hour
)

var sourceOrder = [...]string{sourceITAD, sourceEpic, sourceLuna}

type Options struct {
	DB      *sql.DB
	Client  *itad.Client
	Sources []Source
	Library *library.Service
	Signer  *imgproxy.Signer
	Log     *slog.Logger
	Now     func() time.Time
}

type Service struct {
	db         *sql.DB
	q          *sqlc.Queries
	workers    map[string]*worker
	library    *library.Service
	signer     *imgproxy.Signer
	log        *slog.Logger
	now        func() time.Time
	queueMu    sync.Mutex
	nextManual time.Time
}

func New(o Options) *Service {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	q := sqlc.New(o.DB)
	workers := map[string]*worker{}
	itadFeed := &itadSource{client: o.Client, db: o.DB, q: q, log: o.Log, now: o.Now}
	for _, source := range append([]Source{itadFeed}, o.Sources...) {
		workers[source.Name()] = &worker{source: source, wake: make(chan struct{}, 1)}
	}
	return &Service{db: o.DB, q: q, workers: workers, library: o.Library, signer: o.Signer, log: o.Log, now: o.Now}
}

func (s *Service) sourceEnabled(name string) bool {
	w := s.workers[name]
	return w != nil && w.source.Enabled()
}

func (s *Service) Configured() bool {
	for _, name := range sourceOrder {
		if s.sourceEnabled(name) {
			return true
		}
	}
	return false
}

// Queue requests a refresh of every source, at most once per manualInterval.
func (s *Service) Queue() bool {
	if !s.Configured() {
		return false
	}
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	now := s.now()
	if now.Before(s.nextManual) {
		return false
	}
	s.nextManual = now.Add(manualInterval)
	for _, name := range sourceOrder {
		if s.sourceEnabled(name) {
			s.workers[name].request(now, true)
		}
	}
	return true
}

// Run refreshes every source at once and then on its own schedule, so a slow
// source never delays another. It returns when ctx ends.
func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, name := range sourceOrder {
		if s.sourceEnabled(name) {
			wg.Go(func() { s.runSource(ctx, s.workers[name]) })
		}
	}
	wg.Wait()
}

func (s *Service) runSource(ctx context.Context, w *worker) {
	var logged string
	for {
		err := safe.Call(func() error { return s.refresh(ctx, w) })
		if ctx.Err() != nil {
			return
		}
		// Epic is retried every few minutes, so a lasting failure is logged once.
		if err == nil {
			logged = ""
		} else if err.Error() != logged {
			logged = err.Error()
			s.log.WarnContext(ctx, "giveaways: refresh failed", "err", err)
		}
		if !s.sleep(ctx, w) {
			return
		}
	}
}

// sleep waits for the worker's next refresh and reports false when ctx ends.
func (s *Service) sleep(ctx context.Context, w *worker) bool {
	for {
		timer := time.NewTimer(w.next().Sub(s.now()))
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
			return ctx.Err() == nil
		case <-w.wake:
			timer.Stop()
		}
	}
}

func (s *Service) refresh(ctx context.Context, w *worker) error {
	w.begin(s.now())
	defer w.end()
	name := w.source.Name()
	work, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	var code string
	var failed bool
	if err := safe.Call(func() error {
		code, failed = s.refreshSource(work, w)
		return nil
	}); err != nil {
		code, failed = "fetch", true
	}
	if code == "" {
		return nil
	}
	err := s.q.GiveawaySetError(ctx, sqlc.GiveawaySetErrorParams{Source: name, LastError: nonempty(code)})
	if failed {
		return errors.Join(errors.New(name+": "+code), err)
	}
	return err
}

func (s *Service) refreshSource(ctx context.Context, w *worker) (code string, failed bool) {
	name := w.source.Name()
	if name == sourceEpic {
		// Read the awaited switch first: a failed fetch right after a restart
		// must keep waiting for it.
		awaited, runs, err := awaitedSwitch(ctx, s.q, name)
		if err != nil {
			return "storage", true
		}
		w.setDue(awaited.start, lastEnd(runs))
	}

	snap, err := w.source.Fetch(ctx)
	switch {
	case errors.Is(err, errLimited):
		return "rate_limit", true
	case err != nil:
		return "fetch", true
	}
	valid := snap.Items[:0]
	for _, item := range snap.Items {
		if item.ExternalID != "" && item.Title != "" && !item.Published.IsZero() &&
			httpsURL(item.URL) != nil && httpsURL(item.DetailsURL) != nil {
			valid = append(valid, item)
		}
	}
	snap.Items = valid
	due, err := s.apply(ctx, name, snap, s.now())
	if err != nil {
		s.log.WarnContext(ctx, "giveaways: snapshot write failed", "source", name, "err", err)
		return "storage", true
	}
	w.setDue(due...)
	if len(valid) == 0 {
		return "empty", false
	}
	return "", false
}

// apply stores a snapshot and returns when to look for the next offer. A snapshot
// without giveaways hides only what it lists as ended (D13).
func (s *Service) apply(ctx context.Context, name string, snap Snapshot, now time.Time) ([]time.Time, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	q := s.q.WithTx(tx)
	for _, id := range snap.Ended {
		if err := q.GiveawayMarkEnded(ctx, sqlc.GiveawayMarkEndedParams{Now: unixTime(now), Source: name, ExternalID: id}); err != nil {
			return nil, err
		}
	}
	if len(snap.Items) > 0 {
		if err := saveSnapshot(ctx, q, name, snap, now); err != nil {
			return nil, err
		}
	}
	var due []time.Time
	if name == sourceEpic {
		awaited, runs, err := awaitedSwitch(ctx, q, name)
		if err != nil {
			return nil, err
		}
		awaited = nextSwitch(awaited, snap.Announced, runs, now)
		if err := q.GiveawaySetNextSwitch(ctx, sqlc.GiveawaySetNextSwitchParams{
			Source: name, NextSwitchAt: optionalTime(awaited.start), NextSwitchOffer: nonempty(awaited.offer),
		}); err != nil {
			return nil, err
		}
		// An announcement later than the end of the last offer leaves a gap. The
		// feed may just not list what fills it, so look for that too.
		due = []time.Time{awaited.start, lastEnd(runs)}
	}
	return due, tx.Commit()
}

func awaitedSwitch(ctx context.Context, q *sqlc.Queries, source string) (announcement, []sqlc.GiveawayRunsRow, error) {
	stored, err := q.GiveawayNextSwitch(ctx, source)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return announcement{}, nil, err
	}
	runs, err := q.GiveawayRuns(ctx, source)
	return announcement{stored.NextSwitchOffer.String, timeOf(stored.NextSwitchAt)}, runs, err
}

func saveSnapshot(ctx context.Context, q *sqlc.Queries, name string, snap Snapshot, now time.Time) error {
	items := snap.Items
	at := unixTime(now)
	if !snap.Partial {
		if err := q.GiveawayMarkMissing(ctx, sqlc.GiveawayMarkMissingParams{Now: at, Source: name}); err != nil {
			return err
		}
	}
	matches := make([][]sql.NullInt64, len(items))
	var lookups []lookup
	for i, item := range items {
		matches[i] = make([]sql.NullInt64, len(item.Games))
		for j, game := range item.Games {
			lookups = append(lookups, newLookup(name, item.RedeemStore, game.Title, game.IDs, &matches[i][j]))
		}
	}
	if err := resolveBatch(ctx, q, lookups); err != nil {
		return err
	}
	for i, item := range items {
		if err := saveGiveaway(ctx, q, name, item, at.Int64, matches[i]); err != nil {
			return err
		}
	}
	if err := q.GiveawayPurge(ctx, sqlc.GiveawayPurgeParams{Source: name, Cutoff: unixTime(now.Add(-retention))}); err != nil {
		return err
	}
	return q.GiveawaySetUpdatedAt(ctx, sqlc.GiveawaySetUpdatedAtParams{Source: name, UpdatedAt: at})
}

func saveGiveaway(ctx context.Context, q *sqlc.Queries, source string, item Item, now int64, matches []sql.NullInt64) error {
	entry := sqlc.GiveawayUpsertParams{Source: source, ExternalID: item.ExternalID, Title: item.Title,
		Url: item.URL, DetailsUrl: item.DetailsURL, IsMature: flag(item.Mature), PublishedAt: item.Published.Unix(),
		LastSeenAt: now, ShopName: item.ShopName, ShopStore: nonempty(item.ShopStore), RedeemStore: nonempty(item.RedeemStore),
		Requires: nonempty(item.Requires), Note: nullString(item.Note)}
	if item.ShopID != nil {
		entry.ShopID = sql.NullInt64{Int64: *item.ShopID, Valid: true}
	}
	if item.Expires != nil {
		entry.ExpiresAt = unixTime(*item.Expires)
	}
	id, err := q.GiveawayUpsert(ctx, entry)
	if err != nil {
		return err
	}
	if err := q.GiveawayReplaceGames(ctx, id); err != nil {
		return err
	}
	for pos, game := range item.Games {
		raw, err := json.Marshal(game.IDs)
		if err != nil {
			return err
		}
		if err := q.GiveawayInsertGame(ctx, sqlc.GiveawayInsertGameParams{
			GiveawayID: id, Position: int64(pos), ItadGameID: nonempty(game.ITADID), StoreIds: string(raw), Title: game.Title,
			GameType: nullString(game.Type), DrmFree: flag(game.DRMFree), BoxartUrl: game.Boxart, BannerUrl: game.Banner, GameID: matches[pos],
		}); err != nil {
			return err
		}
	}
	return nil
}

func httpsURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil
	}
	return u
}

func nullString(s *string) sql.NullString {
	if s == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *s, Valid: true}
}

func nonempty(s string) sql.NullString   { return sql.NullString{String: s, Valid: s != ""} }
func unixTime(t time.Time) sql.NullInt64 { return sql.NullInt64{Int64: t.Unix(), Valid: true} }

func optionalTime(t time.Time) sql.NullInt64 {
	if t.IsZero() {
		return sql.NullInt64{}
	}
	return unixTime(t)
}

func timeOf(n sql.NullInt64) time.Time {
	if !n.Valid {
		return time.Time{}
	}
	return time.Unix(n.Int64, 0)
}

func flag(value bool) int64 {
	if value {
		return 1
	}
	return 0
}

func shopStore(id int64, name string) string {
	for _, shop := range shops {
		if shop.id == id {
			return shop.store
		}
	}
	if strings.EqualFold(name, "Prime Gaming") || strings.EqualFold(name, "Amazon Games") {
		return "amazon"
	}
	return ""
}

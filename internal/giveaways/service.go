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
	refreshInterval = time.Hour
	refreshTimeout  = 5 * time.Minute
	manualInterval  = 5 * time.Minute
	retention       = 7 * 24 * time.Hour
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
	sources    map[string]Source
	library    *library.Service
	signer     *imgproxy.Signer
	log        *slog.Logger
	now        func() time.Time
	pending    chan struct{}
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
	sources := map[string]Source{sourceITAD: &itadSource{client: o.Client, db: o.DB, q: q, log: o.Log, now: o.Now}}
	for _, source := range o.Sources {
		sources[source.Name()] = source
	}
	return &Service{db: o.DB, q: q, sources: sources, library: o.Library,
		signer: o.Signer, log: o.Log, now: o.Now, pending: make(chan struct{}, 1)}
}

func (s *Service) sourceEnabled(name string) bool {
	source := s.sources[name]
	return source != nil && source.Enabled()
}

func (s *Service) Configured() bool {
	for _, name := range sourceOrder {
		if s.sourceEnabled(name) {
			return true
		}
	}
	return false
}

// Queue requests one refresh. At most one manual request can be pending.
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
	select {
	case s.pending <- struct{}{}:
		s.nextManual = now.Add(manualInterval)
		return true
	default:
		return false
	}
}

// Run performs the initial refresh and serves hourly and manual triggers.
func (s *Service) Run(ctx context.Context) {
	if !s.Configured() {
		return
	}
	ticker := time.NewTicker(refreshInterval)
	defer ticker.Stop()
	for {
		if err := safe.Call(func() error { return s.refresh(ctx) }); err != nil && ctx.Err() == nil {
			s.log.WarnContext(ctx, "giveaways: refresh failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.pending:
		}
	}
}

func (s *Service) refresh(ctx context.Context) error {
	var failures []error
	for _, name := range sourceOrder {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !s.sourceEnabled(name) {
			continue
		}
		work, cancel := context.WithTimeout(ctx, refreshTimeout)
		var code string
		var failed bool
		if err := safe.Call(func() error {
			code, failed = s.refreshSource(work, s.sources[name])
			return nil
		}); err != nil {
			code, failed = "fetch", true
		}
		cancel()
		if code == "" {
			continue
		}
		if failed {
			failures = append(failures, errors.New(name+": "+code))
		}
		if err := s.q.GiveawaySetError(ctx, sqlc.GiveawaySetErrorParams{Source: name, LastError: nonempty(code)}); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (s *Service) refreshSource(ctx context.Context, source Source) (code string, failed bool) {
	items, err := source.Fetch(ctx)
	switch {
	case errors.Is(err, errLimited), errors.Is(err, itad.ErrRateLimited):
		return "rate_limit", true
	case err != nil:
		return "fetch", true
	}
	valid := items[:0]
	for _, item := range items {
		if item.ExternalID != "" && item.Title != "" && !item.Published.IsZero() &&
			httpsURL(item.URL) != nil && httpsURL(item.DetailsURL) != nil {
			valid = append(valid, item)
		}
	}
	if len(valid) == 0 {
		return "empty", false
	}
	if err := s.apply(ctx, source.Name(), valid, s.now()); err != nil {
		s.log.WarnContext(ctx, "giveaways: snapshot write failed", "source", source.Name(), "err", err)
		return "storage", true
	}
	return "", false
}

func (s *Service) apply(ctx context.Context, name string, items []Item, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	q := s.q.WithTx(tx)
	at := unixTime(now)
	if err := q.GiveawayMarkMissing(ctx, sqlc.GiveawayMarkMissingParams{Now: at, Source: name}); err != nil {
		return err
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
	cutoff := unixTime(now.Add(-retention))
	if err := q.GiveawayPurge(ctx, sqlc.GiveawayPurgeParams{Source: name, Cutoff: cutoff}); err != nil {
		return err
	}
	if err := q.GiveawaySetUpdatedAt(ctx, sqlc.GiveawaySetUpdatedAtParams{Source: name, UpdatedAt: at}); err != nil {
		return err
	}
	return tx.Commit()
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

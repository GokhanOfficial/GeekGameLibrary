// SPDX-License-Identifier: AGPL-3.0-or-later

package sync

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/safe"
)

// DefaultTick is how often the scheduler looks for due accounts.
const DefaultTick = time.Minute

// dueBatch bounds how many accounts one tick queues.
const dueBatch = 100

func trimSpace(s string) string { return strings.TrimSpace(s) }

// RunDue queues every account whose next_sync_at has passed (except accounts
// that need re-authentication, which wait for the user) and matches products
// that are still unmatched. It returns how many runs were queued.
func (s *Service) RunDue(ctx context.Context) (int, error) {
	ids, err := s.q.SyncListDue(ctx, sqlc.SyncListDueParams{NextSyncAt: s.now().Unix(), Limit: dueBatch})
	if err != nil {
		return 0, fmt.Errorf("sync: list due accounts: %w", err)
	}
	queued := 0
	for _, id := range ids {
		if s.Enqueue(id) {
			queued++
		}
	}
	// Recover previously interrupted syncs even when no account is due.
	pending, err := s.q.MatchListUnmatched(ctx, 1)
	if err != nil {
		return queued, fmt.Errorf("sync: check unmatched: %w", err)
	}
	if len(pending) == 0 {
		return queued, nil
	}
	if _, err := s.matchUnmatched(ctx); err != nil && ctx.Err() == nil {
		s.log.ErrorContext(ctx, "sync: matching unmatched products failed", "err", err)
	}
	return queued, nil
}

// Run is the scheduler loop: it ticks immediately and then every tick until
// ctx is done, then waits for in-flight runs. Pass 0 for DefaultTick.
func (s *Service) Run(ctx context.Context, tick time.Duration) {
	if tick <= 0 {
		tick = DefaultTick
	}
	s.Start(ctx)
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		if err := safe.Call(func() error {
			_, err := s.RunDue(ctx)
			return err
		}); err != nil && ctx.Err() == nil {
			s.log.ErrorContext(ctx, "sync: scheduler tick failed", "err", err)
		}
		select {
		case <-ctx.Done():
			s.Wait()
			return
		case <-t.C:
		}
	}
}

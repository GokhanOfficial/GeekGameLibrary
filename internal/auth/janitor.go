// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/safe"
)

// DefaultJanitorInterval is how often expired rows are purged.
const DefaultJanitorInterval = time.Hour

// Janitor periodically deletes expired pending_auth rows and sweeps idle
// rate-limiter entries. Expired rows are already rejected on read;
// this only keeps the tables small.
type Janitor struct {
	q       *sqlc.Queries
	limiter *LoginLimiter
	extra   []*LoginLimiter
	now     func() time.Time
	log     *slog.Logger
}

// NewJanitor returns a Janitor. limiter, now and log may be nil.
func NewJanitor(db *sql.DB, limiter *LoginLimiter, now func() time.Time, log *slog.Logger) *Janitor {
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.Default()
	}
	return &Janitor{q: sqlc.New(db), limiter: limiter, now: now, log: log}
}

// WithLimiters makes the janitor sweep further limiters too.
func (j *Janitor) WithLimiters(l ...*LoginLimiter) *Janitor {
	j.extra = append(j.extra, l...)
	return j
}

// RunOnce performs one cleanup pass.
func (j *Janitor) RunOnce(ctx context.Context) error {
	now := j.now().Unix()
	pending, err := j.q.DeleteExpiredPendingAuth(ctx, now)
	if err != nil {
		return fmt.Errorf("auth: delete expired pending auth: %w", err)
	}
	if j.limiter != nil {
		j.limiter.Sweep()
	}
	for _, l := range j.extra {
		l.Sweep()
	}
	if pending > 0 {
		j.log.InfoContext(ctx, "purged expired auth rows", "pending_auth", pending)
	}
	return nil
}

// Run cleans up immediately and then every interval until ctx is done.
func (j *Janitor) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultJanitorInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := safe.Call(func() error { return j.RunOnce(ctx) }); err != nil && ctx.Err() == nil {
			j.log.WarnContext(ctx, "auth janitor", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

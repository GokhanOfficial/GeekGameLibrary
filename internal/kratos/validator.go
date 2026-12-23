// SPDX-License-Identifier: AGPL-3.0-or-later

package kratos

import (
	"context"
	"crypto/sha256"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/safe"
)

// DefaultCacheTTL is how long a whoami answer is reused. A session revoked
// elsewhere stays usable here for at most this long.
const DefaultCacheTTL = 20 * time.Second

const defaultMaxCacheEntries = 10000

// Validator resolves session cookies through whoami and caches active
// sessions for a short time, keyed by the SHA-256 of the cookie value. Only
// successful answers are cached. Safe for concurrent use.
type Validator struct {
	client     *Client
	ttl        time.Duration
	now        func() time.Time
	maxEntries int

	flight singleflight.Group

	mu      sync.Mutex
	entries map[[sha256.Size]byte]cacheEntry
	// revoked holds session ids that were just signed out. It outlives any
	// whoami request already in flight, so a late answer cannot revive them.
	revoked map[string]time.Time
}

type cacheEntry struct {
	session Session
	until   time.Time
}

// NewValidator returns a Validator. ttl defaults to DefaultCacheTTL, now to time.Now.
func NewValidator(c *Client, ttl time.Duration, now func() time.Time) *Validator {
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	if now == nil {
		now = time.Now
	}
	return &Validator{
		client: c, ttl: ttl, now: now, maxEntries: defaultMaxCacheEntries,
		entries: map[[sha256.Size]byte]cacheEntry{}, revoked: map[string]time.Time{},
	}
}

// Session returns the active session for a cookie value. Errors are those of
// Client.Whoami.
func (v *Validator) Session(ctx context.Context, cookie string) (Session, error) {
	key := sha256.Sum256([]byte(cookie))
	if s, ok := v.cached(key); ok {
		return s, nil
	}
	// One page load fires several requests at once; they share one whoami. The
	// shared call must not die with whichever request happened to start it.
	ch := v.flight.DoChan(string(key[:]), func() (any, error) {
		callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestTimeout)
		defer cancel()
		var s Session
		// singleflight would turn a panic here into a crash of the process.
		err := safe.Call(func() (err error) {
			s, err = v.client.Whoami(callCtx, cookie)
			return err
		})
		if err != nil {
			return Session{}, err
		}
		if !v.store(key, s) {
			return Session{}, ErrNoSession
		}
		return s, nil
	})
	select {
	case <-ctx.Done():
		return Session{}, ctx.Err()
	case r := <-ch:
		s, _ := r.Val.(Session)
		return s, r.Err
	}
}

func (v *Validator) cached(key [sha256.Size]byte) (Session, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	e, ok := v.entries[key]
	if !ok {
		return Session{}, false
	}
	if !v.now().Before(e.until) {
		delete(v.entries, key)
		return Session{}, false
	}
	return e.session, true
}

// store caches s and reports whether it is still usable.
func (v *Validator) store(key [sha256.Size]byte, s Session) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	if until, gone := v.revoked[s.ID]; gone && now.Before(until) {
		return false
	}
	until := now.Add(v.ttl)
	if !s.ExpiresAt.IsZero() && s.ExpiresAt.Before(until) {
		until = s.ExpiresAt
	}
	if !now.Before(until) {
		return false
	}
	if len(v.entries) >= v.maxEntries {
		v.sweep(now)
	}
	if len(v.entries) < v.maxEntries {
		v.entries[key] = cacheEntry{session: s, until: until}
	}
	return true
}

// Invalidate forgets a session at once, whatever cookie value it was seen
// with, and refuses it until every answer obtained earlier has expired.
func (v *Validator) Invalidate(sessionID string) {
	if sessionID == "" {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	for k, e := range v.entries {
		if e.session.ID == sessionID {
			delete(v.entries, k)
		}
	}
	v.sweep(now)
	v.revoked[sessionID] = now.Add(v.ttl + requestTimeout)
}

func (v *Validator) sweep(now time.Time) {
	for k, e := range v.entries {
		if !now.Before(e.until) {
			delete(v.entries, k)
		}
	}
	for id, until := range v.revoked {
		if !now.Before(until) {
			delete(v.revoked, id)
		}
	}
}

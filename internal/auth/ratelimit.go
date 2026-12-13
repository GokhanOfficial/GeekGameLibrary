// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"hash/maphash"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// LimitPolicy describes one failure bucket. The first FreeFailures failures
// cost nothing; each further failure locks the key for BaseLockout doubled per
// extra failure, capped at MaxLockout. A key with no failure for Forget is
// dropped.
type LimitPolicy struct {
	FreeFailures int
	BaseLockout  time.Duration
	MaxLockout   time.Duration
	Forget       time.Duration
}

// LimiterConfig configures a LoginLimiter.
type LimiterConfig struct {
	IP   LimitPolicy
	User LimitPolicy
	Now  func() time.Time // defaults to time.Now
}

// DefaultLimiterConfig is generous per IP (friends may share a NAT) and
// strict per IP/username pair.
var DefaultLimiterConfig = LimiterConfig{
	IP:   LimitPolicy{FreeFailures: 20, BaseLockout: 30 * time.Second, MaxLockout: 15 * time.Minute, Forget: 6 * time.Hour},
	User: LimitPolicy{FreeFailures: 5, BaseLockout: 30 * time.Second, MaxLockout: 15 * time.Minute, Forget: 6 * time.Hour},
}

// DefaultInviteLimiterConfig budgets invalid invite-token attempts per client
// IP. It is a limiter of its own, separate from login's, so spraying invite
// tokens cannot lock real users out of signing in (and the reverse). Only
// the IP bucket is used.
var DefaultInviteLimiterConfig = LimiterConfig{
	IP:   LimitPolicy{FreeFailures: 10, BaseLockout: 30 * time.Second, MaxLockout: 15 * time.Minute, Forget: 6 * time.Hour},
	User: LimitPolicy{FreeFailures: 10, BaseLockout: 30 * time.Second, MaxLockout: 15 * time.Minute, Forget: 6 * time.Hour},
}

const defaultMaxLimiterEntries = 10000

// LoginLimiter tracks failed password checks in memory, per client IP and per
// IP/username pair, and locks keys out with exponential backoff. State is lost on
// restart, which is acceptable for an in-process limiter. Safe for concurrent
// use.
type LoginLimiter struct {
	mu         sync.Mutex
	ip, user   limitTable
	inIP       map[string]int // in-flight reservations per IP key
	inUser     map[string]int // in-flight reservations per IP/username pair
	cfg        LimiterConfig
	now        func() time.Time
	maxEntries int
}

// Keep live counters under pressure. New keys share a bounded set of
// overflow buckets selected with a process-private hash. A successful
// attempt never clears a shared bucket on behalf of unrelated clients.
type limitTable struct {
	entries   map[string]*limitEntry
	overflow  [256]limitEntry
	seed      maphash.Seed
	nextSweep time.Time
}

func newLimitTable() limitTable {
	return limitTable{entries: make(map[string]*limitEntry), seed: maphash.MakeSeed()}
}

func (t *limitTable) lookup(key string) *limitEntry {
	if key == "" {
		return nil
	}
	if e := t.entries[key]; e != nil {
		return e
	}
	return &t.overflow[maphash.String(t.seed, key)%uint64(len(t.overflow))]
}

type limitEntry struct {
	failures    int
	lastFailure time.Time
	lockedUntil time.Time
}

// NewLoginLimiter returns an empty limiter.
func NewLoginLimiter(cfg LimiterConfig) *LoginLimiter {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &LoginLimiter{
		ip:         newLimitTable(),
		user:       newLimitTable(),
		inIP:       map[string]int{},
		inUser:     map[string]int{},
		cfg:        cfg,
		now:        now,
		maxEntries: defaultMaxLimiterEntries,
	}
}

// busyRetry is the Retry-After for an attempt rejected only because too many
// attempts for the same key are already in flight.
const busyRetry = time.Second

// Attempt is a reservation made by Begin. It counts against the key's budget
// while in flight, so a burst of parallel requests cannot all pass the check
// before any failure is recorded. Exactly one of Fail, Succeed or Release
// settles it; later calls do nothing.
type Attempt struct {
	l        *LoginLimiter
	ip, user string // normalized keys; empty means the bucket is skipped
	done     bool
}

// Begin reserves an attempt for this IP and username. It is rejected while
// either key is locked out, or when the attempts already in flight would use
// up everything the key may still try: FreeFailures+1 attempts from a clean
// slate (the last one may start the first lockout), and a single probe once a
// lockout has expired. An empty ip or username skips that bucket. Callers
// must settle the returned Attempt.
func (l *LoginLimiter) Begin(ip, username string) (a *Attempt, retryAfter time.Duration, ok bool) {
	return l.begin(limitKeys(ip, username))
}

func (l *LoginLimiter) begin(ik, uk string) (a *Attempt, retryAfter time.Duration, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	e1, e2 := l.ip.lookup(ik), l.user.lookup(uk)
	for _, e := range []*limitEntry{e1, e2} {
		if e != nil && now.Before(e.lockedUntil) {
			retryAfter = max(retryAfter, e.lockedUntil.Sub(now))
		}
	}
	if retryAfter > 0 {
		return nil, retryAfter, false
	}
	if ik != "" && l.inIP[ik] >= slots(e1, l.cfg.IP, now) || uk != "" && l.inUser[uk] >= slots(e2, l.cfg.User, now) {
		return nil, busyRetry, false
	}
	if ik != "" {
		l.inIP[ik]++
	}
	if uk != "" {
		l.inUser[uk]++
	}
	return &Attempt{l: l, ip: ik, user: uk}, 0, true
}

// slots is how many attempts may be in flight for a key with entry e.
func slots(e *limitEntry, p LimitPolicy, now time.Time) int {
	failures := 0
	if e != nil && (now.Sub(e.lastFailure) < p.Forget || now.Before(e.lockedUntil)) {
		failures = e.failures
	}
	if failures > p.FreeFailures {
		return 1 // lockout expired: probe once
	}
	return p.FreeFailures + 1 - failures
}

// release drops the reservation. The caller holds l.mu.
func (a *Attempt) release() bool {
	if a == nil || a.done {
		return false
	}
	a.done = true
	dec(a.l.inIP, a.ip)
	dec(a.l.inUser, a.user)
	return true
}

func dec(m map[string]int, k string) {
	if k == "" {
		return
	}
	if m[k] <= 1 {
		delete(m, k)
		return
	}
	m[k]--
}

// Release gives the reservation back without recording a failure, for
// attempts that ended for reasons unrelated to the credentials (internal
// errors, a busy hasher).
func (a *Attempt) Release() {
	if a == nil {
		return
	}
	a.l.mu.Lock()
	defer a.l.mu.Unlock()
	a.release()
}

// Fail settles the reservation as a failed attempt.
func (a *Attempt) Fail() {
	if a == nil {
		return
	}
	a.l.mu.Lock()
	defer a.l.mu.Unlock()
	if !a.release() {
		return
	}
	a.l.recordFail(a.ip, a.user)
}

// Succeed settles the reservation as a success: it clears the pair's
// failures, and leaves the IP bucket to decay.
func (a *Attempt) Succeed() {
	if a == nil {
		return
	}
	a.l.mu.Lock()
	defer a.l.mu.Unlock()
	if !a.release() {
		return
	}
	if a.user != "" {
		delete(a.l.user.entries, a.user)
	}
}

func (l *LoginLimiter) inflightSize() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.inIP) + len(l.inUser)
}

// Allow reports whether an attempt for this IP and username is currently
// locked out, without reserving anything. When not allowed, retryAfter is how
// long the longer of the two lockouts still lasts. An empty ip or username
// skips that bucket. Request paths use Begin instead.
func (l *LoginLimiter) Allow(ip, username string) (retryAfter time.Duration, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	ik, uk := limitKeys(ip, username)
	for _, e := range []*limitEntry{l.ip.lookup(ik), l.user.lookup(uk)} {
		if e != nil && now.Before(e.lockedUntil) {
			retryAfter = max(retryAfter, e.lockedUntil.Sub(now))
		}
	}
	return retryAfter, retryAfter == 0
}

// Fail records a failed attempt.
func (l *LoginLimiter) Fail(ip, username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recordFail(limitKeys(ip, username))
}

func (l *LoginLimiter) recordFail(ik, uk string) {
	now := l.now()
	if ik != "" {
		l.fail(&l.ip, ik, l.cfg.IP, now)
	}
	if uk != "" {
		l.fail(&l.user, uk, l.cfg.User, now)
	}
}

// Sweep drops entries that are no longer locked and past their forget window.
func (l *LoginLimiter) Sweep() {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	sweep(&l.ip, l.cfg.IP, now)
	sweep(&l.user, l.cfg.User, now)
}

func (l *LoginLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.ip.entries) + len(l.user.entries)
}

func (l *LoginLimiter) fail(t *limitTable, key string, p LimitPolicy, now time.Time) {
	if len(t.entries) >= l.maxEntries && !now.Before(t.nextSweep) {
		sweep(t, p, now)
		t.nextSweep = now.Add(time.Second)
	}
	e := t.lookup(key)
	if !now.Before(e.lockedUntil) && now.Sub(e.lastFailure) >= p.Forget {
		*e = limitEntry{}
	}
	if e.failures == 0 && len(t.entries) < l.maxEntries && t.entries[key] == nil {
		e = &limitEntry{}
		t.entries[key] = e
	}
	e.failures++
	e.lastFailure = now
	if over := e.failures - p.FreeFailures; over > 0 {
		d := p.MaxLockout
		if over <= 30 {
			d = min(p.BaseLockout<<(over-1), p.MaxLockout)
		}
		e.lockedUntil = now.Add(d)
	}
}

func sweep(t *limitTable, p LimitPolicy, now time.Time) {
	for k, e := range t.entries {
		if !now.Before(e.lockedUntil) && now.Sub(e.lastFailure) >= p.Forget {
			delete(t.entries, k)
		}
	}
}

func limitKeys(ip, username string) (string, string) {
	ip = ipKey(ip)
	username = strings.ToLower(strings.TrimSpace(username))
	if len(username) > 64 {
		username = username[:64]
	}
	if username == "" {
		return ip, ""
	}
	return ip, ip + "\x00" + username
}

// ipKey groups IPv6 clients by /64, since one host usually controls a whole
// /64 and could otherwise rotate addresses.
func ipKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap()
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.String()
}

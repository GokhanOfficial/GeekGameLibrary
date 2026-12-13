// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time          { return c.t }
func (c *fakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

func newClock() *fakeClock { return &fakeClock{t: time.Unix(1_800_000_000, 0)} }

func testLimiter(c *fakeClock) *LoginLimiter {
	return NewLoginLimiter(LimiterConfig{
		IP:   LimitPolicy{FreeFailures: 10, BaseLockout: 30 * time.Second, MaxLockout: 15 * time.Minute, Forget: 6 * time.Hour},
		User: LimitPolicy{FreeFailures: 3, BaseLockout: 30 * time.Second, MaxLockout: 15 * time.Minute, Forget: 6 * time.Hour},
		Now:  c.Now,
	})
}

func TestLimiterLocksUserWithExponentialBackoff(t *testing.T) {
	c := newClock()
	l := testLimiter(c)
	for i := range 3 {
		if _, ok := l.Allow("192.0.2.1", "alice"); !ok {
			t.Fatalf("attempt %d should be allowed", i)
		}
		l.Fail("192.0.2.1", "alice")
	}
	// Fourth failure starts the lockout.
	l.Fail("192.0.2.1", "alice")
	ra, ok := l.Allow("192.0.2.1", "ALICE") // same IP, case-insensitive username
	if ok || ra != 30*time.Second {
		t.Fatalf("after 4 failures: retry=%v ok=%v", ra, ok)
	}
	c.Advance(30 * time.Second)
	if _, ok := l.Allow("192.0.2.1", "alice"); !ok {
		t.Fatal("lockout should expire")
	}
	l.Fail("192.0.2.1", "alice")
	if ra, _ := l.Allow("192.0.2.1", "alice"); ra != 60*time.Second {
		t.Fatalf("second lockout = %v, want 60s", ra)
	}
	for range 20 {
		l.Fail("192.0.2.1", "alice")
	}
	if ra, _ := l.Allow("192.0.2.1", "alice"); ra != 15*time.Minute {
		t.Fatalf("lockout must cap at 15m, got %v", ra)
	}
	// Other users are unaffected.
	if _, ok := l.Allow("192.0.2.200", "bob"); !ok {
		t.Fatal("bob must not be locked")
	}
}

func TestLimiterLocksIP(t *testing.T) {
	c := newClock()
	l := testLimiter(c)
	for i := range 11 {
		l.Fail("198.51.100.7", "user"+string(rune('a'+i)))
	}
	if _, ok := l.Allow("198.51.100.7", "fresh"); ok {
		t.Fatal("IP should be locked after 11 failures across usernames")
	}
	if _, ok := l.Allow("198.51.100.8", "fresh"); !ok {
		t.Fatal("other IP must be allowed")
	}
}

func TestLimiterGroupsIPv6By64(t *testing.T) {
	c := newClock()
	l := testLimiter(c)
	for i := range 11 {
		l.Fail("2001:db8:1:2::"+string(rune('1'+i%9)), "")
	}
	if _, ok := l.Allow("2001:db8:1:2:ffff::1", ""); ok {
		t.Fatal("addresses in one /64 share a bucket")
	}
}

func TestLimiterSuccessResetsUser(t *testing.T) {
	c := newClock()
	l := testLimiter(c)
	for range 3 {
		l.Fail("192.0.2.1", "alice")
	}
	a, _, ok := l.Begin("192.0.2.1", "alice")
	if !ok {
		t.Fatal("expected a free slot")
	}
	a.Succeed()
	l.Fail("192.0.2.1", "alice")
	if _, ok := l.Allow("192.0.2.1", "alice"); !ok {
		t.Fatal("success must reset the user counter")
	}
}

func TestLimiterForgetsAfterIdle(t *testing.T) {
	c := newClock()
	l := testLimiter(c)
	for range 5 {
		l.Fail("192.0.2.1", "alice")
	}
	c.Advance(7 * time.Hour)
	l.Sweep()
	if n := l.size(); n != 0 {
		t.Fatalf("sweep left %d entries", n)
	}
	l.Fail("192.0.2.1", "alice")
	if _, ok := l.Allow("192.0.2.1", "alice"); !ok {
		t.Fatal("old failures must be forgotten")
	}
}

func TestLimiterBoundedMemory(t *testing.T) {
	c := newClock()
	l := testLimiter(c)
	l.maxEntries = 100
	for i := range 1000 {
		l.Fail("", "u"+time.Duration(i).String())
	}
	if n := l.size(); n > 100 {
		t.Fatalf("limiter grew to %d entries", n)
	}
}

func TestLimiterReservationsCountInFlightAttempts(t *testing.T) {
	c := newClock()
	l := testLimiter(c) // user: 3 free failures, so 4 attempts may be in flight
	var held []*Attempt
	for i := range 4 {
		a, _, ok := l.Begin("192.0.2.1", "alice")
		if !ok {
			t.Fatalf("attempt %d should be admitted", i)
		}
		held = append(held, a)
	}
	if _, ra, ok := beginRetry(l, "192.0.2.1", "alice"); ok || ra <= 0 {
		t.Fatalf("fifth parallel attempt: retry=%v ok=%v, want rejection with Retry-After", ra, ok)
	}
	// Other usernames from another IP are unaffected.
	if a, _, ok := l.Begin("192.0.2.3", "bob"); !ok {
		t.Fatal("bob must not be limited")
	} else {
		a.Release()
	}
	// Releasing without a verdict frees the slot and records nothing.
	held[0].Release()
	held[0].Release() // idempotent
	a, _, ok := l.Begin("192.0.2.1", "alice")
	if !ok {
		t.Fatal("released slot should be reusable")
	}
	a.Release()
	// Failures convert reservations into failures; the 4th one locks.
	for _, h := range held[1:] {
		h.Fail()
	}
	last, _, ok := l.Begin("192.0.2.1", "alice")
	if !ok {
		t.Fatal("the attempt after three free failures is still allowed")
	}
	last.Fail()
	if _, ra, ok := beginRetry(l, "192.0.2.1", "alice"); ok || ra <= 0 {
		t.Fatalf("after the 4th failure: ok=%v retry=%v", ok, ra)
	}
}

func beginRetry(l *LoginLimiter, ip, user string) (*Attempt, time.Duration, bool) {
	a, ra, ok := l.Begin(ip, user)
	if ok {
		a.Release()
	}
	return a, ra, ok
}

func TestLimiterReservationAfterLockoutAllowsOneProbe(t *testing.T) {
	c := newClock()
	l := testLimiter(c)
	for range 4 {
		l.Fail("192.0.2.1", "alice")
	}
	c.Advance(31 * time.Second)
	a, _, ok := l.Begin("192.0.2.1", "alice")
	if !ok {
		t.Fatal("one probe must be allowed once the lockout expired")
	}
	if _, _, ok := l.Begin("192.0.2.1", "alice"); ok {
		t.Fatal("a parallel second probe must be rejected")
	}
	a.Succeed()
	if a2, _, ok := l.Begin("192.0.2.1", "alice"); !ok {
		t.Fatal("success clears the user's failures")
	} else {
		a2.Release()
	}
}

func TestLimiterReservationsCountPerIP(t *testing.T) {
	c := newClock()
	l := testLimiter(c) // ip: 10 free failures, so 11 attempts in flight
	var held []*Attempt
	for i := range 11 {
		a, _, ok := l.Begin("198.51.100.7", "user"+string(rune('a'+i)))
		if !ok {
			t.Fatalf("attempt %d should be admitted", i)
		}
		held = append(held, a)
	}
	if _, _, ok := l.Begin("198.51.100.7", "fresh"); ok {
		t.Fatal("12th parallel attempt from one IP must be rejected")
	}
	for _, h := range held {
		h.Release()
	}
	if l.inflightSize() != 0 {
		t.Fatalf("in-flight bookkeeping leaked: %d", l.inflightSize())
	}
}

func TestLimiterFullRetainsLiveCountersAndLimitsOverflow(t *testing.T) {
	c := newClock()
	l := testLimiter(c)
	l.maxEntries = 1
	for range 3 {
		l.Fail("", "alice")
	}
	l.Fail("", "bob")
	l.Fail("", "alice")
	if _, ok := l.Allow("", "alice"); ok {
		t.Error("live counter was reset")
	}
	for range 3 {
		a, _, ok := l.Begin("", "bob")
		if !ok {
			t.Fatal("unexpected rejection")
		}
		a.Fail()
	}
	if _, _, ok := beginRetry(l, "", "bob"); ok {
		t.Error("overflow attempts went untracked")
	}
	c.Advance(7 * time.Hour)
	l.Fail("", "dave")
	_, key := limitKeys("", "dave")
	if l.size() != 1 || l.user.entries[key] == nil {
		t.Error("stale entries were not reclaimed")
	}
}

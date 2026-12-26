// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"slices"
	"sync"
	"time"
)

const (
	// catalogInterval is the pace of ITAD and Luna. One Luna refresh is two
	// requests, so it must not get shorter (D32).
	catalogInterval = time.Hour

	epicInterval = 30 * time.Minute
	// Epic normally switches at 11:00 in New York, which is 15:00 or 16:00 UTC.
	// It is checked more often around then, whatever the feed announced.
	epicUsualFrom     = 15 * time.Hour
	epicUsualUntil    = 18 * time.Hour
	epicUsualInterval = 5 * time.Minute
	// epicWaitInterval applies from the switch until the new offer is there.
	epicWaitInterval = 2 * time.Minute
	epicWaitLimit    = 24 * time.Hour
	epicSwitchDelay  = 5 * time.Second
	// epicMinGap bounds every trigger together: schedule, readers and admins.
	epicMinGap = time.Minute
	// epicStaleAfter is the snapshot age at which a reader triggers a refresh.
	epicStaleAfter = 10 * time.Minute
)

// worker refreshes one source. Only its own goroutine fetches, so concurrent
// triggers join the running or queued refresh.
type worker struct {
	source Source
	wake   chan struct{}

	mu       sync.Mutex
	running  bool
	last     time.Time // start of the latest attempt
	switchAt time.Time
}

// request asks for a refresh now and reports whether one is queued or running.
// It never blocks.
func (w *worker) request(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running || len(w.wake) > 0 {
		return true
	}
	if w.source.Name() == sourceEpic && !w.last.IsZero() && now.Sub(w.last) < epicMinGap {
		return false
	}
	w.wake <- struct{}{} // buffered, and mu is held by every sender
	return true
}

func (w *worker) active() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running || len(w.wake) > 0
}

func (w *worker) begin(now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running, w.last = true, now
	select {
	case <-w.wake: // served by this refresh
	default:
	}
}

func (w *worker) end() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running = false
}

func (w *worker) setSwitch(at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.switchAt = at
}

func (w *worker) next() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.source.Name() == sourceEpic {
		return nextEpicCheck(w.last, w.switchAt)
	}
	return w.last.Add(catalogInterval)
}

// waiting reports whether the switch at the given time passed without its offer.
func waiting(switchAt, now time.Time) bool {
	return !switchAt.IsZero() && !switchAt.After(now) && now.Before(switchAt.Add(epicWaitLimit))
}

func nextEpicCheck(last, switchAt time.Time) time.Time {
	if waiting(switchAt, last) {
		return last.Add(epicWaitInterval)
	}
	day := last.UTC().Truncate(24 * time.Hour)
	from, until := day.Add(epicUsualFrom), day.Add(epicUsualUntil)
	next := last.Add(epicInterval)
	if !last.Before(from) && last.Before(until) {
		next = last.Add(epicUsualInterval)
	}
	// A check that would fall on or after a switch moves to just after it.
	for _, at := range []time.Time{from, switchAt} {
		if at.After(last) && !next.Before(at) {
			next = at.Add(epicSwitchDelay)
		}
	}
	if soonest := last.Add(epicMinGap); next.Before(soonest) {
		return soonest
	}
	return next
}

// nextSwitch returns when Epic's next offer is due: a past time while the
// server still waits for it, or zero when the feed gives no hint.
func nextSwitch(previous time.Time, snap Snapshot, now time.Time) time.Time {
	if waiting(previous, now) && !slices.ContainsFunc(snap.Items, func(item Item) bool {
		// Epic may start an offer slightly before the announced time.
		return !item.Published.Before(previous.Add(-time.Hour))
	}) {
		return previous
	}
	var next, lastExpiry time.Time
	for _, at := range snap.Announced {
		if waiting(at, now) {
			return at
		}
		if at.After(now) {
			next = earliest(next, at)
		}
	}
	for _, item := range snap.Items {
		if item.Expires != nil && item.Expires.After(lastExpiry) {
			lastExpiry = *item.Expires
		}
	}
	next = earliest(next, lastExpiry)
	// An empty or incomplete answer does not cancel a known switch.
	if (snap.Partial || len(snap.Items) == 0) && previous.After(now) {
		next = earliest(next, previous)
	}
	return next
}

// earliest ignores zero times.
func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

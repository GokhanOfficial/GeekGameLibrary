// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"slices"
	"sync"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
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
	// epicEarlyStart is how long before the announced time the new offer may start.
	epicEarlyStart = 5 * time.Minute
	// epicMinGap bounds every trigger together: schedule, readers and admins.
	epicMinGap = time.Minute
	// epicStaleAfter is the snapshot age at which a reader triggers a refresh.
	epicStaleAfter = 10 * time.Minute
)

// worker refreshes one source. Only its own goroutine fetches, so concurrent
// triggers join the running or queued refresh.
type worker struct {
	source Source
	wake   chan struct{} // tells a sleeping worker that next changed

	mu      sync.Mutex
	running bool
	asked   bool
	last    time.Time   // start of the latest attempt
	due     []time.Time // when to look for a new offer
}

// request asks for a refresh and reports whether one is queued or running. It
// never blocks. A source asked again too soon refuses, unless the caller accepts
// a refresh that runs as soon as the source allows it.
func (w *worker) request(now time.Time, later bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running || w.asked {
		return true
	}
	if !later && now.Before(w.soonest()) {
		return false
	}
	w.asked = true
	select {
	case w.wake <- struct{}{}:
	default:
	}
	return true
}

// soonest returns when the source may be asked again. The caller holds mu.
func (w *worker) soonest() time.Time {
	if w.source.Name() == sourceEpic {
		return w.last.Add(epicMinGap)
	}
	return w.last
}

func (w *worker) active() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running || w.asked
}

func (w *worker) begin(now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running, w.asked, w.last = true, false, now
}

func (w *worker) end() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running = false
}

func (w *worker) setDue(due ...time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.due = due
}

func (w *worker) next() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.asked {
		return w.soonest()
	}
	if w.source.Name() == sourceEpic {
		return nextEpicCheck(w.last, w.due...)
	}
	return w.last.Add(catalogInterval)
}

// waiting reports whether the switch at the given time passed without its offer.
func waiting(switchAt, now time.Time) bool {
	return !switchAt.IsZero() && !switchAt.After(now) && now.Before(switchAt.Add(epicWaitLimit))
}

func nextEpicCheck(last time.Time, due ...time.Time) time.Time {
	if slices.ContainsFunc(due, func(at time.Time) bool { return waiting(at, last) }) {
		return last.Add(epicWaitInterval)
	}
	day := last.UTC().Truncate(24 * time.Hour)
	from, until := day.Add(epicUsualFrom), day.Add(epicUsualUntil)
	next := last.Add(epicInterval)
	if !last.Before(from) && last.Before(until) {
		next = last.Add(epicUsualInterval)
	}
	// A check that would fall on or after a switch moves to just after it.
	for _, at := range append([]time.Time{from}, due...) {
		if at.After(last) && !next.Before(at) {
			next = at.Add(epicSwitchDelay)
		}
	}
	if soonest := last.Add(epicMinGap); next.Before(soonest) {
		return soonest
	}
	return next
}

// nextSwitch returns the offer that is due next, or due already and still
// awaited. Until the announced offer is there or the feed gives it another start,
// it is remembered: a feed that merely stops listing it proves nothing. Without
// any announcement the next offer is due when the last one ends.
func nextSwitch(remembered announcement, listed []announcement, runs []sqlc.GiveawayRunsRow, now time.Time) announcement {
	candidates := slices.Clone(listed)
	if remembered.offer != "" && !slices.ContainsFunc(listed, func(a announcement) bool { return a.offer == remembered.offer }) {
		candidates = append(candidates, remembered)
	}
	var next announcement
	for _, a := range candidates {
		if (a.start.After(now) || waiting(a.start, now)) && !delivered(a, runs, now) &&
			(next.start.IsZero() || a.start.Before(next.start)) {
			next = a
		}
	}
	if next.start.IsZero() {
		next.start = lastEnd(runs)
	}
	return next
}

// delivered reports whether an announced offer is there. The announcement is
// often a placeholder with another ID than the game that replaces it, so once it
// is due any offer that was not running before the switch counts.
func delivered(a announcement, runs []sqlc.GiveawayRunsRow, now time.Time) bool {
	return slices.ContainsFunc(runs, func(run sqlc.GiveawayRunsRow) bool {
		if run.MissingSince.Valid {
			return false
		}
		if run.ExternalID == a.offer && run.ExpiresAt.Int64 > a.start.Unix() {
			return true
		}
		return !a.start.After(now) && run.PublishedAt > a.start.Add(-epicEarlyStart).Unix()
	})
}

// lastEnd returns when the last running offer ends or ended.
func lastEnd(runs []sqlc.GiveawayRunsRow) time.Time {
	if len(runs) == 0 {
		return time.Time{}
	}
	return timeOf(runs[0].ExpiresAt)
}

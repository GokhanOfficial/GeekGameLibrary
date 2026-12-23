// SPDX-License-Identifier: AGPL-3.0-or-later

package sync

import (
	"context"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

type panicConn struct{ *fakeConn }

func (panicConn) FetchLibrary(context.Context, stores.AccountRef, []byte) (stores.LibraryResult, error) {
	panic("connector bug")
}

// slowMatcher waits for the end of its context, like a long IGDB lookup.
type slowMatcher struct{ started chan struct{} }

func (m slowMatcher) MatchUnmatched(ctx context.Context) (int, error) {
	close(m.started)
	<-ctx.Done()
	return 0, ctx.Err()
}

// Docker kills the container after ten seconds, so matching must not hold up
// a shutdown. The library itself is stored by then.
func TestShutdownInterruptsMatching(t *testing.T) {
	e := newEnv(t)
	m := slowMatcher{make(chan struct{})}
	e.svc.matcher = m
	e.conn.set(stores.LibraryResult{Items: items(2)}, nil)
	ctx, cancel := context.WithCancel(t.Context())
	e.svc.Start(ctx)
	e.svc.Enqueue(e.acct)
	<-m.started
	cancel()
	done := make(chan struct{})
	go func() { e.svc.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("matching held up the shutdown")
	}
	if a := e.account(t); a.Status != StatusOK || a.ItemCount != 2 {
		t.Errorf("account: %+v, want the stored sync", a)
	}
}

type panicMatcher struct{}

func (panicMatcher) MatchUnmatched(context.Context) (int, error) { panic("matcher bug") }

func TestConnectorPanicIsAFailedSync(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{Items: items(4)}, nil)
	e.sync(t)

	e.svc.registry.byStore[stores.GOG] = panicConn{e.conn}
	e.svc.sem = make(chan struct{}, 1)
	// Twice: the account and the only slot must be free again.
	for range 2 {
		if !e.svc.Enqueue(e.acct) {
			t.Fatal("the account is still claimed after a panic")
		}
		e.svc.Wait()
	}
	a := e.account(t)
	if a.Status != StatusError || a.StatusCode.String != CodeSyncFailed || a.LastError.String != msgSyncFailed {
		t.Errorf("account after a panic: %+v", a)
	}
	if want := e.clock.Now().Add(failureRetryMax).Unix(); a.NextSyncAt != want {
		t.Errorf("next_sync_at = %d, want %d", a.NextSyncAt, want)
	}
	if n := e.liveOwnerships(t); n != 4 {
		t.Errorf("ownerships = %d, want 4 (D13)", n)
	}
}

func TestMatcherPanicKeepsTheSyncResult(t *testing.T) {
	e := newEnv(t)
	e.svc.matcher = panicMatcher{}
	e.conn.set(stores.LibraryResult{Items: items(2)}, nil)
	e.sync(t)
	if a := e.account(t); a.Status != StatusOK || a.ItemCount != 2 {
		t.Errorf("account: %+v, want a successful sync", a)
	}
}

func TestSchedulerSurvivesAPanic(t *testing.T) {
	e := newEnv(t)
	e.conn.set(stores.LibraryResult{Items: items(1)}, nil)
	e.svc.matcher = panicMatcher{}
	e.sync(t) // leaves a product unmatched, so every tick calls the matcher

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { e.svc.Run(ctx, time.Millisecond); close(done) }()
	// The account becomes due while ticks panic, and still gets its sync.
	e.clock.Add(13 * time.Hour)
	deadline := time.Now().Add(5 * time.Second)
	for {
		e.conn.mu.Lock()
		calls := e.conn.calls
		e.conn.mu.Unlock()
		if calls >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the scheduler stopped after a panic")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
}

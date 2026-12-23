// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunSurvivesAPanic(t *testing.T) {
	h := newHarness(t)
	h.steam("620", "Portal 2")
	var calls atomic.Int32
	h.fake.failLookup = func(int) error {
		if calls.Add(1) == 1 {
			panic("lookup bug")
		}
		return nil
	}
	h.svc.backoff = time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { h.svc.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for h.count(`SELECT COUNT(*) FROM store_products WHERE igdb_checked_at IS NOT NULL`) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no pass finished after the panic")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
}

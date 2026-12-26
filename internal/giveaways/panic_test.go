// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/dbtest"
)

type sourceFunc struct {
	name  string
	fetch func() ([]Item, error)
}

func (s sourceFunc) Name() string { return s.name }
func (sourceFunc) Enabled() bool  { return true }
func (s sourceFunc) Fetch(context.Context) (Snapshot, error) {
	items, err := s.fetch()
	return Snapshot{Items: items}, err
}

// A panic outside a source, here from a nil query set, must not end Run either.
func TestRunSurvivesAPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(Options{Sources: []Source{sourceFunc{sourceLuna, func() ([]Item, error) { return nil, errCatalog }}}})
		s.q = nil
		begin := time.Now()
		start(t, s)
		time.Sleep(catalogInterval + time.Minute)
		if w := s.workers[sourceLuna]; w.active() || !w.last.Equal(begin.Add(catalogInterval)) {
			t.Fatalf("no second round after the panic: last at %v", w.last)
		}
	})
}

func TestSourcePanicDoesNotStopTheOthers(t *testing.T) {
	conn := dbtest.Open(t)
	s := New(Options{DB: conn, Sources: []Source{
		sourceFunc{sourceEpic, func() ([]Item, error) { panic("parser bug") }},
		sourceFunc{sourceLuna, func() ([]Item, error) {
			return []Item{{ExternalID: "1", Title: "Example", URL: "https://example.com/1", DetailsURL: "https://example.com/1", Published: time.Unix(1, 0)}}, nil
		}},
	}})
	if err := s.refreshAll(t.Context()); err == nil {
		t.Fatal("the panic was not reported")
	}
	var count int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM giveaways WHERE source = ?`, sourceLuna).Scan(&count); err != nil || count != 1 {
		t.Fatalf("giveaways of the healthy source = %d, %v; want 1", count, err)
	}
	var code string
	if err := conn.QueryRow(`SELECT last_error FROM giveaway_sync WHERE source = ?`, sourceEpic).Scan(&code); err != nil || code != "fetch" {
		t.Fatalf("last_error = %q, %v; want fetch", code, err)
	}
}

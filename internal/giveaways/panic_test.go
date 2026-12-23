// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"context"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
)

type sourceFunc struct {
	name  string
	fetch func() ([]Item, error)
}

func (s sourceFunc) Name() string                          { return s.name }
func (sourceFunc) Enabled() bool                           { return true }
func (s sourceFunc) Fetch(context.Context) ([]Item, error) { return s.fetch() }

// A panic outside a source, here from a nil query set, must not end Run either.
func TestRunSurvivesAPanic(t *testing.T) {
	s := New(Options{Sources: []Source{sourceFunc{sourceEpic, func() ([]Item, error) { return nil, errCatalog }}}})
	s.q = nil
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	s.pending <- struct{}{}
	s.pending <- struct{}{} // accepted only when Run reached its next round
	cancel()
	<-done
}

func TestSourcePanicDoesNotStopTheOthers(t *testing.T) {
	conn, err := db.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := db.Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	s := New(Options{DB: conn, Sources: []Source{
		sourceFunc{sourceEpic, func() ([]Item, error) { panic("parser bug") }},
		sourceFunc{sourceLuna, func() ([]Item, error) {
			return []Item{{ExternalID: "1", Title: "Example", URL: "https://example.com/1", DetailsURL: "https://example.com/1", Published: time.Unix(1, 0)}}, nil
		}},
	}})
	if err := s.refresh(t.Context()); err == nil {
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

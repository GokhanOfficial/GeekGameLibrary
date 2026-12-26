// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/dbtest"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/imgproxy"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/library"
)

// These tests run inside synctest bubbles: time.Now and every timer use a fake
// clock that starts on 2000-01-01 and advances only when all goroutines wait.

var epicSwitch = time.Date(2000, 1, 1, 16, 0, 0, 0, time.UTC)

// upstream is a fake transport that records when it was asked.
type upstream struct {
	mu     sync.Mutex
	calls  []time.Time
	answer func(req *http.Request, now time.Time) (int, string)
}

func (u *upstream) RoundTrip(req *http.Request) (*http.Response, error) {
	now := time.Now()
	u.mu.Lock()
	u.calls = append(u.calls, now)
	u.mu.Unlock()
	status, body := u.answer(req, now)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func (u *upstream) between(from, until time.Time) []time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []time.Time
	for _, at := range u.calls {
		if !at.Before(from) && at.Before(until) {
			out = append(out, at)
		}
	}
	return out
}

func feedOffer(title, list string, start time.Time) string {
	return fmt.Sprintf(`{"id":%q,"title":%q,"offerType":"OTHERS","status":"ACTIVE","productSlug":"example","price":{"totalPrice":{"discountPrice":0}},
		"promotions":{%q:[{"promotionalOffers":[{"startDate":%q,"endDate":%q,"discountSetting":{"discountType":"PERCENTAGE","discountPercentage":0}}]}]}}`,
		title, title, list, start.Format(time.RFC3339), start.Add(24*time.Hour).Format(time.RFC3339))
}

func feed(offers ...string) string {
	return `{"data":{"Catalog":{"searchStore":{"elements":[` + strings.Join(offers, ",") + `]}}}}`
}

// oldFeed gives away a game until epicSwitch, newFeed one from then on.
func oldFeed() string {
	return feed(feedOffer("Old Game", "promotionalOffers", epicSwitch.Add(-24*time.Hour)),
		feedOffer("Mystery Game 2", "upcomingPromotionalOffers", epicSwitch))
}

func newFeed() string {
	return feed(feedOffer("New Game", "promotionalOffers", epicSwitch),
		feedOffer("Mystery Game 3", "upcomingPromotionalOffers", epicSwitch.Add(24*time.Hour)))
}

func epicAt(u *upstream) Source {
	src := Epic(true)
	src.http.client.Transport = u
	return src
}

func scheduleDB(t *testing.T) *sql.DB {
	conn := dbtest.Open(t)
	mustExec(t, conn, "INSERT INTO users (id, username, display_name, role, created_at) VALUES (1,'viewer','Viewer','user',1)")
	return conn
}

func scheduleService(conn *sql.DB, sources ...Source) *Service {
	signer := imgproxy.NewSigner(bytes.Repeat([]byte{1}, 32))
	return New(Options{DB: conn, Sources: sources, Library: library.New(conn, signer, nil), Signer: signer})
}

// start runs svc until the returned function is called.
func start(t *testing.T, svc *Service) (stop func()) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { svc.Run(ctx); close(done) }()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	return stop
}

func sleepUntil(at time.Time) {
	time.Sleep(time.Until(at))
	synctest.Wait()
}

func listAll(t *testing.T, svc *Service) (Response, []string) {
	t.Helper()
	got, err := svc.List(t.Context(), 1, library.Scope{}, false)
	if err != nil {
		t.Fatal(err)
	}
	titles := []string{}
	for _, g := range got.Giveaways {
		titles = append(titles, g.Title)
	}
	return got, titles
}

// stored reads the visible titles without the side effects of List.
func stored(t *testing.T, conn *sql.DB) string {
	t.Helper()
	var titles sql.NullString
	if err := conn.QueryRow(`SELECT group_concat(title) FROM giveaways WHERE missing_since IS NULL AND expires_at > ?`, time.Now().Unix()).Scan(&titles); err != nil {
		t.Fatal(err)
	}
	return titles.String
}

func wantEvery(t *testing.T, calls []time.Time, first time.Time, step time.Duration, count int) {
	t.Helper()
	if len(calls) != count {
		t.Fatalf("%d requests, want %d: %v", len(calls), count, calls)
	}
	for i, at := range calls {
		if want := first.Add(time.Duration(i) * step); !at.Equal(want) {
			t.Fatalf("request %d at %v, want %v", i, at, want)
		}
	}
}

func TestLatePublication(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		published := epicSwitch.Add(13 * time.Minute)
		u := &upstream{answer: func(_ *http.Request, now time.Time) (int, string) {
			if now.Before(published) {
				return 200, oldFeed()
			}
			return 200, newFeed()
		}}
		conn := scheduleDB(t)
		svc := scheduleService(conn, epicAt(u))
		start(t, svc)
		sleepUntil(epicSwitch.Add(-time.Second))
		if got := stored(t, conn); got != "Old Game" {
			t.Fatalf("before the switch: %q", got)
		}
		sleepUntil(published.Add(2 * time.Minute))
		wantEvery(t, u.between(epicSwitch, published.Add(2*time.Minute)), epicSwitch.Add(5*time.Second), 2*time.Minute, 8)
		if got := stored(t, conn); got != "New Game" {
			t.Fatalf("after the publication: %q", got)
		}
		got, titles := listAll(t, svc)
		if next := got.Sources[1].NextSwitchAt; !slices.Equal(titles, []string{"New Game"}) || next == nil || *next != epicSwitch.Add(24*time.Hour).Unix() || got.Refreshing {
			t.Fatalf("list after the publication: %+v", got)
		}
		// The short interval ends with the wait.
		if calls := u.between(published.Add(2*time.Minute), epicSwitch.Add(time.Hour)); len(calls) != 0 && calls[1].Sub(calls[0]) != epicUsualInterval {
			t.Fatalf("still polling fast: %v", calls)
		}
	})
}

func TestFailuresAcrossTheSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		from, until := epicSwitch.Add(-10*time.Minute), epicSwitch.Add(5*time.Hour)
		u := &upstream{answer: func(_ *http.Request, now time.Time) (int, string) {
			switch {
			case now.Before(from):
				return 200, oldFeed()
			case now.Before(until):
				return 502, "raw upstream text"
			}
			return 200, newFeed()
		}}
		conn := scheduleDB(t)
		svc := scheduleService(conn, epicAt(u))
		start(t, svc)
		sleepUntil(until)
		wantEvery(t, u.between(epicSwitch, until), epicSwitch.Add(5*time.Second), 2*time.Minute, 150)
		var rows int
		var code string
		if err := conn.QueryRow(`SELECT (SELECT COUNT(*) FROM giveaways WHERE missing_since IS NULL), last_error FROM giveaway_sync WHERE source = 'epic'`).Scan(&rows, &code); err != nil || rows != 1 || code != "fetch" {
			t.Fatalf("failures changed the rows: %d, %q, %v", rows, code, err)
		}
		sleepUntil(until.Add(2 * time.Minute))
		if got := stored(t, conn); got != "New Game" {
			t.Fatalf("after the recovery: %q", got)
		}
	})
}

func TestRestartInsideTheWait(t *testing.T) {
	for name, answer := range map[string]func() (int, string){
		"failing feed": func() (int, string) { return 500, "" },
		"empty feed":   func() (int, string) { return 200, feed() },
		"old feed":     func() (int, string) { return 200, oldFeed() },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				restart, published := epicSwitch.Add(7*time.Minute), epicSwitch.Add(3*time.Hour)
				u := &upstream{answer: func(_ *http.Request, now time.Time) (int, string) {
					switch {
					case now.Before(epicSwitch):
						return 200, oldFeed()
					case now.Before(published):
						return answer()
					}
					return 200, newFeed()
				}}
				conn := scheduleDB(t)
				stop := start(t, scheduleService(conn, epicAt(u)))
				sleepUntil(restart)
				stop()
				svc := scheduleService(conn, epicAt(u))
				start(t, svc)
				sleepUntil(published)
				wantEvery(t, u.between(restart, published), restart, 2*time.Minute, 87)
				if got, titles := listAll(t, svc); len(titles) != 0 || got.Sources[1].NextSwitchAt == nil || *got.Sources[1].NextSwitchAt != epicSwitch.Unix() {
					t.Fatalf("the restart forgot the switch: %+v", got)
				}
				sleepUntil(published.Add(2 * time.Minute))
				if got := stored(t, conn); got != "New Game" {
					t.Fatalf("after the publication: %q", got)
				}
			})
		})
	}
}

func TestNoKnownSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := &upstream{answer: func(_ *http.Request, now time.Time) (int, string) {
			if now.Before(epicSwitch.Add(time.Minute)) {
				return 200, feed()
			}
			return 200, feed(feedOffer("New Game", "promotionalOffers", epicSwitch))
		}}
		conn := scheduleDB(t)
		svc := scheduleService(conn, epicAt(u))
		start(t, svc)
		if got, _ := listAll(t, svc); got.Sources[1].NextSwitchAt != nil {
			t.Fatalf("invented a switch time: %+v", got.Sources[1])
		}
		sleepUntil(epicSwitch)
		wantEvery(t, u.between(epicSwitch.Add(-time.Hour), epicSwitch), epicSwitch.Add(-time.Hour+5*time.Second), epicUsualInterval, 12)
		if calls := u.between(epicSwitch.Add(-5*time.Hour), epicSwitch.Add(-time.Hour)); len(calls) != 8 {
			t.Fatalf("%d requests in four quiet hours, want 8", len(calls))
		}
		sleepUntil(epicSwitch.Add(6 * time.Minute))
		if got := stored(t, conn); got != "New Game" {
			t.Fatalf("after the usual hour: %q", got)
		}
	})
}

// A day of readers who find Epic late must not speed up the other sources, nor
// Epic beyond one request a minute.
func TestSourceRateLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		epic := &upstream{answer: func(*http.Request, time.Time) (int, string) { return 200, oldFeed() }}
		luna := &upstream{answer: func(req *http.Request, _ time.Time) (int, string) {
			if req.Method == http.MethodGet {
				return 200, `<input name="csrf-key" value="fixture">`
			}
			return 200, `{"data":{"games":{"items":[]}}}`
		}}
		lunaSource := AmazonLuna(true)
		lunaSource.http.client.Transport = luna
		var itadFetches int
		itadSource := testSource{sourceITAD, func(context.Context) ([]Item, error) { itadFetches++; return nil, errCatalog }}
		svc := scheduleService(scheduleDB(t), epicAt(epic), lunaSource, itadSource)
		begin := time.Now()
		stop := start(t, svc)
		end := begin.Add(24 * time.Hour)
		for time.Now().Before(end.Add(-30 * time.Second)) {
			listAll(t, svc)
			time.Sleep(30 * time.Second)
		}
		stop()
		if itadFetches != 24 {
			t.Errorf("ITAD refreshes = %d, want 24", itadFetches)
		}
		for hour := begin; hour.Before(end); hour = hour.Add(time.Hour) {
			if n := len(luna.between(hour, hour.Add(time.Hour))); n != 2 {
				t.Errorf("Luna requests in the hour from %v = %d, want 2", hour, n)
			}
		}
		calls := epic.between(begin, end)
		for i := 1; i < len(calls); i++ {
			if gap := calls[i].Sub(calls[i-1]); gap < epicMinGap {
				t.Fatalf("Epic asked again after %v at %v", gap, calls[i])
			}
		}
		if waited := epic.between(epicSwitch, epicSwitch.Add(time.Hour)); len(waited) < 50 {
			t.Errorf("readers did not speed up the wait: %d requests", len(waited))
		}
	})
}

func TestConcurrentReadersShareOneRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		u := &upstream{}
		u.answer = func(_ *http.Request, now time.Time) (int, string) {
			if now.Before(epicSwitch) {
				return 200, oldFeed()
			}
			<-release
			return 500, ""
		}
		svc := scheduleService(scheduleDB(t), epicAt(u))
		start(t, svc)
		// The old snapshot is 25 minutes old by then and the next check is due later.
		quiet := time.Date(2000, 1, 1, 0, 25, 0, 0, time.UTC)
		sleepUntil(quiet)
		readers := func() (refreshing int) {
			t.Helper()
			results := make(chan bool, 50)
			for range 50 {
				go func() {
					got, err := svc.List(t.Context(), 1, library.Scope{}, false)
					results <- err == nil && got.Refreshing
				}()
			}
			for range 50 {
				if <-results {
					refreshing++
				}
			}
			synctest.Wait()
			return refreshing
		}
		readers()
		if calls := u.between(quiet, quiet.Add(time.Minute)); len(calls) != 1 {
			t.Fatalf("an old snapshot caused %d requests, want 1", len(calls))
		}
		// Epic hangs from the switch on: every reader is still answered at once.
		late := epicSwitch.Add(10 * time.Second)
		sleepUntil(late)
		if n := readers(); n != 50 || !time.Now().Equal(late) {
			t.Fatalf("%d of 50 readers saw the running refresh, at %v", n, time.Now())
		}
		close(release)
		synctest.Wait()
		// The minimum interval holds right after the failed attempt.
		if n := readers(); n != 0 {
			t.Fatalf("%d readers were promised a refresh inside the minimum interval", n)
		}
		if calls := u.between(epicSwitch, late.Add(time.Second)); len(calls) != 1 {
			t.Fatalf("readers caused %d requests, want 1", len(calls))
		}
	})
}

func TestNextSwitch(t *testing.T) {
	now := epicSwitch.Add(10 * time.Minute)
	at := func(d time.Duration) time.Time { return epicSwitch.Add(d) }
	running := func(from, until time.Duration) Item {
		end := at(until)
		return Item{Published: at(from), Expires: &end}
	}
	for _, tc := range []struct {
		name     string
		previous time.Time
		snap     Snapshot
		want     time.Time
	}{
		{"nothing known", time.Time{}, Snapshot{}, time.Time{}},
		{"announced start", time.Time{}, Snapshot{Items: []Item{running(0, 48*time.Hour)}, Announced: []time.Time{at(24 * time.Hour)}}, at(24 * time.Hour)},
		{"last expiry", time.Time{}, Snapshot{Items: []Item{running(0, 24*time.Hour), running(0, 48*time.Hour)}}, at(48 * time.Hour)},
		{"announced start already passed", time.Time{}, Snapshot{Announced: []time.Time{at(0)}}, at(0)},
		{"a longer offer is not the new one", at(0), Snapshot{Items: []Item{running(-72*time.Hour, 96*time.Hour)}, Announced: []time.Time{at(24 * time.Hour)}}, at(0)},
		{"new offer arrived", at(0), Snapshot{Items: []Item{running(0, 24*time.Hour)}}, at(24 * time.Hour)},
		{"given up after a day", at(-24 * time.Hour), Snapshot{}, time.Time{}},
		{"empty answer keeps the announcement", at(time.Hour), Snapshot{}, at(time.Hour)},
		{"partial answer keeps the announcement", at(time.Hour), Snapshot{Partial: true, Items: []Item{running(0, 24*time.Hour)}}, at(time.Hour)},
		{"complete answer moves the announcement", at(time.Hour), Snapshot{Items: []Item{running(0, 24*time.Hour)}}, at(24 * time.Hour)},
	} {
		if got := nextSwitch(tc.previous, tc.snap, now); !got.Equal(tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPartialEpicAnswer(t *testing.T) {
	conn := dbtest.Open(t)
	now := epicSwitch.Add(time.Hour)
	body := newFeed()
	src := Epic(true)
	src.now = func() time.Time { return now }
	src.http.client.Transport = &upstream{answer: func(*http.Request, time.Time) (int, string) { return 200, body }}
	svc := New(Options{DB: conn, Sources: []Source{src}, Now: src.now})
	visible := func() string {
		t.Helper()
		if err := svc.refreshAll(t.Context()); err != nil {
			t.Fatal(err)
		}
		var titles string
		if err := conn.QueryRow(`SELECT COALESCE(group_concat(title), '') FROM (SELECT title FROM giveaways WHERE missing_since IS NULL ORDER BY title)`).Scan(&titles); err != nil {
			t.Fatal(err)
		}
		return titles
	}
	if got := visible(); got != "New Game" {
		t.Fatalf("first refresh: %q", got)
	}
	extra := feedOffer("Extra Game", "promotionalOffers", epicSwitch)
	// Epic could not resolve New Game this time, or sent it in a new shape.
	body = strings.Replace(feed(extra, "null"), `{"data"`, `{"errors":[{"message":"CatalogOffer/offerMappings: Request failed"}],"data"`, 1)
	if got := visible(); got != "Extra Game,New Game" {
		t.Fatalf("answer with errors: %q", got)
	}
	body = feed(extra, `{"id":"changed","title":7}`)
	if got := visible(); got != "Extra Game,New Game" {
		t.Fatalf("answer with an unreadable offer: %q", got)
	}
	body = feed(extra)
	if got := visible(); got != "Extra Game" {
		t.Fatalf("complete answer: %q", got)
	}
	body = `{"errors":[{"message":"down"}],"data":{"Catalog":{"searchStore":null}}}`
	if err := svc.refreshAll(t.Context()); err == nil {
		t.Fatal("an answer without a catalog was accepted")
	}
}

// refreshAll runs every enabled source once, as Run does at startup.
func (s *Service) refreshAll(ctx context.Context) error {
	var failures []error
	for _, name := range sourceOrder {
		if s.sourceEnabled(name) {
			failures = append(failures, s.refresh(ctx, s.workers[name]))
		}
	}
	return errors.Join(failures...)
}

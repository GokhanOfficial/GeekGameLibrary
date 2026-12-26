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
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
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
	return feedRun(title, title, list, start, start.Add(24*time.Hour))
}

func feedRun(id, title, list string, start, end time.Time) string {
	return fmt.Sprintf(`{"id":%q,"title":%q,"offerType":"OTHERS","status":"ACTIVE","productSlug":"example","price":{"totalPrice":{"discountPrice":0}},
		"promotions":{%q:[{"promotionalOffers":[{"startDate":%q,"endDate":%q,"discountSetting":{"discountType":"PERCENTAGE","discountPercentage":0}}]}]}}`,
		id, title, list, start.Format(time.RFC3339), end.Format(time.RFC3339))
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
		sleepUntil(epicSwitch.Add(time.Hour))
		wantEvery(t, u.between(published.Add(2*time.Minute), epicSwitch.Add(time.Hour)), epicSwitch.Add(19*time.Minute+5*time.Second), epicUsualInterval, 9)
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

// The next game comes 13 minutes late. Whatever the feed says in between, the
// server keeps looking for it every two minutes.
func TestFeedCannotEndTheWait(t *testing.T) {
	published, tomorrow := epicSwitch.Add(13*time.Minute), epicSwitch.Add(24*time.Hour)
	long := feedRun("Long Game", "Long Game", "promotionalOffers", epicSwitch.Add(-48*time.Hour), epicSwitch.Add(28*time.Hour))
	recent := feedRun("Recent Game", "Recent Game", "promotionalOffers", epicSwitch.Add(-30*time.Minute), epicSwitch.Add(28*time.Hour))
	next := feedOffer("Mystery Game 2", "upcomingPromotionalOffers", epicSwitch)
	later := feedOffer("Mystery Game 3", "upcomingPromotionalOffers", tomorrow)
	partial := func(body string) string { return strings.Replace(body, `{"data"`, `{"errors":[{}],"data"`, 1) }
	for _, tc := range []struct {
		name          string
		before, after string // the feed until and from changed
		changed       time.Time
		due           time.Time
	}{
		{"announcement dropped before the switch", feed(long, next), feed(long), epicSwitch.Add(-5 * time.Minute), epicSwitch},
		{"announcement dropped by an empty answer", feed(long, next), feed(), epicSwitch.Add(-5 * time.Minute), epicSwitch},
		{"announcement replaced by a later one", feed(long, next), feed(long, later), epicSwitch.Add(-5 * time.Minute), epicSwitch},
		{"another offer started shortly before", feed(recent, next), partial(feed(recent)), epicSwitch.Add(time.Minute), epicSwitch},
		{"another offer first seen after the switch", feed(long, next), partial(feed(long, recent)), epicSwitch.Add(time.Minute), epicSwitch},
		// Nothing says that a game is due today, so the page must not call it late.
		{"gap that the feed does not explain", feed(feedOffer("Old Game", "promotionalOffers", epicSwitch.Add(-24*time.Hour)), later), feed(later), epicSwitch, tomorrow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				u := &upstream{answer: func(_ *http.Request, now time.Time) (int, string) {
					switch {
					case now.Before(tc.changed):
						return 200, tc.before
					case now.Before(published):
						return 200, tc.after
					}
					return 200, newFeed()
				}}
				conn := scheduleDB(t)
				svc := scheduleService(conn, epicAt(u))
				start(t, svc)
				sleepUntil(published)
				wantEvery(t, u.between(epicSwitch, published), epicSwitch.Add(5*time.Second), epicWaitInterval, 7)
				if got, _ := listAll(t, svc); got.Sources[1].NextSwitchAt == nil || *got.Sources[1].NextSwitchAt != tc.due.Unix() {
					t.Fatalf("next switch: %+v, want %d", got.Sources[1], tc.due.Unix())
				}
				sleepUntil(published.Add(epicWaitInterval))
				if got := stored(t, conn); got != "New Game" {
					t.Fatalf("after the publication: %q", got)
				}
			})
		})
	}
}

// The new game is there on time, or was moved: the page must not call it late.
func TestNothingToWaitFor(t *testing.T) {
	tomorrow := epicSwitch.Add(24 * time.Hour)
	later := feedOffer("Mystery Game 3", "upcomingPromotionalOffers", tomorrow)
	for _, tc := range []struct {
		name  string
		after string
		due   time.Time
	}{
		{"offer still listed as upcoming", feed(
			feedRun("offer-2", "New Game", "promotionalOffers", epicSwitch, tomorrow),
			feedRun("offer-2", "New Game", "upcomingPromotionalOffers", epicSwitch, tomorrow), later), tomorrow},
		{"early offer still listed as upcoming", feed(
			feedRun("offer-2", "New Game", "promotionalOffers", epicSwitch.Add(-time.Hour), tomorrow),
			feedRun("offer-2", "New Game", "upcomingPromotionalOffers", epicSwitch, tomorrow), later), tomorrow},
		{"placeholder still listed as upcoming", feed(
			feedRun("offer-9", "New Game", "promotionalOffers", epicSwitch, tomorrow),
			feedRun("offer-2", "Mystery Game 2", "upcomingPromotionalOffers", epicSwitch, tomorrow), later), tomorrow},
		{"replacement started a little early", feed(
			feedRun("offer-9", "New Game", "promotionalOffers", epicSwitch.Add(-time.Minute), tomorrow), later), tomorrow},
		{"offer postponed", feed(
			feedRun("offer-2", "Mystery Game 2", "upcomingPromotionalOffers", epicSwitch.Add(time.Hour), tomorrow), later), epicSwitch.Add(time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				u := &upstream{answer: func(_ *http.Request, now time.Time) (int, string) {
					if now.Before(epicSwitch) {
						return 200, feed(feedOffer("Old Game", "promotionalOffers", epicSwitch.Add(-24*time.Hour)),
							feedRun("offer-2", "Mystery Game 2", "upcomingPromotionalOffers", epicSwitch, tomorrow))
					}
					return 200, tc.after
				}}
				svc := scheduleService(scheduleDB(t), epicAt(u))
				start(t, svc)
				// Two answers: the second one must not bring the wait back.
				for _, at := range []time.Duration{6 * time.Second, 6 * time.Minute} {
					sleepUntil(epicSwitch.Add(at))
					if got, _ := listAll(t, svc); got.Sources[1].NextSwitchAt == nil || *got.Sources[1].NextSwitchAt != tc.due.Unix() {
						t.Fatalf("next switch %v after the start: %+v, want %d", at, got.Sources[1], tc.due.Unix())
					}
				}
				if len(u.between(epicSwitch, epicSwitch.Add(6*time.Minute))) < 2 {
					t.Fatal("no second answer")
				}
			})
		})
	}
}

// An admin who asks right after a refresh gets another one as soon as the
// minimum interval allows it.
func TestManualRefreshRightAfterAnother(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := &upstream{answer: func(*http.Request, time.Time) (int, string) { return 200, oldFeed() }}
		svc := scheduleService(scheduleDB(t), epicAt(u))
		begin := time.Now()
		start(t, svc)
		sleepUntil(begin.Add(10 * time.Second))
		if !svc.Queue() {
			t.Fatal("the refresh was refused")
		}
		if svc.Queue() {
			t.Fatal("the manual cooldown was ignored")
		}
		if got, _ := listAll(t, svc); !got.Refreshing {
			t.Fatal("the queued refresh is not reported")
		}
		sleepUntil(begin.Add(5 * time.Minute))
		wantEvery(t, u.between(begin, begin.Add(20*time.Minute)), begin, epicMinGap, 2)
		if got, _ := listAll(t, svc); got.Refreshing {
			t.Fatal("still reported as queued")
		}
	})
}

func TestNextSwitch(t *testing.T) {
	now := epicSwitch.Add(10 * time.Minute)
	at := func(d time.Duration) time.Time { return epicSwitch.Add(d) }
	run := func(id string, from, until time.Duration) sqlc.GiveawayRunsRow {
		return sqlc.GiveawayRunsRow{ExternalID: id, PublishedAt: at(from).Unix(), ExpiresAt: unixTime(at(until))}
	}
	pulled := run("x", 0, 24*time.Hour)
	pulled.MissingSince = unixTime(now)
	type runs = []sqlc.GiveawayRunsRow
	type list = []announcement
	for _, tc := range []struct {
		name       string
		remembered announcement
		listed     list
		runs       runs
		want       announcement
	}{
		{name: "nothing known"},
		{"last end", announcement{}, nil, runs{run("x", 0, 48*time.Hour), run("y", 0, 24*time.Hour)}, announcement{"", at(48 * time.Hour)}},
		{"announcement before the last end", announcement{}, list{{"b", at(24 * time.Hour)}}, runs{run("x", 0, 48*time.Hour)}, announcement{"b", at(24 * time.Hour)}},
		{"overdue announcement", announcement{}, list{{"b", at(0)}}, nil, announcement{"b", at(0)}},
		{"given up after a day", announcement{"b", at(-24 * time.Hour)}, nil, nil, announcement{}},
		{"placeholder renamed", announcement{"p", at(time.Hour)}, list{{"b", at(time.Hour)}}, nil, announcement{"b", at(time.Hour)}},
		{"moved to an earlier time", announcement{"b", at(3 * time.Hour)}, list{{"b", at(2 * time.Hour)}}, nil, announcement{"b", at(2 * time.Hour)}},
		{"new offer pulled again", announcement{"b", at(0)}, nil, runs{pulled}, announcement{"b", at(0)}},
		{"same offer given away before", announcement{"b", at(0)}, nil, runs{run("b", -72*time.Hour, -48*time.Hour)}, announcement{"b", at(0)}},
	} {
		if got := nextSwitch(tc.remembered, tc.listed, tc.runs, now); got.offer != tc.want.offer || !got.start.Equal(tc.want.start) {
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
	regular := func(price string) string {
		return strings.Replace(feedOffer("New Game", "promotionalOffers", epicSwitch), `"discountPrice":0`, `"discountPrice":`+price, 1)
	}
	noPromotion := `{"id":"New Game","title":"New Game","price":{"totalPrice":{"discountPrice":0}},"promotions":{"promotionalOffers":[]}}`
	for _, tc := range []struct{ name, body, want string }{
		{"null entry", feed("null", extra), "Extra Game,New Game"},
		{"entry without a price", feed(regular("null"), extra), "Extra Game,New Game"},
		{"entry without promotion data", feed("null", `{"id":"New Game","title":"New Game","price":{"totalPrice":{"discountPrice":0}},"promotions":null}`), "Extra Game,New Game"},
		{"regular price in a partial answer", feed("null", regular("1999"), extra), "Extra Game"},
		{"complete answer again", newFeed(), "New Game"},
		{"ended promotion in a partial answer", feed("null", noPromotion, extra), "Extra Game"},
		{"complete answer with another offer", newFeed(), "New Game"},
		{"regular price and no other offer", feed("null", regular("1999")), ""},
		{"the offer is back", newFeed(), "New Game"},
		{"complete answer without it", feed(extra), "Extra Game"},
	} {
		body = tc.body
		if got := visible(); got != tc.want {
			t.Fatalf("%s: %q, want %q", tc.name, got, tc.want)
		}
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

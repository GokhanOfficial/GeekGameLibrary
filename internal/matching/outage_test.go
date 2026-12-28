// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/igdb"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/steamgriddb"
)

var errUpstream = errors.New("status 500")

// flakySGDB fails for the listed titles, or for everything while down.
type flakySGDB struct {
	fakeSGDB
	bad       []string
	badSteam  bool
	down      bool
	requested []string
}

func (f *flakySGDB) BannersBySteamIDs(ctx context.Context, ids []string) (steamgriddb.SteamBannerResult, error) {
	if f.down || f.badSteam {
		f.steamCalls++
		return steamgriddb.SteamBannerResult{}, errUpstream
	}
	return f.fakeSGDB.BannersBySteamIDs(ctx, ids)
}

func (f *flakySGDB) BannerByTitle(ctx context.Context, title string, normalize func(string) string) (string, error) {
	f.requested = append(f.requested, title)
	if f.down || slices.Contains(f.bad, title) {
		return "", errUpstream
	}
	return f.fakeSGDB.BannerByTitle(ctx, title, normalize)
}

func bannerHarness(t *testing.T, games int) (*harness, *flakySGDB) {
	t.Helper()
	h := newHarness(t)
	h.fake.disabled = true
	sg := &flakySGDB{fakeSGDB: fakeSGDB{configured: true, byTitle: map[string]string{}}}
	h.svc.sgdb = sg
	for i := range games {
		title := fmt.Sprintf("Game %02d", i)
		h.gog(fmt.Sprint(i+1), title)
		sg.byTitle[title] = "https://cdn2.steamgriddb.com/grid/" + fmt.Sprint(i) + ".png"
	}
	if _, err := h.svc.MatchUnmatched(t.Context()); err != nil {
		t.Fatal(err)
	}
	return h, sg
}

func (h *harness) banners() int {
	return h.count(`SELECT COUNT(*) FROM games WHERE hero_source = 'steamgriddb'`)
}

func TestOneFailingTitleDoesNotHoldBackOtherBanners(t *testing.T) {
	h, sg := bannerHarness(t, 12)
	sg.bad = []string{"Game 00", "Game 05"}
	if n, err := h.svc.RefreshBanners(t.Context()); n != 10 || err != nil {
		t.Fatalf("RefreshBanners = %d, %v; want 10, nil", n, err)
	}
	if got := h.banners(); got != 10 {
		t.Fatalf("%d banners stored, want 10", got)
	}

	// The failed ones wait, then get their banner once the title works again.
	sg.requested, sg.bad = nil, nil
	if n, err := h.svc.RefreshBanners(t.Context()); n != 0 || err != nil || len(sg.requested) != 0 {
		t.Fatalf("retried at once: %d, %v, %v", n, err, sg.requested)
	}
	h.now = h.now.Add(bannerRetry + time.Minute)
	if n, err := h.svc.RefreshBanners(t.Context()); n != 2 || err != nil || len(sg.requested) != 2 {
		t.Fatalf("after the wait: %d, %v, %v", n, err, sg.requested)
	}
}

func TestBannerOutageStopsEarlyAndResumes(t *testing.T) {
	h, sg := bannerHarness(t, 20)
	sg.down = true
	if n, err := h.svc.RefreshBanners(t.Context()); n != 0 || !errors.Is(err, errUpstream) {
		t.Fatalf("RefreshBanners = %d, %v; want the outage reported", n, err)
	}
	if len(sg.requested) != maxBannerFailures {
		t.Fatalf("%d requests during an outage, want %d", len(sg.requested), maxBannerFailures)
	}
	// Titles that fail in a row cannot block the queue: the next pass starts behind them.
	sg.down, sg.bad, sg.requested = false, sg.requested, nil
	if n, err := h.svc.RefreshBanners(t.Context()); n != 20-maxBannerFailures || err != nil {
		t.Fatalf("after the outage: %d, %v", n, err)
	}
}

func TestSteamBannerFailureFallsBackToTitles(t *testing.T) {
	h, sg := bannerHarness(t, 0)
	h.steam("400", "Portal")
	h.steam("500", "Known by id only")
	sg.byTitle["Portal"] = "https://cdn2.steamgriddb.com/grid/portal.png"
	sg.bySteam = map[string]string{"500": "https://cdn2.steamgriddb.com/grid/500.png"}
	sg.badSteam = true
	if _, err := h.svc.MatchUnmatched(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, err := h.svc.RefreshBanners(t.Context()); n != 1 || err != nil {
		t.Fatalf("RefreshBanners = %d, %v; want 1, nil", n, err)
	}
	// The other game was not answered, so it is asked for again soon.
	sg.badSteam = false
	h.now = h.now.Add(bannerRetry + time.Minute)
	if n, err := h.svc.RefreshBanners(t.Context()); n != 1 || err != nil {
		t.Fatalf("after the wait: %d, %v; want 1, nil", n, err)
	}
}

// noTimes is IGDB with only its completion-time endpoint failing.
type noTimes struct {
	*fakeIGDB
	calls int
}

func (f *noTimes) TimeToBeats(context.Context, []int64) (map[int64]igdb.TimeToBeat, error) {
	f.calls++
	return nil, errUpstream
}

func TestCompletionTimeOutageKeepsMetadataAndBanners(t *testing.T) {
	h := newHarness(t)
	h.svc.batch = 2
	ig := &noTimes{fakeIGDB: h.fake}
	h.svc.igdb = ig
	sg := &fakeSGDB{configured: true, bySteam: map[string]string{}}
	h.svc.sgdb = sg
	for i := range 5 {
		id := fmt.Sprint(100 + i)
		h.steam(id, "Game "+id)
		h.fake.ids[steamRef(id)] = int64(i + 1)
		h.fake.games[int64(i+1)] = igdb.Game{ID: int64(i + 1), Name: "Game " + id, CoverImageID: "co1", Summary: "About it"}
		sg.bySteam[id] = "https://cdn2.steamgriddb.com/grid/" + id + ".png"
	}
	if err := h.svc.Pass(t.Context()); !errors.Is(err, errUpstream) {
		t.Fatalf("Pass = %v, want the outage reported", err)
	}
	if n := h.count(`SELECT COUNT(*) FROM games WHERE summary = 'About it' AND cover_url IS NOT NULL`); n != 5 {
		t.Errorf("%d of 5 games have metadata", n)
	}
	if n := h.banners(); n != 5 {
		t.Errorf("%d of 5 games have a banner", n)
	}
	if n := h.count(`SELECT COUNT(*) FROM games WHERE ttb_checked_at IS NOT NULL`); n != 0 {
		t.Errorf("%d games count as checked without an answer", n)
	}
	if ig.calls != 1 {
		t.Errorf("%d completion-time requests in one pass, want 1", ig.calls)
	}

	// Only the times are left for the next pass.
	h.fake.gameReqs = nil
	h.svc.igdb = h.fake
	if err := h.svc.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := h.count(`SELECT COUNT(*) FROM games WHERE ttb_checked_at IS NULL`); n != 0 || len(h.fake.gameReqs) != 0 {
		t.Errorf("%d games still unchecked, %d metadata requests repeated", n, len(h.fake.gameReqs))
	}
}

func TestIGDBOutageDoesNotStopBanners(t *testing.T) {
	h, sg := bannerHarness(t, 3)
	h.fake.disabled = false
	h.fake.failLookup = func(int) error { return errUpstream }
	h.fake.failTitles = errUpstream
	sg.requested = nil
	if err := h.svc.Pass(t.Context()); !errors.Is(err, errUpstream) {
		t.Fatalf("Pass = %v, want the IGDB outage reported", err)
	}
	if n := h.banners(); n != 3 {
		t.Errorf("%d of 3 games have a banner", n)
	}
}

// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEpicPromotions(t *testing.T) {
	at := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	const active = `"promotionalOffers":[{"promotionalOffers":[{"startDate":"2026-01-01T00:00:00Z","endDate":"2026-01-03T00:00:00Z","discountSetting":{"discountType":"PERCENTAGE","discountPercentage":0}}]}]`
	offer := func(title, kind, promo string, original, final int) string {
		return fmt.Sprintf(`{"id":%q,"title":%q,"offerType":%q,"productSlug":"example-game","namespace":"sandbox","items":[{"id":"catalog-item","namespace":"item-space"}],"price":{"totalPrice":{"originalPrice":%d,"discountPrice":%d}},"promotions":{%s}}`, title, title, kind, original, final, promo)
	}
	fixture := strings.Join([]string{
		offer("Example Game", "BASE_GAME", active, 1000, 0),
		offer("Up Next", "BASE_GAME", strings.Replace(active, "promotionalOffers", "upcomingPromotionalOffers", 1), 1000, 0),
		offer("Future", "BASE_GAME", strings.Replace(active, "2026-01-01T00:00:00Z", "2026-01-02T12:00:00Z", 1), 1000, 0),
		offer("Always Free", "BASE_GAME", "", 0, 0),
		offer("Paid", "BASE_GAME", active, 1000, 1),
		offer("Partial Promo", "BASE_GAME", strings.Replace(active, `"discountPercentage":0`, `"discountPercentage":25`, 1), 1000, 0),
		offer("Example Demo", "DEMO", active, 1000, 0),
		offer("Mystery Game", "OTHERS", active, 1000, 0),
	}, ",")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"data":{"Catalog":{"searchStore":{"elements":[%s]}}}}`, fixture)
	}))
	defer server.Close()
	src := Epic(true)
	src.endpoint, src.http.client, src.now = server.URL, server.Client(), func() time.Time { return at }
	items, err := src.Fetch(t.Context())
	if err != nil || len(items) != 1 || items[0].Title != "Example Game" || items[0].Games[0].IDs["epic"][0] != "item-space:catalog-item" {
		t.Fatalf("unexpected Epic items: %+v, %v", items, err)
	}
}

func TestEpicHolidayMysteryAndSlugs(t *testing.T) {
	now := time.Date(2026, 12, 18, 17, 0, 0, 0, time.UTC)
	promoStart := now.Add(-1 * time.Hour)
	promoEnd := now.Add(7 * 24 * time.Hour)
	activePromo := fmt.Sprintf(
		`"promotionalOffers":[{"promotionalOffers":[{"startDate":%q,"endDate":%q,"discountSetting":{"discountType":"PERCENTAGE","discountPercentage":0}}]}]`,
		promoStart.Format(time.RFC3339),
		promoEnd.Format(time.RFC3339),
	)

	fixture := strings.Join([]string{
		// Revealed holiday mystery offer: OTHERS, originalPrice 0, discountPrice 0, active 0% promo,
		// valid double-hyphen productSlug, placeholder holidaysale-mysterygame urlSlug, empty mappings.
		fmt.Sprintf(`{
			"id":"holiday-revealed-1",
			"title":"Some Game Deluxe Edition",
			"offerType":"OTHERS",
			"status":"ACTIVE",
			"productSlug":"some-game--deluxe-edition",
			"urlSlug":"holidaysale-mysterygame1-2026",
			"namespace":"example-ns-1",
			"categories":[{"path":"freegames/vaulted"},{"path":"freegames"},{"path":"games"},{"path":"applications"}],
			"items":[{"id":"item-1","namespace":"example-ns-1"}],
			"catalogNs":{"mappings":[]},
			"offerMappings":[],
			"price":{"totalPrice":{"originalPrice":0,"discountPrice":0}},
			"promotions":{%s}
		}`, activePromo),
		// Unrevealed mystery placeholder: no promotionalOffers, empty productSlug.
		`{
			"id":"holiday-placeholder-2",
			"title":"Mystery Game 2 - Holiday Sale 2026",
			"offerType":"OTHERS",
			"status":"ACTIVE",
			"productSlug":"",
			"urlSlug":"holidaysale-mysterygame2-2026",
			"namespace":"example-ns-2",
			"categories":[{"path":"freegames/vaulted"},{"path":"freegames"}],
			"catalogNs":{"mappings":[]},
			"offerMappings":[],
			"price":{"totalPrice":{"originalPrice":0,"discountPrice":0}},
			"promotions":{"promotionalOffers":[]}
		}`,
		// Active promo whose only slug is a holidaysale-mysterygame placeholder (case-insensitive) must be skipped.
		fmt.Sprintf(`{
			"id":"holiday-bad-slug-only",
			"title":"Vault Title Without Real Slug",
			"offerType":"OTHERS",
			"status":"ACTIVE",
			"productSlug":"",
			"urlSlug":"HolidaySale-MysteryGame3-2026",
			"namespace":"example-ns-3",
			"categories":[{"path":"freegames"}],
			"catalogNs":{"mappings":[]},
			"offerMappings":[],
			"price":{"totalPrice":{"originalPrice":0,"discountPrice":0}},
			"promotions":{%s}
		}`, activePromo),
		// Permanently free-to-play game: originalPrice 0, discountPrice 0, no active 0% promotion.
		`{
			"id":"f2p-game",
			"title":"Permanent Free Arena",
			"offerType":"BASE_GAME",
			"status":"ACTIVE",
			"productSlug":"permanent-free-arena",
			"urlSlug":"permanent-free-arena",
			"namespace":"example-ns-4",
			"categories":[{"path":"games"}],
			"price":{"totalPrice":{"originalPrice":0,"discountPrice":0}},
			"promotions":{"promotionalOffers":[]}
		}`,
		// Normal paid game with an active 0% promotion (mappings preferred over productSlug/urlSlug).
		fmt.Sprintf(`{
			"id":"paid-promo-1",
			"title":"Normal Paid Adventure",
			"offerType":"BASE_GAME",
			"status":"ACTIVE",
			"productSlug":"fallback-slug",
			"urlSlug":"url-fallback-slug",
			"namespace":"example-ns-5",
			"categories":[{"path":"games"}],
			"items":[{"id":"item-5","namespace":"example-ns-5"}],
			"catalogNs":{"mappings":[{"pageSlug":"normal-paid-adventure"}]},
			"price":{"totalPrice":{"originalPrice":1999,"discountPrice":0}},
			"promotions":{%s}
		}`, activePromo),
	}, ",")

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"data":{"Catalog":{"searchStore":{"elements":[%s]}}}}`, fixture)
	}))
	defer server.Close()

	src := Epic(true)
	src.endpoint, src.http.client, src.now = server.URL, server.Client(), func() time.Time { return now }
	items, err := src.Fetch(t.Context())
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d items, want 2: %+v", len(items), items)
	}

	got0 := items[0]
	wantHolidayURL := "https://store.epicgames.com/en-US/p/some-game--deluxe-edition"
	if got0.Title != "Some Game Deluxe Edition" || got0.URL != wantHolidayURL || got0.DetailsURL != wantHolidayURL {
		t.Fatalf("holiday item mismatch: %+v", got0)
	}
	if got0.Expires == nil || !got0.Expires.Equal(promoEnd) {
		t.Fatalf("holiday item Expires = %v, want %v", got0.Expires, promoEnd)
	}

	got1 := items[1]
	wantPaidURL := "https://store.epicgames.com/en-US/p/normal-paid-adventure"
	if got1.Title != "Normal Paid Adventure" || got1.URL != wantPaidURL {
		t.Fatalf("paid promo item mismatch: %+v", got1)
	}
	if got1.Expires == nil || !got1.Expires.Equal(promoEnd) {
		t.Fatalf("paid promo item Expires = %v, want %v", got1.Expires, promoEnd)
	}
}

func TestEpicClaimURLTrimsHomeSuffix(t *testing.T) {
	const want = "https://store.epicgames.com/en-US/p/example-game"
	for name, o := range map[string]epicOffer{
		"product slug": {ProductSlug: "example-game/home", URLSlug: "mystery-game-3"},
		"whitespace":   {ProductSlug: " example-game/home ", URLSlug: "mystery-game-3"},
		"plain":        {ProductSlug: "example-game", URLSlug: "mystery-game-3"},
	} {
		if got := o.claimURL(); got != want {
			t.Errorf("%s: claimURL() = %q, want %q", name, got, want)
		}
	}
	for _, slug := range []string{"mystery-game-3/home", "example/other", "/home"} {
		if got := (epicOffer{ProductSlug: slug}).claimURL(); got != "" {
			t.Errorf("claimURL(%q) = %q, want none", slug, got)
		}
	}
}

func TestEpicDropsSharedMysteryPlaceholderItemID(t *testing.T) {
	now := time.Date(2026, 12, 18, 17, 0, 0, 0, time.UTC)
	activePromo := fmt.Sprintf(
		`"promotionalOffers":[{"promotionalOffers":[{"startDate":%q,"endDate":%q,"discountSetting":{"discountType":"PERCENTAGE","discountPercentage":0}}]}]`,
		now.Add(-time.Hour).Format(time.RFC3339),
		now.Add(24*time.Hour).Format(time.RFC3339),
	)
	fixture := strings.Join([]string{
		fmt.Sprintf(`{
			"id":"holiday-revealed-1",
			"title":"Example Pirates Deluxe Edition",
			"offerType":"OTHERS",
			"status":"ACTIVE",
			"productSlug":"example-pirates--deluxe-edition",
			"urlSlug":"holidaysale-mysterygame1-2026",
			"namespace":"vault-ns",
			"categories":[{"path":"freegames/vaulted"},{"path":"freegames"},{"path":"games"}],
			"items":[{"id":"vault-placeholder","namespace":"vault-ns"}],
			"price":{"totalPrice":{"originalPrice":0,"discountPrice":0}},
			"promotions":{%s}
		}`, activePromo),
		`{
			"id":"holiday-placeholder-2",
			"title":"Mystery Game 2 - Holiday Sale 2026",
			"offerType":"OTHERS",
			"status":"ACTIVE",
			"productSlug":"",
			"urlSlug":"holidaysale-mysterygame2-2026",
			"namespace":"vault-ns",
			"categories":[{"path":"freegames/vaulted"},{"path":"freegames"}],
			"items":[{"id":"vault-placeholder","namespace":"vault-ns"}],
			"price":{"totalPrice":{"originalPrice":0,"discountPrice":0}},
			"promotions":{"promotionalOffers":[]}
		}`,
		fmt.Sprintf(`{
			"id":"normal-offer",
			"title":"Regular Free Game",
			"offerType":"BASE_GAME",
			"status":"ACTIVE",
			"productSlug":"regular-free-game",
			"namespace":"regular-ns",
			"categories":[{"path":"games"}],
			"items":[{"id":"regular-item","namespace":"regular-ns"}],
			"price":{"totalPrice":{"originalPrice":1999,"discountPrice":0}},
			"promotions":{%s}
		}`, activePromo),
	}, ",")

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"data":{"Catalog":{"searchStore":{"elements":[%s]}}}}`, fixture)
	}))
	defer server.Close()

	src := Epic(true)
	src.endpoint, src.http.client, src.now = server.URL, server.Client(), func() time.Time { return now }
	items, err := src.Fetch(t.Context())
	if err != nil || len(items) != 2 {
		t.Fatalf("Fetch() = %+v, %v", items, err)
	}
	if len(items[0].Games[0].IDs[sourceEpic]) != 0 {
		t.Fatalf("shared mystery placeholder ID was kept: %+v", items[0].Games[0].IDs)
	}
	if ids := items[1].Games[0].IDs[sourceEpic]; len(ids) != 1 || ids[0] != "regular-ns:regular-item" {
		t.Fatalf("regular offer IDs = %+v", ids)
	}
}

func TestEpicItemID(t *testing.T) {
	for _, tc := range []struct{ offer, namespace, item, want string }{
		{"sandbox", "item-space", "item", "item-space:item"},
		{"sandbox", "", "item", "sandbox:item"},
		{"sandbox", "item-space", "", ""},
		{"sandbox", "bad:space", "item", ""},
		{"", "", "item", ""},
	} {
		if got := epicItemID(tc.offer, tc.namespace, tc.item); got != tc.want {
			t.Errorf("epicItemID(%q, %q, %q) = %q, want %q", tc.offer, tc.namespace, tc.item, got, tc.want)
		}
	}
}

func TestLunaAnonymousSessionRetry(t *testing.T) {
	for _, reject := range []string{"401", "403", "csrf"} {
		t.Run(reject, func(t *testing.T) {
			var boot, calls atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("prime-gaming-language") != "en-US" {
					t.Error("missing fixed language")
				}
				switch r.URL.Path {
				case "/claims/home":
					n := boot.Add(1)
					http.SetCookie(w, &http.Cookie{Name: "session-id", Value: fmt.Sprint(n), Path: "/", Secure: true})
					_, _ = fmt.Fprintf(w, "<input value='%d' type='hidden' name='csrf-key'>", n)
				case "/graphql":
					n := calls.Add(1)
					var operation struct{ OperationName, Query string }
					cookie, cookieErr := r.Cookie("session-id")
					if err := json.NewDecoder(r.Body).Decode(&operation); err != nil ||
						operation.OperationName != "OffersContext_Offers_And_Items" || !strings.Contains(operation.Query, "FREE_GAMES") ||
						cookieErr != nil || cookie.Value != fmt.Sprint(n) || r.Header.Get("csrf-token") != fmt.Sprint(n) {
						t.Error("missing anonymous session or query")
					}
					if n == 1 {
						switch reject {
						case "401":
							w.WriteHeader(401)
						case "403":
							w.WriteHeader(403)
						default:
							_, _ = fmt.Fprint(w, `{"errors":[{"message":"Invalid CSRF token"}]}`)
						}
						return
					}
					_, _ = fmt.Fprint(w, `{"data":{"games":{"items":[
						{"id":"example-item","isFGWP":true,"assets":{"title":"Example Game","externalClaimLink":"https://gaming.amazon.com/example-epic/dp/item","cardMedia":{"defaultMedia":{"src1x":"https://m.media-amazon.com/example.jpg","type":"IMAGE"}}},"offers":[{"id":"example-offer","startTime":"2026-01-01T00:00:00Z","endTime":"2026-01-03T00:00:00Z"}]},
						{"id":"expired","isFGWP":true,"assets":{"title":"Expired","externalClaimLink":"https://gaming.amazon.com/example-gog/dp/item"},"offers":[{"startTime":"2025-01-01T00:00:00Z","endTime":"2026-01-01T00:00:00Z"}]},
						{"id":"not-prime","isFGWP":false,"assets":{"title":"Other","externalClaimLink":"https://gaming.amazon.com/example-aga/dp/item"},"offers":[{"startTime":"2026-01-01T00:00:00Z","endTime":"2026-01-03T00:00:00Z"}]}
					]}}}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			src := AmazonLuna(true)
			src.endpoint, src.http.client.Transport = server.URL+"/claims/home", server.Client().Transport
			src.now = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }
			items, err := src.Fetch(t.Context())
			if err != nil || boot.Load() != 2 || calls.Load() != 2 || len(items) != 1 ||
				items[0].RedeemStore != "epic" || items[0].Requires != "prime" || items[0].Games[0].Banner == "" {
				t.Fatalf("items=%+v boot=%d calls=%d err=%v", items, boot.Load(), calls.Load(), err)
			}
		})
	}
}

func TestLunaRedirectRestriction(t *testing.T) {
	for _, target := range []string{"https://example.com/", "http://luna.amazon.nl/", "https://luna.amazon.co.uk.example.com/", "https://luna.amazon.nl:8443/", "https://user@luna.amazon.nl/"} {
		check := AmazonLuna(true).http.client.CheckRedirect
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		first, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://luna.amazon.com/claims/home", nil)
		if check(req, []*http.Request{first}) == nil {
			t.Errorf("allowed redirect to %s", target)
		}
	}
}

func TestLunaStore(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"/example-epic/dp/id", "epic"},
		{"/claims/example-gog/dp/id", "gog"},
		{"/example-aga/dp/id", "amazon"},
		{"/example-other/dp/id", ""},
		{"/example/dp/id-epic", ""},
	} {
		if got := lunaStore(&url.URL{Path: tc.path}); got != tc.want {
			t.Errorf("lunaStore(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

type testSource struct {
	id    string
	fetch func(context.Context) ([]Item, error)
}

func (s testSource) Name() string                              { return s.id }
func (s testSource) Enabled() bool                             { return true }
func (s testSource) Fetch(ctx context.Context) ([]Item, error) { return s.fetch(ctx) }

func TestCatalogHonorsRetryAfter(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Retry-After", "3600")
		http.Error(w, "untrusted upstream body", http.StatusTooManyRequests)
	}))
	defer server.Close()
	src := Epic(true)
	src.endpoint, src.http.client.Transport = server.URL, server.Client().Transport
	for range 2 {
		_, err := src.Fetch(t.Context())
		if !errors.Is(err, errLimited) || strings.Contains(err.Error(), "untrusted") {
			t.Fatalf("fetch = %v", err)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("requests during cooldown = %d", requests.Load())
	}
}

func TestLunaRejectsForeignBootstrapRedirect(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		hits.Add(1)
	}))
	defer target.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer server.Close()
	src := AmazonLuna(true)
	src.endpoint, src.http.client.Transport = server.URL, server.Client().Transport
	if _, err := src.Fetch(t.Context()); !errors.Is(err, errCatalog) || hits.Load() != 0 {
		t.Fatalf("fetch = %v, redirected %d times", err, hits.Load())
	}
}

func TestConcurrentLunaSessions(t *testing.T) {
	var n atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/graphql" {
			id := fmt.Sprint(n.Add(1))
			http.SetCookie(w, &http.Cookie{Name: "session-id", Value: id, Path: "/", Secure: true})
			_, _ = fmt.Fprintf(w, "<input value='%s' type='hidden' name='csrf-key'>", id)
			return
		}
		cookie, err := r.Cookie("session-id")
		if err != nil || cookie.Value != r.Header.Get("csrf-token") {
			t.Error("session mismatch")
		}
		_, _ = fmt.Fprint(w, `{"data":{"games":{"items":[]}}}`)
	}))
	defer server.Close()
	src := AmazonLuna(true)
	src.endpoint, src.http.client.Transport = server.URL+"/claims/home", server.Client().Transport
	done := make(chan error, 4)
	for range 4 {
		go func() { _, err := src.catalog(t.Context()); done <- err }()
	}
	for range 4 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

func TestRetryTimeIsCapped(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for raw, want := range map[string]time.Duration{
		"60": time.Minute, "86400": 15 * time.Minute, "18446744073709551615": 15 * time.Minute,
		now.Add(2 * time.Minute).Format(http.TimeFormat): 2 * time.Minute,
		now.AddDate(50, 0, 0).Format(http.TimeFormat):    15 * time.Minute,
		"": 5 * time.Second,
	} {
		if got := retryTime(raw, now).Sub(now); got != want {
			t.Errorf("retryTime(%q) = now+%s, want now+%s", raw, got, want)
		}
	}
}

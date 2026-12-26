// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/publicsuffix"
)

const lunaHome = "https://luna.amazon.com/claims/home"

var lunaHosts = []string{
	"gaming.amazon.com", "luna.amazon.com", "luna.amazon.ca", "luna.amazon.de", "luna.amazon.es",
	"luna.amazon.fr", "luna.amazon.it", "luna.amazon.co.uk", "luna.amazon.nl", "luna.amazon.pl",
	"luna.amazon.se", "luna.amazon.com.be", "luna.amazon.com.br",
}

type lunaSource struct {
	enabled  bool
	endpoint string
	http     catalogClient
	now      func() time.Time
}

func AmazonLuna(enabled bool) *lunaSource {
	client := &http.Client{Timeout: catalogTimeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		// GraphQL sends the CSRF token for a single origin. Only the bootstrap
		// GET may follow a redirect, and only to known Amazon hosts.
		if len(via) >= 5 || via[0].Method != http.MethodGet || !allowedURL(req.URL.String(), lunaHosts...) {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	return &lunaSource{enabled: enabled, endpoint: lunaHome, http: catalogClient{client: client}, now: time.Now}
}

func (s *lunaSource) Name() string  { return sourceLuna }
func (s *lunaSource) Enabled() bool { return s.enabled }

const lunaQuery = `{
  "operationName": "OffersContext_Offers_And_Items",
  "variables": {},
  "query": "query OffersContext_Offers_And_Items($dateOverride: Time) { games: items(collectionType: FREE_GAMES, dateOverride: $dateOverride) { items { id isFGWP assets { title externalClaimLink platforms cardMedia { defaultMedia { src1x src2x type } } } offers { id startTime endTime } } } }"
}`

type lunaEntry struct {
	ID     string
	IsFGWP bool
	Assets struct {
		Title, ExternalClaimLink string
		CardMedia                struct {
			DefaultMedia struct{ Src1x, Src2x, Type string }
		}
	}
	Offers []struct {
		ID                 string
		StartTime, EndTime time.Time
	}
}

func (s *lunaSource) Fetch(ctx context.Context) (Snapshot, error) {
	for attempt := range 2 {
		entries, err := s.catalog(ctx)
		if errors.Is(err, errSession) && attempt == 0 {
			continue
		}
		if err != nil {
			return Snapshot{}, err
		}
		now := s.now()
		var items []Item
		for _, entry := range entries {
			if item, ok := entry.activeItem(now); ok {
				items = append(items, item)
			}
		}
		return Snapshot{Items: items}, nil
	}
	return Snapshot{}, errSession
}

func (s *lunaSource) catalog(ctx context.Context) ([]lunaEntry, error) {
	// Each bootstrap starts a fresh, memory-only anonymous session.
	jar, err := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	if err != nil {
		return nil, errCatalog
	}
	client := *s.http.client
	client.Jar = jar
	req, err := lunaRequest(ctx, http.MethodGet, s.endpoint, "")
	if err != nil {
		return nil, err
	}
	body, origin, err := s.http.requestWith(&client, req)
	if err != nil {
		return nil, err
	}
	token := lunaCSRF(body)
	if token == "" {
		return nil, errCatalog
	}
	// The response origin is either the bootstrap endpoint or an allowed
	// regional redirect. Drop the bootstrap path and query.
	endpoint := (&url.URL{Scheme: origin.Scheme, Host: origin.Host, Path: "/graphql"}).String()
	req, err = lunaRequest(ctx, http.MethodPost, endpoint, lunaQuery)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("csrf-token", token)
	body, _, err = s.http.requestWith(&client, req)
	if err != nil {
		return nil, err
	}
	var reply struct {
		Data struct {
			Games struct{ Items []lunaEntry }
		}
		Errors []struct {
			Message, ErrorType string
			Extensions         struct{ Code string }
		}
	}
	if json.Unmarshal(body, &reply) != nil {
		return nil, errCatalog
	}
	for _, issue := range reply.Errors {
		if strings.Contains(strings.ToLower(issue.Message+" "+issue.ErrorType+" "+issue.Extensions.Code), "csrf") {
			return nil, errSession
		}
	}
	if len(reply.Errors) > 0 || reply.Data.Games.Items == nil {
		return nil, errCatalog
	}
	return reply.Data.Games.Items, nil
}

func lunaRequest(ctx context.Context, method, endpoint, body string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, strings.NewReader(body))
	if err != nil {
		return nil, errCatalog
	}
	req.Header.Set("User-Agent", "GeekGameLibrary/1.0")
	req.Header.Set("Accept-Language", "en-US")
	req.Header.Set("prime-gaming-language", "en-US")
	return req, nil
}

func lunaCSRF(body []byte) string {
	tokens := html.NewTokenizer(bytes.NewReader(body))
	for kind := tokens.Next(); kind != html.ErrorToken; kind = tokens.Next() {
		if kind != html.StartTagToken && kind != html.SelfClosingTagToken {
			continue
		}
		tag := tokens.Token()
		if tag.Data != "input" {
			continue
		}
		var name, value string
		for _, attr := range tag.Attr {
			switch attr.Key {
			case "name":
				name = attr.Val
			case "value":
				value = attr.Val
			}
		}
		if name == "csrf-key" && len(value) <= 1024 && !strings.ContainsAny(value, "\r\n") {
			return value
		}
	}
	return ""
}

func (e lunaEntry) activeItem(now time.Time) (Item, bool) {
	claim := e.Assets.ExternalClaimLink
	if !e.IsFGWP || !allowedURL(claim, lunaHosts...) {
		return Item{}, false
	}
	var start, end time.Time
	for _, offer := range e.Offers {
		if activeWindow(now, offer.StartTime, offer.EndTime) && offer.EndTime.After(end) {
			start, end = offer.StartTime, offer.EndTime
		}
	}
	if end.IsZero() {
		return Item{}, false
	}
	game := ItemGame{Title: e.Assets.Title, Type: gameType()}
	media := e.Assets.CardMedia.DefaultMedia
	if media.Type == "IMAGE" {
		for _, raw := range []string{media.Src2x, media.Src1x} {
			if allowedURL(raw, "m.media-amazon.com") {
				game.Banner = raw
				break
			}
		}
	}
	return Item{ExternalID: e.ID, Title: game.Title, URL: claim, DetailsURL: claim,
		ShopName: "Prime Gaming", ShopStore: "amazon", RedeemStore: lunaStore(httpsURL(claim)), Requires: "prime",
		Published: start, Expires: &end, Games: []ItemGame{game}}, true
}

func lunaStore(u *url.URL) string {
	path := strings.TrimPrefix(u.Path, "/")
	path = strings.TrimPrefix(path, "claims/")
	slug, suffix, _ := strings.Cut(path, "/")
	if !strings.HasPrefix(suffix, "dp/") {
		return ""
	}
	switch {
	case strings.HasSuffix(slug, "-epic"):
		return "epic"
	case strings.HasSuffix(slug, "-gog"):
		return "gog"
	case strings.HasSuffix(slug, "-aga"):
		return "amazon"
	default:
		return ""
	}
}

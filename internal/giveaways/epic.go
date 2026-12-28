// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

const epicCatalogURL = "https://store-site-backend-static.ak.epicgames.com/freeGamesPromotions?locale=en-US&country=US&allowCountries=US"

type epicSource struct {
	enabled  bool
	endpoint string
	http     catalogClient
	now      func() time.Time
}

func Epic(enabled bool) *epicSource {
	client := &http.Client{Timeout: catalogTimeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return &epicSource{enabled: enabled, endpoint: epicCatalogURL, http: catalogClient{client: client}, now: time.Now}
}

func (s *epicSource) Name() string  { return sourceEpic }
func (s *epicSource) Enabled() bool { return s.enabled }

type epicOffer struct {
	ID, Title, Namespace, OfferType, ProductSlug, URLSlug, Status string
	Categories                                                    []struct{ Path string }
	Items                                                         []struct{ ID, Namespace string }
	CatalogNS                                                     struct{ Mappings []struct{ PageSlug string } }
	OfferMappings                                                 []struct{ PageSlug string }
	KeyImages                                                     []struct{ Type, URL string }
	Price                                                         struct {
		TotalPrice struct {
			DiscountPrice *int64
		}
	}
	Promotions struct {
		PromotionalOffers []struct{ PromotionalOffers []epicPromotion }
	}
}

type epicPromotion struct {
	StartDate, EndDate time.Time
	DiscountSetting    struct {
		DiscountType       string
		DiscountPercentage *int
	}
}

func (s *epicSource) Fetch(ctx context.Context) ([]Item, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.endpoint, nil)
	if err != nil {
		return nil, errCatalog
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "GeekGameLibrary/1.0")
	body, _, err := s.http.request(req)
	if err != nil {
		return nil, err
	}
	var reply struct {
		Data struct {
			Catalog struct {
				SearchStore struct{ Elements []epicOffer }
			}
		}
		Errors []json.RawMessage
	}
	if json.Unmarshal(body, &reply) != nil || len(reply.Errors) > 0 || reply.Data.Catalog.SearchStore.Elements == nil {
		return nil, errCatalog
	}
	now := s.now()
	// Epic's holiday mystery vault reuses one placeholder catalog item across
	// unrevealed and revealed mystery offers. Drop any item ID shared with an
	// unrevealed mystery placeholder so dedup and ownership fall back to title.
	placeholders := map[string]bool{}
	for _, offer := range reply.Data.Catalog.SearchStore.Elements {
		if isEpicMysteryTitle(offer.Title) {
			for _, item := range offer.Items {
				if id := epicItemID(offer.Namespace, item.Namespace, item.ID); id != "" {
					placeholders[id] = true
				}
			}
		}
	}
	var items []Item
	for _, offer := range reply.Data.Catalog.SearchStore.Elements {
		if item, ok := offer.activeItem(now, placeholders); ok {
			items = append(items, item)
		}
	}
	return items, nil
}

func isEpicMysteryTitle(raw string) bool {
	title := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(title, "mystery game") || strings.HasPrefix(title, "mystery giveaway")
}

func isEpicMysterySlug(slug string) bool {
	lower := strings.ToLower(slug)
	return strings.HasPrefix(lower, "mystery-") || strings.HasPrefix(lower, "holidaysale-mysterygame")
}

func (o epicOffer) isVaultedMystery() bool {
	if isEpicMysterySlug(o.URLSlug) || isEpicMysterySlug(o.ProductSlug) {
		return true
	}
	for _, category := range o.Categories {
		if strings.EqualFold(strings.TrimSpace(category.Path), "freegames/vaulted") {
			return true
		}
	}
	return false
}

func (o epicOffer) activeItem(now time.Time, placeholders map[string]bool) (Item, bool) {
	price := o.Price.TotalPrice
	title := strings.ToLower(strings.TrimSpace(o.Title))
	if price.DiscountPrice == nil || *price.DiscountPrice != 0 ||
		o.Status == "INACTIVE" || isEpicMysteryTitle(o.Title) ||
		strings.HasSuffix(title, " demo") {
		return Item{}, false
	}
	switch o.OfferType {
	case "BASE_GAME", "EDITION", "BUNDLE", "OTHERS":
	default:
		return Item{}, false
	}
	for _, category := range o.Categories {
		parts := strings.Split(strings.ToLower(category.Path), "/")
		if slices.Contains(parts, "demo") || slices.Contains(parts, "demos") || slices.Contains(parts, "trial") || slices.Contains(parts, "trials") ||
			slices.Contains(parts, "addons") || slices.Contains(parts, "dlc") {
			return Item{}, false
		}
	}
	var window epicPromotion
	for _, group := range o.Promotions.PromotionalOffers {
		for _, promo := range group.PromotionalOffers {
			d := promo.DiscountSetting
			// Epic reports the percentage of the original price remaining.
			if d.DiscountType == "PERCENTAGE" && d.DiscountPercentage != nil && *d.DiscountPercentage == 0 &&
				activeWindow(now, promo.StartDate, promo.EndDate) && promo.EndDate.After(window.EndDate) {
				window = promo
			}
		}
	}
	if window.EndDate.IsZero() {
		return Item{}, false
	}
	claim := o.claimURL()
	if claim == "" {
		return Item{}, false
	}
	vaulted := o.isVaultedMystery()
	game := ItemGame{Title: o.Title, Type: gameType(), IDs: productIDs{}}
	for _, item := range o.Items {
		if id := epicItemID(o.Namespace, item.Namespace, item.ID); id != "" && (!vaulted || !placeholders[id]) && !slices.Contains(game.IDs[sourceEpic], id) {
			game.IDs[sourceEpic] = append(game.IDs[sourceEpic], id)
		}
	}
	for _, img := range o.KeyImages {
		if !allowedURL(img.URL, "cdn1.epicgames.com", "cdn2.unrealengine.com") {
			continue
		}
		switch img.Type {
		case "OfferImageTall", "DieselGameBoxTall", "DieselStoreFrontTall":
			if game.Boxart == "" {
				game.Boxart = img.URL
			}
		case "OfferImageWide", "DieselGameBoxWide", "DieselStoreFrontWide":
			if game.Banner == "" {
				game.Banner = img.URL
			}
		}
	}
	return Item{ExternalID: o.ID, Title: o.Title, URL: claim, DetailsURL: claim, ShopName: "Epic Games Store",
		ShopStore: sourceEpic, RedeemStore: sourceEpic, Published: window.StartDate, Expires: &window.EndDate, Games: []ItemGame{game}}, true
}

var epicSlug = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

func (o epicOffer) claimURL() string {
	slugs := make([]string, 0, len(o.CatalogNS.Mappings)+len(o.OfferMappings)+2)
	for _, mapping := range o.CatalogNS.Mappings {
		slugs = append(slugs, mapping.PageSlug)
	}
	for _, mapping := range o.OfferMappings {
		slugs = append(slugs, mapping.PageSlug)
	}
	slugs = append(slugs, o.ProductSlug, o.URLSlug)
	for _, slug := range slugs {
		slug = strings.TrimSuffix(strings.TrimSpace(slug), "/home") // older product pages
		if epicSlug.MatchString(slug) && !isEpicMysterySlug(slug) {
			return "https://store.epicgames.com/en-US/p/" + slug
		}
	}
	return ""
}

func epicItemID(offerNamespace, itemNamespace, itemID string) string {
	if itemNamespace == "" {
		itemNamespace = offerNamespace
	}
	return normalizeProductID(sourceEpic, itemNamespace+":"+itemID)
}

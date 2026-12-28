// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sourceITAD = "itad"
	sourceEpic = "epic"
	sourceLuna = "amazon_luna"

	catalogTimeout = 20 * time.Second
	maxCatalogBody = 4 << 20
	// maxRetryAfter bounds how long one answer can silence a source.
	maxRetryAfter = 15 * time.Minute
)

// Source supplies one complete snapshot of normalized giveaways.
type Source interface {
	Name() string
	Enabled() bool
	Fetch(context.Context) ([]Item, error)
}

type Item struct {
	ExternalID, Title, URL, DetailsURL string
	ShopID                             *int64
	ShopName, ShopStore, RedeemStore   string
	Requires                           string
	Mature                             bool
	Published                          time.Time
	Expires                            *time.Time
	Note                               *string
	Games                              []ItemGame
}

type ItemGame struct {
	ITADID, Title, Boxart, Banner string
	Type                          *string
	DRMFree                       bool
	IDs                           productIDs
}

var (
	errCatalog = errors.New("giveaway catalog request failed")
	errLimited = errors.New("giveaway catalog rate limited")
	errSession = errors.New("anonymous giveaway session rejected")
)

// catalogClient is used by a single refresh worker. A cooldown applies to
// every request to the source, including manual refreshes.
type catalogClient struct {
	client *http.Client
	mu     sync.Mutex
	next   time.Time
}

func (c *catalogClient) request(req *http.Request) ([]byte, *url.URL, error) {
	return c.requestWith(c.client, req)
}
func (c *catalogClient) requestWith(client *http.Client, req *http.Request) ([]byte, *url.URL, error) {
	c.mu.Lock()
	limited := time.Now().Before(c.next)
	c.mu.Unlock()
	if limited {
		return nil, nil, errLimited
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, errCatalog
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	}
	switch resp.StatusCode {
	case http.StatusOK:
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogBody+1))
		if err != nil || len(data) > maxCatalogBody {
			return nil, nil, errCatalog
		}
		return data, resp.Request.URL, nil
	case http.StatusTooManyRequests:
		now := time.Now()
		c.mu.Lock()
		c.next = retryTime(resp.Header.Get("Retry-After"), now)
		c.mu.Unlock()
		return nil, nil, errLimited
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, nil, errSession
	default:
		return nil, nil, errCatalog
	}
}

func retryTime(raw string, now time.Time) time.Time {
	raw = strings.TrimSpace(raw)
	if seconds, err := strconv.ParseUint(raw, 10, 64); err == nil {
		return now.Add(time.Duration(min(seconds, uint64(maxRetryAfter/time.Second))) * time.Second)
	}
	if at, err := http.ParseTime(raw); err == nil {
		return now.Add(min(at.Sub(now), maxRetryAfter))
	}
	return now.Add(5 * time.Second)
}

func allowedURL(raw string, hosts ...string) bool {
	u := httpsURL(raw)
	return u != nil && slices.Contains(hosts, strings.ToLower(u.Host))
}

func activeWindow(now, start, end time.Time) bool {
	return !start.IsZero() && !end.IsZero() && !start.After(now) && now.Before(end)
}

func gameType() *string {
	kind := "game"
	return &kind
}

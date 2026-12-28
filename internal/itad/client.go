// SPDX-License-Identifier: AGPL-3.0-or-later

// Package itad reads giveaways and shop identifiers from IsThereAnyDeal.
package itad

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	pageSize         = 50
	maxPages         = 10
	maxResponseBytes = 4 << 20
	defaultInterval  = 325 * time.Millisecond
	requestTimeout   = 20 * time.Second
	// maxRetryAfter bounds how long one answer can stop all requests.
	maxRetryAfter = time.Minute
)

var (
	errUnavailable = errors.New("itad: API key is not configured")
	errUpstream    = errors.New("itad: upstream request failed")
	errPageCap     = errors.New("itad: giveaway page cap reached")

	// ErrRateLimited means ITAD still refused a request after one retry.
	ErrRateLimited = errors.New("itad: upstream rate limit")
)

type Options struct {
	APIKey   string
	APIBase  string // Override for tests.
	Interval time.Duration
}

// Client serializes requests and shares the rate-limit cooldown across calls.
type Client struct {
	key, base string
	http      *http.Client
	slot      chan struct{}
	next      time.Time // Accessed only while holding slot.
	interval  time.Duration
}

func New(o Options) *Client {
	base := strings.TrimRight(o.APIBase, "/")
	if base == "" {
		base = "https://api.isthereanydeal.com"
	}
	if o.Interval <= 0 {
		o.Interval = defaultInterval
	}
	hc := &http.Client{Timeout: requestTimeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		first := via[0].URL
		if len(via) >= 5 || req.URL.Scheme != first.Scheme || !strings.EqualFold(req.URL.Host, first.Host) {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	return &Client{key: strings.TrimSpace(o.APIKey), base: base, http: hc, slot: make(chan struct{}, 1), interval: o.Interval}
}

func (c *Client) Configured() bool { return c != nil && c.key != "" }

type Shop struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type Assets struct {
	Boxart    string `json:"boxart"`
	Banner145 string `json:"banner145"`
	Banner300 string `json:"banner300"`
	Banner400 string `json:"banner400"`
	Banner600 string `json:"banner600"`
}

type Game struct {
	ID      string  `json:"id"`
	Title   string  `json:"title"`
	Type    *string `json:"type"`
	DRMFree bool    `json:"drmFree"`
	Assets  Assets  `json:"assets"`
}

type Giveaway struct {
	ID       int64      `json:"id"`
	Title    string     `json:"title"`
	Shop     *Shop      `json:"shop"`
	URL      string     `json:"url"`
	Details  string     `json:"details"`
	IsMature bool       `json:"isMature"`
	Publish  time.Time  `json:"publish"`
	Expiry   *time.Time `json:"expiry"`
	Note     *string    `json:"note"`
	Games    []Game     `json:"games"`
}

// Giveaways returns a complete active snapshot or an error. Reaching the cap
// with a full final page cannot establish whether a snapshot is complete.
func (c *Client) Giveaways(ctx context.Context) ([]Giveaway, error) {
	out := make([]Giveaway, 0)
	for page := range maxPages {
		path := fmt.Sprintf("/giveaways/v1?offset=%d&limit=%d&mature=true&expired=false&sort=-publish", page*pageSize, pageSize)
		var rows []Giveaway
		if err := c.request(ctx, http.MethodGet, path, nil, &rows); err != nil {
			return nil, err
		}
		if rows == nil || len(rows) > pageSize {
			return nil, errUpstream
		}
		out = append(out, rows...)
		if len(rows) < pageSize {
			return out, nil
		}
	}
	return nil, errPageCap
}

// Lookup maps each ITAD game UUID to a list of shop identifiers. A null value
// indicates that the shop has no known identifiers for that game.
func (c *Client) Lookup(ctx context.Context, shopID int64, ids []string) (map[string][]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	body, err := json.Marshal(ids)
	if err != nil {
		return nil, errUpstream
	}
	var out map[string][]string
	path := fmt.Sprintf("/lookup/shop/%d/id/v1", shopID)
	if err := c.request(ctx, http.MethodPost, path, body, &out); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, errUpstream
	}
	return out, nil
}

func (c *Client) request(ctx context.Context, method, path string, body []byte, out any) error {
	if !c.Configured() {
		return errUnavailable
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case c.slot <- struct{}{}:
	}
	defer func() { <-c.slot }()

	for range 2 {
		if wait := time.Until(c.next); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}

		c.next = time.Now().Add(c.interval)
		retry, err := c.do(ctx, method, path, body, out)
		if !errors.Is(err, ErrRateLimited) {
			return err
		}
		if until := time.Now().Add(retry); until.After(c.next) {
			c.next = until
		}
	}
	return ErrRateLimited
}

func (c *Client) do(ctx context.Context, method, path string, body []byte, out any) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return 0, errUpstream
	}
	req.Header.Set("ITAD-API-Key", c.key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "GeekGameLibrary/1.0")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, errUpstream
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	}
	switch resp.StatusCode {
	case http.StatusOK:
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		if err != nil || len(data) > maxResponseBytes || json.Unmarshal(data, out) != nil {
			return 0, errUpstream
		}
		return 0, nil
	case http.StatusTooManyRequests:
		return retryAfter(resp.Header.Get("Retry-After"), time.Now()), ErrRateLimited
	default:
		return 0, fmt.Errorf("%w: status %d", errUpstream, resp.StatusCode)
	}
}

func retryAfter(raw string, now time.Time) time.Duration {
	raw = strings.TrimSpace(raw)
	if seconds, err := strconv.ParseUint(raw, 10, 64); err == nil {
		return time.Duration(min(seconds, uint64(maxRetryAfter/time.Second))) * time.Second
	}
	if t, err := http.ParseTime(raw); err == nil {
		return min(max(t.Sub(now), 0), maxRetryAfter)
	}
	return 5 * time.Second
}

// SPDX-License-Identifier: AGPL-3.0-or-later

// Package igdb is a small client for the IGDB v4 API (Apicalypse query
// language over POST). It resolves store product ids to canonical IGDB games
// through the external_games endpoint and fetches game metadata.
//
// The client authenticates with a Twitch application token that it caches and
// refreshes before expiry (and once on a 401), keeps to IGDB's limits of four
// requests per second and eight open requests, caps response sizes, never
// follows redirects to another origin and returns errors that are safe to log
// and never carry response bodies or credentials.
package igdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

// Defaults. IGDB documents 4 requests per second and 8 open requests.
const (
	DefaultAPIBase    = "https://api.igdb.com/v4"
	DefaultTokenURL   = "https://id.twitch.tv/oauth2/token" //nolint:gosec // G101: a URL, not a credential
	DefaultInterval   = 260 * time.Millisecond              // a little over 1/4 s so jitter cannot exceed 4 req/s
	DefaultInFlight   = 8
	DefaultTimeout    = 30 * time.Second
	maxResponseBytes  = 8 << 20
	maxTokenBytes     = 16 << 10
	tokenSafetyMargin = 5 * time.Minute
	rateLimitRetry    = 1500 * time.Millisecond
	serverErrorRetry  = 500 * time.Millisecond
)

// Errors. Messages are safe to show to an operator; wrapped details never hold
// response bodies or credentials.
var (
	// ErrNotConfigured: no client id and secret are set.
	ErrNotConfigured = errors.New("igdb: credentials are not configured")
	// ErrAuth: Twitch or IGDB rejected the client credentials.
	ErrAuth = errors.New("igdb: credentials were rejected")
	// ErrRateLimited: IGDB kept answering 429 after a retry.
	ErrRateLimited = errors.New("igdb: rate limited")
	// ErrUpstream: IGDB failed or answered something unexpected.
	ErrUpstream = errors.New("igdb: unexpected response")
)

// Options configures a Client.
type Options struct {
	ClientID     string
	ClientSecret string
	// HTTPClient overrides the transport (tests). Redirects to another
	// origin are refused whatever client is given.
	HTTPClient *http.Client
	// APIBase and TokenURL override the endpoints (tests).
	APIBase  string
	TokenURL string
	// Interval is the minimum spacing between requests (default
	// DefaultInterval) and MaxInFlight the open-request cap (default 8).
	Interval    time.Duration
	MaxInFlight int
	// Now is a test hook for token expiry.
	Now func() time.Time
}

// Client talks to IGDB. It is safe for concurrent use.
type Client struct {
	id, secret string
	http       *http.Client
	apiBase    string
	tokenURL   string
	interval   time.Duration
	now        func() time.Time
	inflight   chan struct{}

	slotMu sync.Mutex
	next   time.Time // earliest start of the next request

	tokMu   sync.Mutex
	token   string
	expires time.Time
}

// New returns a client. With empty credentials it is valid but Configured
// reports false and every call returns ErrNotConfigured.
func New(o Options) *Client {
	c := &Client{
		id: strings.TrimSpace(o.ClientID), secret: strings.TrimSpace(o.ClientSecret),
		apiBase: strings.TrimRight(o.APIBase, "/"), tokenURL: o.TokenURL,
		interval: o.Interval, now: o.Now,
	}
	if c.apiBase == "" {
		c.apiBase = DefaultAPIBase
	}
	if c.tokenURL == "" {
		c.tokenURL = DefaultTokenURL
	}
	if c.interval <= 0 {
		c.interval = DefaultInterval
	}
	if c.now == nil {
		c.now = time.Now
	}
	n := o.MaxInFlight
	if n <= 0 {
		n = DefaultInFlight
	}
	c.inflight = make(chan struct{}, n)
	hc := o.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: DefaultTimeout}
	}
	c.http = stores.ProtectClient(hc)
	return c
}

// Configured reports whether credentials are set.
func (c *Client) Configured() bool { return c != nil && c.id != "" && c.secret != "" }

// acquire waits for a rate-limit slot and an in-flight slot; release frees the
// latter.
func (c *Client) acquire(ctx context.Context) (release func(), err error) {
	select {
	case c.inflight <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("igdb: %w", ctx.Err())
	}
	c.slotMu.Lock()
	at := c.next
	if now := c.now(); at.Before(now) {
		at = now
	}
	c.next = at.Add(c.interval)
	c.slotMu.Unlock()
	if d := time.Until(at); d > 0 {
		t := time.NewTimer(d)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			<-c.inflight
			return nil, fmt.Errorf("igdb: %w", ctx.Err())
		}
	}
	return func() { <-c.inflight }, nil
}

// bearer returns a valid app token, requesting a new one when none is cached,
// it expires within the safety margin, or stale is the token that just got a
// 401.
func (c *Client) bearer(ctx context.Context, stale string) (string, error) {
	c.tokMu.Lock()
	defer c.tokMu.Unlock()
	if c.token != "" && c.token != stale && c.now().Add(tokenSafetyMargin).Before(c.expires) {
		return c.token, nil
	}
	form := url.Values{
		"client_id":     {c.id},
		"client_secret": {c.secret},
		"grant_type":    {"client_credentials"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("igdb: token request: %w", ErrUpstream)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", transportError(ctx, "token", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenBytes))
	if err != nil {
		return "", transportError(ctx, "token", err)
	}
	switch {
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return "", fmt.Errorf("igdb: token: HTTP %d: %w", resp.StatusCode, ErrAuth)
	case resp.StatusCode == http.StatusTooManyRequests:
		return "", fmt.Errorf("igdb: token: %w", ErrRateLimited)
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("igdb: token: HTTP %d: %w", resp.StatusCode, ErrUpstream)
	}
	var tr struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return "", fmt.Errorf("igdb: token: malformed response: %w", ErrUpstream)
	}
	if tr.ExpiresIn <= 0 {
		tr.ExpiresIn = 3600
	}
	c.token = tr.AccessToken
	c.expires = c.now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	return c.token, nil
}

// transportError reduces a transport failure to a safe wrapped error. The
// original error can contain the request URL, so only its class is kept.
func transportError(ctx context.Context, op string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("igdb: %s: %w", op, ctx.Err())
	}
	if errors.Is(err, stores.ErrRedirectRefused) {
		return fmt.Errorf("igdb: %s: redirect refused: %w", op, ErrUpstream)
	}
	return fmt.Errorf("igdb: %s: request failed: %w", op, ErrUpstream)
}

// query posts an Apicalypse body to an endpoint and returns the JSON array.
func (c *Client) query(ctx context.Context, endpoint, body string) ([]byte, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	stale := ""
	retried429, retried5xx := false, false
	for attempt := 0; attempt < 4; attempt++ {
		tok, err := c.bearer(ctx, stale)
		if err != nil {
			return nil, err
		}
		release, err := c.acquire(ctx)
		if err != nil {
			return nil, err
		}
		out, status, err := c.do(ctx, endpoint, body, tok)
		release()
		if err != nil {
			return nil, err
		}
		switch {
		case status == http.StatusOK:
			return out, nil
		case status == http.StatusUnauthorized:
			if stale != "" { // a fresh token was refused as well
				return nil, fmt.Errorf("igdb: %s: %w", endpoint, ErrAuth)
			}
			stale = tok
		case status == http.StatusTooManyRequests:
			if retried429 {
				return nil, fmt.Errorf("igdb: %s: %w", endpoint, ErrRateLimited)
			}
			retried429 = true
			if err := pause(ctx, rateLimitRetry); err != nil {
				return nil, err
			}
		case status >= 500 && status <= 599 && !retried5xx:
			retried5xx = true
			if err := pause(ctx, serverErrorRetry); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("igdb: %s: HTTP %d: %w", endpoint, status, ErrUpstream)
		}
	}
	return nil, fmt.Errorf("igdb: %s: %w", endpoint, ErrUpstream)
}

// pause waits d or until ctx ends.
func pause(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("igdb: %w", ctx.Err())
	}
}

func (c *Client) do(ctx context.Context, endpoint, body, token string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiBase+"/"+endpoint, strings.NewReader(body))
	if err != nil {
		return nil, 0, fmt.Errorf("igdb: %s: %w", endpoint, ErrUpstream)
	}
	req.Header.Set("Client-ID", c.id)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "text/plain")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, transportError(ctx, endpoint, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, resp.StatusCode, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, 0, transportError(ctx, endpoint, err)
	}
	if len(data) > maxResponseBytes {
		return nil, 0, fmt.Errorf("igdb: %s: response too large: %w", endpoint, ErrUpstream)
	}
	return bytes.TrimSpace(data), resp.StatusCode, nil
}

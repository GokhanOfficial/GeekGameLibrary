// SPDX-License-Identifier: AGPL-3.0-or-later

// Package amazon implements the Amazon Games (Prime Gaming) connector.
//
// Sign-in registers a virtual Amazon Games launcher device: BeginLink creates
// a PKCE verifier and a random device serial, the user signs in on amazon.com
// and pastes back the URL they land on, which carries
// openid.oa2.authorization_code. CompleteLink registers the device with that
// code and keeps the bearer refresh token. The library is the entitlements
// list of the distribution service.
//
// Adapted from nile (GPL-3.0), https://github.com/imLinguin/nile, files
// nile/api/authorization.py and nile/api/library.py at commit
// 5647d1532551895afc3c1ed85892e80d97abac70. Artwork fields follow Heroic
// Games Launcher (GPL-3.0),
// https://github.com/Heroic-Games-Launcher/HeroicGamesLauncher, file
// src/backend/storeManagers/nile/library.ts at commit
// 2da1f0db2ac66ce8664112e5a57ed571c0987bdc; the in-game-content filter and
// launch link follow Playnite's Amazon library (MIT),
// https://github.com/JosefNemec/PlayniteExtensions, file
// source/Libraries/AmazonGamesLibrary/AmazonGamesLibrary.cs at commit
// 886468f65724e6fd104f3a09847a17ba57cfb430.
package amazon

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

const (
	// PasteHint is the stable key the UI maps to localized instructions.
	PasteHint = "amazon.redirect_url"

	defaultTimeout = 60 * time.Second
)

// Options configures a Connector. The zero value uses the production hosts
// and a client with sensible timeouts.
type Options struct {
	// HTTPClient is used for every request. Nil selects a client with a
	// 60 second timeout.
	HTTPClient *http.Client

	// Overridable base URLs (a trailing slash is ignored), mainly for tests.
	APIBaseURL    string // api.amazon.com: device registration and tokens
	GamingBaseURL string // gaming.amazon.com: entitlements

	// Now overrides the clock. Nil selects time.Now.
	Now func() time.Time
}

// Connector is the Amazon implementation of stores.Connector.
type Connector struct {
	hc         *http.Client
	apiBase    string
	gamingBase string
	now        func() time.Time
}

// New returns an Amazon connector.
func New(opts Options) *Connector {
	c := &Connector{
		hc:         opts.HTTPClient,
		apiBase:    baseURL(opts.APIBaseURL, defaultAPIBaseURL),
		gamingBase: baseURL(opts.GamingBaseURL, defaultGamingBaseURL),
		now:        opts.Now,
	}
	if c.hc == nil {
		c.hc = &http.Client{Timeout: defaultTimeout}
	}
	// Secrets travel in custom headers (x-webapi-key, x-amzn-token) that Go
	// forwards across hosts on redirect, so never follow one off-origin.
	c.hc = stores.ProtectClient(c.hc)
	if c.now == nil {
		c.now = time.Now
	}
	return c
}

var _ stores.Connector = (*Connector)(nil)

// Store implements stores.Connector.
func (c *Connector) Store() stores.Store { return stores.Amazon }

func baseURL(v, def string) string {
	v = strings.TrimRight(strings.TrimSpace(v), "/")
	if v == "" {
		return def
	}
	return v
}

var _ stores.Unlinker = (*Connector)(nil)

// Unlink implements stores.Unlinker by deregistering the device.
func (c *Connector) Unlink(ctx context.Context, creds []byte) error {
	return c.Deregister(ctx, creds)
}

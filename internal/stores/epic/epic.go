// SPDX-License-Identifier: AGPL-3.0-or-later

// Package epic implements the Epic Games Store connector.
//
// Sign-in uses the launcher authorization-code flow: the user signs in on
// epicgames.com, is redirected to a page showing a small JSON document and
// pastes back its authorizationCode. The library comes from the library
// service (cursor paging) and titles, artwork and the game/DLC split from the
// catalog service.
//
// Adapted from legendary (GPL-3.0), https://github.com/legendary-gl/legendary,
// files legendary/api/egs.py, legendary/core.py, legendary/cli.py and
// legendary/models/game.py at commit
// 170964e75affc0c04be467ec2b12879376738ef5. The non-game filter also follows
// Playnite's Epic library (MIT), https://github.com/JosefNemec/PlayniteExtensions,
// file source/Libraries/EpicLibrary/EpicLibrary.cs at commit
// 886468f65724e6fd104f3a09847a17ba57cfb430. Artwork type preferences follow
// Heroic Games Launcher (GPL-3.0),
// https://github.com/Heroic-Games-Launcher/HeroicGamesLauncher, file
// src/backend/storeManagers/legendary/library.ts at commit
// 2da1f0db2ac66ce8664112e5a57ed571c0987bdc.
package epic

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

const (
	// PasteHint is the stable key the UI maps to localized instructions.
	PasteHint = "epic.authorization_code"

	// Large libraries are slow to page through; be generous.
	defaultTimeout = 60 * time.Second
)

// Options configures a Connector. The zero value uses the production hosts
// and a client with sensible timeouts.
type Options struct {
	// HTTPClient is used for every request. Nil selects a client with a
	// 60 second timeout.
	HTTPClient *http.Client

	// Overridable base URLs (a trailing slash is ignored), mainly for tests.
	OAuthBaseURL   string // account-public-service: token and account lookup
	LibraryBaseURL string // library-service: owned items
	CatalogBaseURL string // catalog-public-service: bulk items

	// Now overrides the clock. Nil selects time.Now.
	Now func() time.Time
}

// Connector is the Epic implementation of stores.Connector.
type Connector struct {
	hc          *http.Client
	oauthBase   string
	libraryBase string
	catalogBase string
	now         func() time.Time
}

// New returns an Epic connector.
func New(opts Options) *Connector {
	c := &Connector{
		hc:          opts.HTTPClient,
		oauthBase:   baseURL(opts.OAuthBaseURL, defaultOAuthBaseURL),
		libraryBase: baseURL(opts.LibraryBaseURL, defaultLibraryBaseURL),
		catalogBase: baseURL(opts.CatalogBaseURL, defaultCatalogBaseURL),
		now:         opts.Now,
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
func (c *Connector) Store() stores.Store { return stores.Epic }

func baseURL(v, def string) string {
	v = strings.TrimRight(strings.TrimSpace(v), "/")
	if v == "" {
		return def
	}
	return v
}

// signInURL is the login page that ends on the authorization-code JSON page,
// built like legendary's EPCAPI.get_auth_url.
func signInURL() string {
	return loginURL + "?redirectUrl=" + url.QueryEscape(redirectURL)
}

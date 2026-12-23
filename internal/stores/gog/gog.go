// SPDX-License-Identifier: AGPL-3.0-or-later

// Package gog implements the GOG store connector.
//
// The Galaxy OAuth client constants, the authorization URL shape, the token
// endpoint parameters and the library flow follow the public GOG tooling
// listed below. Facts were verified against the sources at the named commits
// and against anonymous requests to the public endpoints.
//
// Adapted from heroic-gogdl (GPL-3.0),
// https://github.com/Heroic-Games-Launcher/heroic-gogdl, file
// gogdl/auth.py at commit e72f6912da043a6e11f35ec0c7c111c00ad94015: client
// id and secret, redirect URI, the authorization_code and refresh_token
// grants. The owned-library flow (galaxy-library releases paginated by
// page_token, then the products API and GamesDB for metadata) follows
// Heroic Games Launcher,
// https://github.com/Heroic-Games-Launcher/HeroicGamesLauncher, files
// src/backend/storeManagers/gog/library.ts and user.ts at commit
// 2da1f0db2ac66ce8664112e5a57ed571c0987bdc. Lutris, file
// lutris/services/gog.py at commit
// 3a978864098032ba31506f6cdfc551eb4c67a085, confirms the authorization URL
// parameters and userData.json.
package gog

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

const (
	// Public Galaxy client constants shipped by every open GOG client.
	clientID     = "46899977096215655"
	clientSecret = "9d85c43b1482497dbbce61f6e4aa173a433796eeae2ca8c5f6129f2dc4de46d9" //nolint:gosec // G101: public GOG Galaxy client secret, same as heroic-gogdl
	// redirectURI is fixed by the Galaxy client registration. It is not
	// derived from the overridable base URLs.
	redirectURI = "https://embed.gog.com/on_login_success?origin=client"

	defaultAuthBaseURL    = "https://auth.gog.com"
	defaultEmbedBaseURL   = "https://embed.gog.com"
	defaultAPIBaseURL     = "https://api.gog.com"
	defaultLibraryBaseURL = "https://galaxy-library.gog.com"
	defaultGamesDBBaseURL = "https://gamesdb.gog.com"
	defaultUsersBaseURL   = "https://users.gog.com"

	// PasteHint is the stable key the UI maps to localized instructions.
	PasteHint = "gog.redirect_url"

	userAgent = "GeekGameLibrary"

	defaultTimeout = 30 * time.Second
)

// Options configures a Connector. The zero value uses the production hosts
// and a client with sensible timeouts.
type Options struct {
	// HTTPClient is used for every request. Nil selects a client with a
	// 30 second timeout.
	HTTPClient *http.Client

	// Overridable base URLs (a trailing slash is ignored), mainly for tests.
	AuthBaseURL  string // auth.gog.com: authorization page and token endpoint
	EmbedBaseURL string // embed.gog.com: userData.json
	APIBaseURL   string // api.gog.com: products
	// LibraryBaseURL is galaxy-library.gog.com, the owned releases list.
	LibraryBaseURL string
	// GamesDBBaseURL is gamesdb.gog.com, the source of portrait covers.
	GamesDBBaseURL string
	// UsersBaseURL is users.gog.com, a fallback for the user name.
	UsersBaseURL string

	// Now overrides the clock. Nil selects time.Now.
	Now func() time.Time
}

// Connector is the GOG implementation of stores.Connector.
type Connector struct {
	hc          *http.Client
	authBase    string
	embedBase   string
	apiBase     string
	libraryBase string
	gamesDBBase string
	usersBase   string
	now         func() time.Time
}

// New returns a GOG connector.
func New(opts Options) *Connector {
	c := &Connector{
		hc:          opts.HTTPClient,
		authBase:    baseURL(opts.AuthBaseURL, defaultAuthBaseURL),
		embedBase:   baseURL(opts.EmbedBaseURL, defaultEmbedBaseURL),
		apiBase:     baseURL(opts.APIBaseURL, defaultAPIBaseURL),
		libraryBase: baseURL(opts.LibraryBaseURL, defaultLibraryBaseURL),
		gamesDBBase: baseURL(opts.GamesDBBaseURL, defaultGamesDBBaseURL),
		usersBase:   baseURL(opts.UsersBaseURL, defaultUsersBaseURL),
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
func (c *Connector) Store() stores.Store { return stores.GOG }

func baseURL(v, def string) string {
	v = strings.TrimRight(strings.TrimSpace(v), "/")
	if v == "" {
		return def
	}
	return v
}

// authURL builds the Galaxy sign-in page URL.
func (c *Connector) authURL() string {
	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("layout", "client2")
	return c.authBase + "/auth?" + q.Encode()
}

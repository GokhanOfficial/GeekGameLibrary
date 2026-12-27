// SPDX-License-Identifier: AGPL-3.0-or-later

// Package stores defines the contract every store connector implements.
//
// Connectors are stateless and know nothing about the database or
// encryption. They receive and return opaque credential and pending-state
// blobs; the caller seals those with the master key before storing them.
// Connectors never log credentials, tokens or raw response bodies.
package stores

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"
)

// Store identifies a supported storefront. Values match the database CHECK
// constraints.
type Store string

const (
	Steam  Store = "steam"
	Epic   Store = "epic"
	GOG    Store = "gog"
	Amazon Store = "amazon"
)

// All lists the supported stores in display order.
var All = []Store{Steam, Epic, GOG, Amazon}

// Valid reports whether s is a supported store.
func (s Store) Valid() bool {
	for _, v := range All {
		if s == v {
			return true
		}
	}
	return false
}

// LinkMode tells the UI how a link flow continues after BeginLink.
type LinkMode string

const (
	// LinkRedirect: send the browser to LinkStart.URL; the store redirects
	// back to the callback URL (Steam OpenID).
	LinkRedirect LinkMode = "redirect"
	// LinkPaste: open LinkStart.URL in a new tab; the user signs in and
	// pastes back the code or URL the store shows (Epic, GOG, Amazon).
	LinkPaste LinkMode = "paste"
)

// BeginLinkRequest starts linking a store account.
type BeginLinkRequest struct {
	// CallbackURL is the absolute URL the store should redirect back to in
	// redirect flows. It already carries the flow's state token. Ignored by
	// paste flows.
	CallbackURL string
}

// LinkStart describes how the user continues the flow.
type LinkStart struct {
	Mode LinkMode
	// URL is the store sign-in page (paste) or the redirect target.
	URL string
	// PendingState is connector state needed by CompleteLink (PKCE
	// verifier, device serial, nonce). It is sealed and stored by the
	// caller and handed back unchanged. May be nil.
	PendingState []byte
	// PasteHint is a stable key the UI maps to localized instructions,
	// e.g. "epic.authorization_code". Empty for redirect flows.
	PasteHint string
}

// CompleteLinkRequest finishes a link flow.
type CompleteLinkRequest struct {
	PendingState []byte
	// Input is the value the user pasted (paste flows). Connectors must
	// accept reasonable variants: a bare code, a full redirect URL, or the
	// JSON document the store displays.
	Input string
	// CallbackURL and CallbackQuery are set for redirect flows.
	CallbackURL   string
	CallbackQuery url.Values
}

// LinkedAccount is the result of a successful link.
type LinkedAccount struct {
	// ExternalID is the store's stable account id (SteamID64, Epic account
	// id, GOG user id, Amazon customer or device-scoped id).
	ExternalID  string
	DisplayName string
	// Credentials is an opaque, connector-defined blob (typically JSON with
	// refresh token and expiry). Never logged.
	Credentials []byte
	// CredentialsExpireAt is when the refresh credential stops working, if
	// known. Zero when unknown or non-expiring.
	CredentialsExpireAt time.Time
}

// AccountRef identifies the account being synced.
type AccountRef struct {
	KnownArtwork map[string]Artwork // optional snapshot keyed by product ID
	ID           int64
	ExternalID   string
}

// Artwork contains previously resolved store URLs.
type Artwork struct{ CoverURL, HeroURL string }

// LibraryResult is a full snapshot of an account's owned products.
type LibraryResult struct {
	Items []OwnedItem
	// UnresolvedIDs are product ids the account's library lists but whose
	// catalog entry the store left out. They may be games or not, so they add
	// nothing, but a product known to be owned stays owned. Entries recognized
	// as DLC or other content are not reported.
	UnresolvedIDs []string
	// Credentials is non-nil when the connector refreshed or rotated them;
	// the caller must persist it before using Items.
	Credentials         []byte
	CredentialsExpireAt time.Time
}

// OwnedItem is one owned product as reported by the store.
type OwnedItem struct {
	// ProductID is the store's product id (Steam appid, GOG product id,
	// Epic namespace:catalogItemId, Amazon product id).
	ProductID string
	Title     string
	// PlaytimeMinutes and LastPlayedAt are nil when the store does not
	// report them.
	PlaytimeMinutes *int64
	LastPlayedAt    *time.Time
	CoverURL        string // portrait art, absolute https URL
	HeroURL         string // landscape art, absolute https URL
	LaunchRef       string // launch URI, e.g. steam://rungameid/620
	StoreURL        string // public store page
	// ExternalIDs holds ids useful for cross-store matching keyed by
	// source, e.g. {"steam": "620"} or {"epic_slug": "..."}.
	ExternalIDs map[string]string
}

// Connector is implemented by each store package.
type Connector interface {
	Store() Store
	BeginLink(ctx context.Context, req BeginLinkRequest) (LinkStart, error)
	CompleteLink(ctx context.Context, req CompleteLinkRequest) (LinkedAccount, error)
	// FetchLibrary returns the complete owned library. It must return an
	// error rather than a partial list when any page fails.
	//
	// Some stores rotate refresh tokens on every refresh (GOG, Epic). When
	// rotation happened, result.Credentials is non-nil even if err is not
	// nil, and the caller must persist it regardless of the error or the
	// account loses access.
	//
	// Artwork fields may be empty when artwork lookups fail; callers keep
	// previously stored artwork instead of overwriting it with blanks.
	FetchLibrary(ctx context.Context, acct AccountRef, creds []byte) (LibraryResult, error)
}

// Unlinker is optionally implemented by connectors that hold a server-side
// registration (Amazon devices). The caller invokes it best-effort when a
// user unlinks an account; failures are logged and never block unlinking.
type Unlinker interface {
	Unlink(ctx context.Context, creds []byte) error
}

// Error classes. Wrap them with fmt.Errorf("...: %w", ErrX) so callers can
// use errors.Is. Messages must be safe to show to the account owner.
var (
	// ErrNeedsReauth: credentials are invalid or expired; the user must
	// link the account again.
	ErrNeedsReauth = errors.New("store credentials expired or revoked")
	// ErrPrivateProfile: the store hides the library (Steam game details
	// not public).
	ErrPrivateProfile = errors.New("store library is private")
	// ErrRateLimited: back off and retry later.
	ErrRateLimited = errors.New("store rate limit reached")
	// ErrInvalidInput: the pasted value or callback could not be used.
	ErrInvalidInput = errors.New("invalid sign-in input")
	// ErrLinkExpired: the pending flow is too old or already used.
	ErrLinkExpired = errors.New("sign-in flow expired")
	// ErrUpstream: the store returned an unexpected response; usually
	// transient.
	ErrUpstream = errors.New("unexpected store response")
)

// UpstreamError wraps ErrUpstream with the HTTP status for logs. Body text
// is never included.
func UpstreamError(op string, status int) error {
	return fmt.Errorf("%s: HTTP %d: %w", op, status, ErrUpstream)
}

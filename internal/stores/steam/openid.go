// SPDX-License-Identifier: AGPL-3.0-or-later

package steam

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

const (
	openIDNS         = "http://specs.openid.net/auth/2.0"
	identifierSelect = "http://specs.openid.net/auth/2.0/identifier_select"
	nonceLayout      = "2006-01-02T15:04:05Z"
	maxNonceAge      = 5 * time.Minute
	maxDisplayName   = 64
)

// requiredSigned lists the assertion fields that must be covered by Steam's
// signature; otherwise an attacker could swap them after signing.
var requiredSigned = []string{"op_endpoint", "claimed_id", "identity", "return_to", "response_nonce"}

func (c *Connector) opEndpoint() string { return c.community + "/openid/login" }

// BeginLink builds the Steam OpenID sign-in URL. There is no pending state:
// the caller's single-use state token (already part of the callback URL)
// binds the flow.
func (c *Connector) BeginLink(_ context.Context, req stores.BeginLinkRequest) (stores.LinkStart, error) {
	cb, err := url.Parse(req.CallbackURL)
	if err != nil || (cb.Scheme != "https" && cb.Scheme != "http") || cb.Host == "" {
		return stores.LinkStart{}, fmt.Errorf("steam: callback URL must be absolute: %w", stores.ErrInvalidInput)
	}
	realm := c.realm
	if realm == "" {
		realm = cb.Scheme + "://" + cb.Host
	}
	q := url.Values{}
	q.Set("openid.ns", openIDNS)
	q.Set("openid.mode", "checkid_setup")
	q.Set("openid.return_to", req.CallbackURL)
	q.Set("openid.realm", realm)
	q.Set("openid.identity", identifierSelect)
	q.Set("openid.claimed_id", identifierSelect)
	return stores.LinkStart{
		Mode: stores.LinkRedirect,
		URL:  c.opEndpoint() + "?" + q.Encode(),
	}, nil
}

// CompleteLink verifies the OpenID assertion Steam appended to the callback
// and returns the linked account.
func (c *Connector) CompleteLink(ctx context.Context, req stores.CompleteLinkRequest) (stores.LinkedAccount, error) {
	q := req.CallbackQuery
	bad := func(why string) error {
		return fmt.Errorf("steam sign-in rejected (%s): %w", why, stores.ErrInvalidInput)
	}
	// Every value checked below must be the one Steam validates, which a second
	// copy of a parameter would leave open.
	for k, vals := range q {
		if strings.HasPrefix(k, "openid.") && len(vals) != 1 {
			return stores.LinkedAccount{}, bad("duplicate parameter")
		}
	}
	switch q.Get("openid.mode") {
	case "id_res":
	case "cancel":
		return stores.LinkedAccount{}, bad("cancelled")
	default:
		return stores.LinkedAccount{}, bad("unexpected mode")
	}
	if q.Get("openid.ns") != openIDNS {
		return stores.LinkedAccount{}, bad("unexpected namespace")
	}
	if q.Get("openid.op_endpoint") != c.opEndpoint() {
		return stores.LinkedAccount{}, bad("unexpected endpoint")
	}
	if !sameCallback(req.CallbackURL, q.Get("openid.return_to")) {
		return stores.LinkedAccount{}, bad("return URL mismatch")
	}
	steamID, ok := c.steamIDFromClaim(q.Get("openid.claimed_id"))
	if !ok || q.Get("openid.identity") != q.Get("openid.claimed_id") {
		return stores.LinkedAccount{}, bad("unexpected identity")
	}
	if !coversRequired(q.Get("openid.signed")) {
		return stores.LinkedAccount{}, bad("incomplete signature")
	}
	if err := c.checkNonce(q.Get("openid.response_nonce")); err != nil {
		return stores.LinkedAccount{}, err
	}
	if err := c.checkAuthentication(ctx, q); err != nil {
		return stores.LinkedAccount{}, err
	}
	creds, err := json.Marshal(credentials{V: credentialsVersion}) //nolint:gosec // G117: sealed by the caller
	if err != nil {
		return stores.LinkedAccount{}, fmt.Errorf("steam: encoding credentials: %w", stores.ErrUpstream)
	}
	return stores.LinkedAccount{
		ExternalID:  steamID,
		DisplayName: c.displayName(ctx, steamID),
		Credentials: creds,
	}, nil
}

// steamIDFromClaim extracts the SteamID64 from <community>/openid/id/<id>.
func (c *Connector) steamIDFromClaim(claimed string) (string, bool) {
	prefix := c.community + "/openid/id/"
	if !strings.HasPrefix(claimed, prefix) {
		return "", false
	}
	id := strings.TrimPrefix(claimed, prefix)
	if !steamIDRe.MatchString(id) {
		return "", false
	}
	return id, true
}

func coversRequired(signed string) bool {
	have := map[string]bool{}
	for _, f := range strings.Split(signed, ",") {
		have[f] = true
	}
	for _, f := range requiredSigned {
		if !have[f] {
			return false
		}
	}
	return true
}

// sameCallback compares the expected callback URL with the assertion's
// return_to, ignoring any openid.* query parameters.
func sameCallback(expected, got string) bool {
	if expected == "" || got == "" {
		return false
	}
	e, err1 := url.Parse(expected)
	g, err2 := url.Parse(got)
	if err1 != nil || err2 != nil {
		return false
	}
	if !strings.EqualFold(e.Scheme, g.Scheme) || !strings.EqualFold(e.Host, g.Host) || e.EscapedPath() != g.EscapedPath() {
		return false
	}
	eq, gq := stripOpenID(e.Query()), stripOpenID(g.Query())
	if len(eq) != len(gq) {
		return false
	}
	for k, ev := range eq {
		gv := gq[k]
		if len(ev) != len(gv) {
			return false
		}
		for i := range ev {
			if ev[i] != gv[i] {
				return false
			}
		}
	}
	return true
}

func stripOpenID(v url.Values) url.Values {
	out := url.Values{}
	for k, vals := range v {
		if !strings.HasPrefix(k, "openid.") {
			out[k] = vals
		}
	}
	return out
}

// checkNonce validates the timestamp prefix of response_nonce. Replays are
// prevented by the caller's single-use state token; this bounds how long a
// leaked assertion stays usable.
func (c *Connector) checkNonce(nonce string) error {
	if len(nonce) < len(nonceLayout) {
		return fmt.Errorf("steam sign-in rejected (bad nonce): %w", stores.ErrInvalidInput)
	}
	ts, err := time.Parse(nonceLayout, nonce[:len(nonceLayout)])
	if err != nil {
		return fmt.Errorf("steam sign-in rejected (bad nonce): %w", stores.ErrInvalidInput)
	}
	age := c.now().Sub(ts)
	if age > maxNonceAge || age < -maxNonceAge {
		return fmt.Errorf("steam sign-in assertion is too old: %w", stores.ErrLinkExpired)
	}
	return nil
}

// checkAuthentication asks Steam to confirm the signed assertion.
func (c *Connector) checkAuthentication(ctx context.Context, q url.Values) error {
	form := url.Values{}
	for k, vals := range q {
		if strings.HasPrefix(k, "openid.") && len(vals) > 0 {
			form.Set(k, vals[0]) // what q.Get returned to the checks
		}
	}
	form.Set("openid.mode", "check_authentication")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.opEndpoint(), strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("steam check_authentication: building request: %w", stores.ErrUpstream)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	status, body, err := c.do(ctx, "check_authentication", req)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return stores.UpstreamError("steam check_authentication", status)
	}
	for _, line := range strings.Split(string(body), "\n") {
		if strings.TrimSpace(line) == "is_valid:true" {
			return nil
		}
	}
	return fmt.Errorf("steam sign-in rejected (assertion not valid): %w", stores.ErrInvalidInput)
}

// displayName looks up the persona name. It never fails the link: any problem
// falls back to the SteamID.
func (c *Connector) displayName(ctx context.Context, steamID string) string {
	if c.apiKey == "" {
		return steamID
	}
	u := c.api + "/ISteamUser/GetPlayerSummaries/v2/?" + url.Values{"steamids": {steamID}}.Encode()
	status, body, err := c.get(ctx, "GetPlayerSummaries", u, c.apiKey)
	if err != nil || status != http.StatusOK {
		return steamID
	}
	var out struct {
		Response struct {
			Players []struct {
				SteamID     string `json:"steamid"`
				PersonaName string `json:"personaname"`
			} `json:"players"`
		} `json:"response"`
	}
	if json.Unmarshal(body, &out) != nil {
		return steamID
	}
	for _, p := range out.Response.Players {
		if p.SteamID != steamID {
			continue
		}
		name := strings.TrimSpace(strings.ToValidUTF8(p.PersonaName, ""))
		if name == "" {
			return steamID
		}
		if utf8.RuneCountInString(name) > maxDisplayName {
			name = string([]rune(name)[:maxDisplayName])
		}
		return name
	}
	return steamID
}

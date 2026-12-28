// SPDX-License-Identifier: AGPL-3.0-or-later

// Token handling adapted from heroic-gogdl (GPL-3.0),
// https://github.com/Heroic-Games-Launcher/heroic-gogdl, file
// gogdl/auth.py at commit e72f6912da043a6e11f35ec0c7c111c00ad94015.
// Upstream sends the grant as a GET query string; this port sends the same
// parameters as a form-encoded POST body so secrets and tokens never appear
// in URLs (GOG accepts both).

package gog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

const (
	// refreshWindow: refresh when the access token expires within this time.
	refreshWindow = 2 * time.Minute
	// defaultExpiresIn applies when the token response omits expires_in.
	defaultExpiresIn = time.Hour

	credentialsVersion = 1
)

// errBadGrant marks a rejected code or refresh token (HTTP 400/401 from the
// token endpoint). Callers map it to ErrInvalidInput or ErrNeedsReauth.
var errBadGrant = errors.New("gog: grant rejected")

// credentials is the opaque blob handed back to the caller.
type credentials struct {
	V            int       `json:"v"`
	RefreshToken string    `json:"refresh_token"`
	AccessToken  string    `json:"access_token"`
	ExpiresAt    time.Time `json:"expires_at"`
}

func (c credentials) marshal() ([]byte, error) {
	c.V = credentialsVersion
	return json.Marshal(c) //nolint:gosec // G117: credentials blob is sealed by the caller before storage
}

func parseCredentials(blob []byte) (credentials, error) {
	var cr credentials
	if err := json.Unmarshal(blob, &cr); err != nil {
		return credentials{}, fmt.Errorf("stored GOG credentials unreadable: %w", stores.ErrNeedsReauth)
	}
	if cr.V != credentialsVersion || cr.RefreshToken == "" {
		return credentials{}, fmt.Errorf("stored GOG credentials incomplete: %w", stores.ErrNeedsReauth)
	}
	return cr, nil
}

// flexString decodes a JSON string or number into a string.
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*f = flexString(v)
		return nil
	}
	*f = flexString(s)
	return nil
}

type tokenResponse struct {
	AccessToken  string      `json:"access_token"`
	RefreshToken string      `json:"refresh_token"`
	ExpiresIn    json.Number `json:"expires_in"`
	UserID       flexString  `json:"user_id"`
}

// token POSTs a grant to the token endpoint.
func (c *Connector) token(ctx context.Context, op string, extra url.Values) (tokenResponse, error) {
	form := url.Values{}
	form.Set("client_id", clientID)
	form.Set("client_secret", clientSecret)
	for k, v := range extra {
		form[k] = v
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.authBase+"/token", strings.NewReader(form.Encode()))
	if err != nil {
		return tokenResponse{}, stores.Upstreamf(op, "bad request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)

	resp, err := c.hc.Do(req)
	if err != nil {
		return tokenResponse{}, stores.RequestError(ctx, op)
	}
	defer resp.Body.Close()
	body, err := stores.ReadBody(resp.Body, maxSmallBody)
	if err != nil {
		return tokenResponse{}, stores.RequestError(ctx, op)
	}

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusTooManyRequests:
		return tokenResponse{}, fmt.Errorf("%s: %w", op, stores.ErrRateLimited)
	case http.StatusBadRequest, http.StatusUnauthorized:
		// invalid_grant: bad code, revoked or rotated refresh token. Anything
		// else (invalid_client, a firewall page) is not the user's fault.
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &e) == nil && e.Error == "invalid_grant" {
			return tokenResponse{}, errBadGrant
		}
		fallthrough
	default:
		return tokenResponse{}, stores.UpstreamError(op, resp.StatusCode)
	}

	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return tokenResponse{}, stores.Upstreamf(op, "malformed token response")
	}
	return tr, nil
}

// creds turns a token response into stored credentials. A missing refresh
// token keeps the previous one.
func (c *Connector) creds(tr tokenResponse, prevRefresh string) credentials {
	expiresIn := defaultExpiresIn
	if n, err := tr.ExpiresIn.Int64(); err == nil && n > 0 {
		expiresIn = time.Duration(n) * time.Second
	}
	refresh := tr.RefreshToken
	if refresh == "" {
		refresh = prevRefresh
	}
	return credentials{
		V:            credentialsVersion,
		RefreshToken: refresh,
		AccessToken:  tr.AccessToken,
		ExpiresAt:    c.now().Add(expiresIn).UTC(),
	}
}

// refresh trades the refresh token for new credentials. GOG rotates refresh
// tokens, so the caller must persist the result.
func (c *Connector) refresh(ctx context.Context, cr credentials) (credentials, error) {
	tr, err := c.token(ctx, "refresh GOG token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {cr.RefreshToken},
	})
	if errors.Is(err, errBadGrant) {
		return credentials{}, fmt.Errorf("GOG refresh token rejected: %w", stores.ErrNeedsReauth)
	}
	if err != nil {
		return credentials{}, err
	}
	next := c.creds(tr, cr.RefreshToken)
	if next.RefreshToken == "" {
		return credentials{}, stores.Upstreamf("refresh GOG token", "no refresh token")
	}
	return next, nil
}

// BeginLink implements stores.Connector. The user signs in on GOG, lands on
// a blank success page and pastes back its URL (or just the code).
func (c *Connector) BeginLink(_ context.Context, _ stores.BeginLinkRequest) (stores.LinkStart, error) {
	return stores.LinkStart{
		Mode:      stores.LinkPaste,
		URL:       c.authURL(),
		PasteHint: PasteHint,
	}, nil
}

// CompleteLink implements stores.Connector.
func (c *Connector) CompleteLink(ctx context.Context, req stores.CompleteLinkRequest) (stores.LinkedAccount, error) {
	code, err := extractCode(req.Input)
	if err != nil {
		return stores.LinkedAccount{}, err
	}
	tr, err := c.token(ctx, "exchange GOG code", url.Values{
		"grant_type":   {"authorization_code"},
		"code":         {code},
		"redirect_uri": {redirectURI},
	})
	if errors.Is(err, errBadGrant) {
		return stores.LinkedAccount{}, fmt.Errorf("GOG rejected the sign-in code: %w", stores.ErrInvalidInput)
	}
	if err != nil {
		return stores.LinkedAccount{}, err
	}
	userID := strings.TrimSpace(string(tr.UserID))
	if userID == "" || tr.RefreshToken == "" {
		return stores.LinkedAccount{}, stores.Upstreamf("exchange GOG code", "incomplete token response")
	}
	cr := c.creds(tr, "")
	blob, err := cr.marshal()
	if err != nil {
		return stores.LinkedAccount{}, stores.Upstreamf("exchange GOG code", "cannot encode credentials")
	}
	return stores.LinkedAccount{
		ExternalID:  userID,
		DisplayName: c.displayName(ctx, cr.AccessToken, userID),
		Credentials: blob,
	}, nil
}

// validCode reports whether s looks like an authorization code: 8 to 2048
// URL-safe characters.
func validCode(s string) bool {
	if len(s) < 8 || len(s) > 2048 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '_', r == '~', r == '-':
		default:
			return false
		}
	}
	return true
}

// extractCode accepts the full redirect URL, a query or fragment containing
// code=, or a bare code.
func extractCode(input string) (string, error) {
	in := strings.TrimSpace(input)
	in = strings.Trim(in, `"'`)
	if in == "" {
		return "", fmt.Errorf("empty sign-in input: %w", stores.ErrInvalidInput)
	}
	if strings.Contains(in, "code=") {
		for _, q := range candidateQueries(in) {
			vals, err := url.ParseQuery(q)
			if err != nil {
				continue
			}
			if code := strings.TrimSpace(vals.Get("code")); validCode(code) {
				return code, nil
			}
		}
		return "", fmt.Errorf("no code in the pasted value: %w", stores.ErrInvalidInput)
	}
	if validCode(in) {
		return in, nil
	}
	return "", fmt.Errorf("pasted value is not a sign-in code: %w", stores.ErrInvalidInput)
}

// candidateQueries lists query strings to try: the query and the fragment of
// a URL, or the raw text itself ("?code=...", "#code=...", "code=...").
func candidateQueries(in string) []string {
	var out []string
	if u, err := url.Parse(in); err == nil && (u.RawQuery != "" || u.Fragment != "") {
		if u.RawQuery != "" {
			out = append(out, u.RawQuery)
		}
		if u.Fragment != "" {
			out = append(out, u.Fragment)
		}
	}
	raw := strings.TrimLeft(in, "?#")
	if i := strings.IndexAny(raw, "?#"); i >= 0 && strings.Contains(raw[:i], "://") {
		raw = raw[i+1:]
	}
	return append(out, raw)
}

// displayName looks the user name up and falls back to a generic label. A
// failed lookup never fails linking.
func (c *Connector) displayName(ctx context.Context, accessToken, userID string) string {
	var ud struct {
		LoggedIn *bool  `json:"isLoggedIn"`
		Username string `json:"username"`
	}
	if err := c.getJSON(ctx, "GOG user data", c.embedBase+"/userData.json", accessToken, maxSmallBody, &ud); err == nil {
		if name := strings.TrimSpace(ud.Username); name != "" && (ud.LoggedIn == nil || *ud.LoggedIn) {
			return name
		}
	}
	var u struct {
		Username string `json:"username"`
	}
	if err := c.getJSON(ctx, "GOG user", c.usersBase+"/users/"+url.PathEscape(userID), accessToken, maxSmallBody, &u); err == nil {
		if name := strings.TrimSpace(u.Username); name != "" {
			return name
		}
	}
	return "GOG " + userID
}

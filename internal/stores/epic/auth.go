// SPDX-License-Identifier: AGPL-3.0-or-later

// Token handling adapted from legendary (GPL-3.0),
// https://github.com/legendary-gl/legendary, file legendary/api/egs.py
// (EPCAPI.start_session) at commit 170964e75affc0c04be467ec2b12879376738ef5:
// POST /account/api/oauth/token with HTTP Basic client auth and
// token_type=eg1 for the authorization_code, exchange_code and refresh_token
// grants. Accepted paste shapes follow legendary/cli.py (auth command) at the
// same commit: the bare code, optionally quoted, or the whole JSON document
// shown by the redirect page.

package epic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

const (
	// refreshWindow: refresh when the access token expires within this
	// time. Epic access tokens last about two hours.
	refreshWindow = 5 * time.Minute
	// defaultExpiresIn applies when the token response omits expires_in.
	defaultExpiresIn = time.Hour

	credentialsVersion = 1
)

var (
	// errBadGrant marks a rejected code or refresh token. Callers map it to
	// ErrInvalidInput or ErrNeedsReauth.
	errBadGrant = errors.New("epic: grant rejected")
	// errCorrective marks errors.com.epicgames.oauth.corrective_action_required:
	// the user must accept updated terms (or similar) on epicgames.com.
	errCorrective = errors.New("epic: corrective action required")
)

// credentials is the opaque blob handed back to the caller.
type credentials struct {
	V                int       `json:"v"`
	RefreshToken     string    `json:"refresh_token"`
	RefreshExpiresAt time.Time `json:"refresh_expires_at"`
	AccessToken      string    `json:"access_token"`
	AccessExpiresAt  time.Time `json:"access_expires_at"`
	AccountID        string    `json:"account_id"`
}

func (c credentials) marshal() ([]byte, error) {
	c.V = credentialsVersion
	return json.Marshal(c) //nolint:gosec // G117: sealed by the caller
}

func parseCredentials(blob []byte) (credentials, error) {
	var cr credentials
	if err := json.Unmarshal(blob, &cr); err != nil {
		return credentials{}, fmt.Errorf("stored Epic credentials unreadable: %w", stores.ErrNeedsReauth)
	}
	if cr.V != credentialsVersion || cr.RefreshToken == "" {
		return credentials{}, fmt.Errorf("stored Epic credentials incomplete: %w", stores.ErrNeedsReauth)
	}
	return cr, nil
}

type tokenResponse struct {
	AccessToken      string      `json:"access_token"`
	ExpiresIn        json.Number `json:"expires_in"`
	RefreshToken     string      `json:"refresh_token"`
	RefreshExpires   json.Number `json:"refresh_expires"`
	RefreshExpiresAt string      `json:"refresh_expires_at"`
	AccountID        string      `json:"account_id"`
	DisplayName      string      `json:"displayName"`
}

type errorResponse struct {
	ErrorCode string `json:"errorCode"`
	Error     string `json:"error"`
}

// badGrant reports whether Epic names the grant itself as the problem: an
// unknown or used code, or a revoked or expired refresh token
// (errors.com.epicgames.account.auth_token.invalid_refresh_token). A refusal
// that does not say so, such as a firewall page, must not disconnect accounts.
func (e errorResponse) badGrant() bool {
	if e.Error == "invalid_grant" {
		return true
	}
	for _, code := range []string{"invalid_grant", "invalid_refresh_token", "invalid_token", "invalid_code", "token_not_active"} {
		if strings.Contains(e.ErrorCode, code) {
			return true
		}
	}
	return false
}

// token POSTs a grant to the OAuth token endpoint.
func (c *Connector) token(ctx context.Context, op string, grant url.Values) (tokenResponse, error) {
	form := url.Values{}
	for k, v := range grant {
		form[k] = v
	}
	form.Set("token_type", tokenType)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.oauthBase+"/account/api/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return tokenResponse{}, stores.Upstreamf(op, "bad request")
	}
	req.SetBasicAuth(clientID, clientSecret)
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

	if resp.StatusCode != http.StatusOK {
		var e errorResponse
		_ = json.Unmarshal(body, &e)
		switch {
		case resp.StatusCode == http.StatusTooManyRequests || strings.HasSuffix(e.ErrorCode, ".throttled"):
			return tokenResponse{}, fmt.Errorf("%s: %w", op, stores.ErrRateLimited)
		case e.Error == "invalid_client" || strings.Contains(e.ErrorCode, "invalid_client"):
			// Epic rotated the launcher credentials: not the user's fault,
			// relinking would not help. params.go needs an update.
			return tokenResponse{}, stores.Upstreamf(op, "launcher client rejected")
		case strings.HasSuffix(e.ErrorCode, "corrective_action_required"):
			return tokenResponse{}, errCorrective
		case e.badGrant() && (resp.StatusCode == http.StatusBadRequest ||
			resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden):
			return tokenResponse{}, errBadGrant
		default:
			return tokenResponse{}, stores.UpstreamError(op, resp.StatusCode)
		}
	}

	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return tokenResponse{}, stores.Upstreamf(op, "malformed token response")
	}
	return tr, nil
}

// creds turns a token response into stored credentials. A missing refresh
// token or account id keeps the previous one.
func (c *Connector) creds(tr tokenResponse, prev credentials) credentials {
	now := c.now()
	expiresIn := defaultExpiresIn
	if n, err := tr.ExpiresIn.Int64(); err == nil && n > 0 {
		expiresIn = time.Duration(n) * time.Second
	}
	next := credentials{
		V:                credentialsVersion,
		RefreshToken:     tr.RefreshToken,
		RefreshExpiresAt: prev.RefreshExpiresAt,
		AccessToken:      tr.AccessToken,
		AccessExpiresAt:  now.Add(expiresIn).UTC(),
		AccountID:        strings.TrimSpace(tr.AccountID),
	}
	if next.RefreshToken == "" {
		next.RefreshToken = prev.RefreshToken
	} else {
		next.RefreshExpiresAt = time.Time{}
		if n, err := tr.RefreshExpires.Int64(); err == nil && n > 0 {
			next.RefreshExpiresAt = now.Add(time.Duration(n) * time.Second).UTC()
		} else if t, err := time.Parse(time.RFC3339, tr.RefreshExpiresAt); err == nil {
			next.RefreshExpiresAt = t.UTC()
		}
	}
	if next.AccountID == "" {
		next.AccountID = prev.AccountID
	}
	return next
}

// refresh trades the refresh token for new credentials. Epic returns a new
// refresh token on every refresh, so the caller must persist the result.
func (c *Connector) refresh(ctx context.Context, cr credentials) (credentials, error) {
	const op = "refresh Epic token"
	tr, err := c.token(ctx, op, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {cr.RefreshToken},
	})
	if errors.Is(err, errBadGrant) || errors.Is(err, errCorrective) {
		return credentials{}, fmt.Errorf("refresh token rejected by Epic: %w", stores.ErrNeedsReauth)
	}
	if err != nil {
		return credentials{}, err
	}
	return c.creds(tr, cr), nil
}

// BeginLink implements stores.Connector. The user signs in on Epic, lands on
// a JSON page and pastes back its authorizationCode (or the whole page).
func (c *Connector) BeginLink(_ context.Context, _ stores.BeginLinkRequest) (stores.LinkStart, error) {
	return stores.LinkStart{
		Mode:      stores.LinkPaste,
		URL:       signInURL(),
		PasteHint: PasteHint,
	}, nil
}

// CompleteLink implements stores.Connector.
func (c *Connector) CompleteLink(ctx context.Context, req stores.CompleteLinkRequest) (stores.LinkedAccount, error) {
	const op = "exchange Epic code"
	g, err := parseInput(req.Input)
	if err != nil {
		return stores.LinkedAccount{}, err
	}
	grant := url.Values{"grant_type": {g.kind}}
	if g.kind == grantExchange {
		grant.Set("exchange_code", g.code)
	} else {
		grant.Set("code", g.code)
	}
	tr, err := c.token(ctx, op, grant)
	switch {
	case errors.Is(err, errBadGrant):
		return stores.LinkedAccount{}, fmt.Errorf("sign-in code rejected by Epic (it may be used or expired): %w", stores.ErrInvalidInput)
	case errors.Is(err, errCorrective):
		return stores.LinkedAccount{}, fmt.Errorf("an action on epicgames.com is required before linking (for example accepting updated terms): %w", stores.ErrInvalidInput)
	case err != nil:
		return stores.LinkedAccount{}, err
	}
	cr := c.creds(tr, credentials{})
	if cr.AccountID == "" || cr.RefreshToken == "" {
		return stores.LinkedAccount{}, stores.Upstreamf(op, "incomplete token response")
	}
	blob, err := cr.marshal()
	if err != nil {
		return stores.LinkedAccount{}, stores.Upstreamf(op, "cannot encode credentials")
	}
	return stores.LinkedAccount{
		ExternalID:          cr.AccountID,
		DisplayName:         c.displayName(ctx, tr.DisplayName, cr),
		Credentials:         blob,
		CredentialsExpireAt: cr.RefreshExpiresAt,
	}, nil
}

// displayName prefers the name in the token response, then the account
// lookup, then a generic label. A failed lookup never fails linking.
func (c *Connector) displayName(ctx context.Context, fromToken string, cr credentials) string {
	if name := strings.TrimSpace(fromToken); name != "" {
		return name
	}
	var acc struct {
		DisplayName string `json:"displayName"`
	}
	u := c.oauthBase + "/account/api/public/account/" + url.PathEscape(cr.AccountID)
	if err := c.getJSON(ctx, "Epic account", u, cr.AccessToken, maxSmallBody, &acc); err == nil {
		if name := strings.TrimSpace(acc.DisplayName); name != "" {
			return name
		}
	}
	return "Epic account"
}

const (
	grantAuthCode = "authorization_code"
	grantExchange = "exchange_code"
)

type grantInput struct {
	kind string // grantAuthCode or grantExchange
	code string
}

// codeField finds "authorizationCode": "..." in partial JSON copies.
var codeField = regexp.MustCompile(`"?authorizationCode"?\s*[:=]\s*"?([A-Za-z0-9]+)`)

// validCode reports whether s looks like an Epic code: 16 to 128 letters
// and digits (codes are 32 hex characters today).
func validCode(s string) bool {
	if len(s) < 16 || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// parseInput accepts the bare code (optionally quoted), the JSON document
// shown by the redirect page, a fragment of it, or a URL carrying code=.
func parseInput(input string) (grantInput, error) {
	in := strings.TrimSpace(input)
	if in == "" {
		return grantInput{}, fmt.Errorf("empty sign-in input: %w", stores.ErrInvalidInput)
	}
	if strings.HasPrefix(in, "{") {
		var doc struct {
			AuthorizationCode string `json:"authorizationCode"`
			ExchangeCode      string `json:"exchangeCode"`
			RedirectURL       string `json:"redirectUrl"`
		}
		if err := json.Unmarshal([]byte(in), &doc); err == nil {
			switch {
			case validCode(doc.AuthorizationCode):
				return grantInput{grantAuthCode, doc.AuthorizationCode}, nil
			case validCode(doc.ExchangeCode):
				return grantInput{grantExchange, doc.ExchangeCode}, nil
			case strings.Contains(doc.RedirectURL, "code="):
				if code, ok := codeFromQuery(doc.RedirectURL); ok {
					return grantInput{grantAuthCode, code}, nil
				}
			}
			return grantInput{}, fmt.Errorf("no authorization code in the pasted document: %w", stores.ErrInvalidInput)
		}
	}
	if m := codeField.FindStringSubmatch(in); m != nil {
		if validCode(m[1]) {
			return grantInput{grantAuthCode, m[1]}, nil
		}
		return grantInput{}, fmt.Errorf("authorization code malformed: %w", stores.ErrInvalidInput)
	}
	if strings.Contains(in, "code=") {
		if code, ok := codeFromQuery(in); ok {
			return grantInput{grantAuthCode, code}, nil
		}
		return grantInput{}, fmt.Errorf("no code in the pasted value: %w", stores.ErrInvalidInput)
	}
	if bare := strings.Trim(in, `"'`); validCode(bare) {
		return grantInput{grantAuthCode, bare}, nil
	}
	return grantInput{}, fmt.Errorf("pasted value is not an Epic authorization code: %w", stores.ErrInvalidInput)
}

// codeFromQuery extracts code= from a URL's query or fragment, or from raw
// query text.
func codeFromQuery(in string) (string, bool) {
	var candidates []string
	if u, err := url.Parse(in); err == nil {
		candidates = append(candidates, u.RawQuery, u.Fragment)
	}
	raw := strings.TrimLeft(in, "?#")
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[i+1:]
	}
	candidates = append(candidates, raw)
	for _, q := range candidates {
		if q == "" {
			continue
		}
		vals, err := url.ParseQuery(q)
		if err != nil {
			continue
		}
		if code := strings.TrimSpace(vals.Get("code")); validCode(code) {
			return code, true
		}
	}
	return "", false
}

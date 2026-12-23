// SPDX-License-Identifier: AGPL-3.0-or-later

// Sign-in, device registration, token refresh and de-registration adapted
// from nile (GPL-3.0), https://github.com/imLinguin/nile, file
// nile/api/authorization.py (AuthenticationManager) at commit
// 5647d1532551895afc3c1ed85892e80d97abac70. Differences: the device serial
// is 16 random bytes instead of a time-based UUID, and only the bearer
// tokens and the serial are kept (not the mac_dms device private key or the
// website cookies the registration also returns).

package amazon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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
	// refreshWindow: refresh when the access token expires within this
	// time. Amazon access tokens last an hour.
	refreshWindow = 5 * time.Minute
	// defaultExpiresIn applies when a response omits expires_in.
	defaultExpiresIn = time.Hour

	credentialsVersion = 1
	pendingVersion     = 1

	codeParam = "openid.oa2.authorization_code"
)

// credentials is the opaque blob handed back to the caller. Amazon refresh
// tokens do not rotate and do not expire until the device is deregistered.
type credentials struct {
	V               int       `json:"v"`
	RefreshToken    string    `json:"refresh_token"`
	AccessToken     string    `json:"access_token"`
	AccessExpiresAt time.Time `json:"access_expires_at"`
	// DeviceSerial is the registered device serial; the entitlements
	// request sends its SHA-256 as hardwareHash.
	DeviceSerial string `json:"device_serial"`
}

func (c credentials) marshal() ([]byte, error) {
	c.V = credentialsVersion
	return json.Marshal(c) //nolint:gosec // G117: sealed by the caller
}

func parseCredentials(blob []byte) (credentials, error) {
	var cr credentials
	if err := json.Unmarshal(blob, &cr); err != nil {
		return credentials{}, fmt.Errorf("stored Amazon credentials unreadable: %w", stores.ErrNeedsReauth)
	}
	if cr.V != credentialsVersion || cr.RefreshToken == "" || !validSerial(cr.DeviceSerial) {
		return credentials{}, fmt.Errorf("stored Amazon credentials incomplete: %w", stores.ErrNeedsReauth)
	}
	return cr, nil
}

// pendingState is kept between BeginLink and CompleteLink.
type pendingState struct {
	V            int    `json:"v"`
	CodeVerifier string `json:"code_verifier"`
	Serial       string `json:"serial"`
	ClientID     string `json:"client_id"`
}

// clientIDFor derives the OAuth client id from a device serial.
func clientIDFor(serial string) string {
	return hex.EncodeToString([]byte(serial + "#" + deviceType))
}

// validSerial reports whether s is 32 upper-case hex characters.
func validSerial(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return true
}

// hardwareHash is the upper-case hex SHA-256 of the device serial.
func hardwareHash(serial string) string {
	sum := sha256.Sum256([]byte(serial))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

// newPending creates a PKCE verifier and a random device serial.
func newPending() (pendingState, string, error) {
	var vb, sb [32]byte
	if _, err := rand.Read(vb[:]); err != nil {
		return pendingState{}, "", err
	}
	if _, err := rand.Read(sb[:16]); err != nil {
		return pendingState{}, "", err
	}
	verifier := base64.RawURLEncoding.EncodeToString(vb[:])
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	serial := strings.ToUpper(hex.EncodeToString(sb[:16]))
	return pendingState{
		V:            pendingVersion,
		CodeVerifier: verifier,
		Serial:       serial,
		ClientID:     clientIDFor(serial),
	}, challenge, nil
}

// authURL builds the amazon.com sign-in URL (nile get_auth_url).
func authURL(clientID, challenge string) string {
	q := url.Values{}
	q.Set("openid.ns", "http://specs.openid.net/auth/2.0")
	q.Set("openid.claimed_id", "http://specs.openid.net/auth/2.0/identifier_select")
	q.Set("openid.identity", "http://specs.openid.net/auth/2.0/identifier_select")
	q.Set("openid.mode", "checkid_setup")
	q.Set("openid.oa2.scope", "device_auth_access")
	q.Set("openid.ns.oa2", "http://www.amazon.com/ap/ext/oauth/2")
	q.Set("openid.oa2.response_type", "code")
	q.Set("openid.oa2.code_challenge_method", "S256")
	q.Set("openid.oa2.client_id", "device:"+clientID)
	q.Set("language", "en_US")
	q.Set("marketPlaceId", marketplaceID)
	q.Set("openid.return_to", returnTo)
	q.Set("openid.pape.max_auth_age", "0")
	q.Set("openid.assoc_handle", assocHandle)
	q.Set("pageId", assocHandle)
	q.Set("openid.oa2.code_challenge", challenge)
	return signInURL + "?" + q.Encode()
}

// BeginLink implements stores.Connector.
func (c *Connector) BeginLink(_ context.Context, _ stores.BeginLinkRequest) (stores.LinkStart, error) {
	p, challenge, err := newPending()
	if err != nil {
		return stores.LinkStart{}, fmt.Errorf("start Amazon sign-in: %w", err)
	}
	blob, err := json.Marshal(p)
	if err != nil {
		return stores.LinkStart{}, fmt.Errorf("start Amazon sign-in: %w", err)
	}
	return stores.LinkStart{
		Mode:         stores.LinkPaste,
		URL:          authURL(p.ClientID, challenge),
		PendingState: blob,
		PasteHint:    PasteHint,
	}, nil
}

type registerResponse struct {
	Response struct {
		Success *struct {
			Tokens struct {
				Bearer struct {
					AccessToken  string      `json:"access_token"`
					RefreshToken string      `json:"refresh_token"`
					ExpiresIn    json.Number `json:"expires_in"`
				} `json:"bearer"`
			} `json:"tokens"`
			Extensions struct {
				CustomerInfo struct {
					UserID    string `json:"user_id"`
					GivenName string `json:"given_name"`
					Name      string `json:"name"`
				} `json:"customer_info"`
				DeviceInfo struct {
					DeviceSerialNumber string `json:"device_serial_number"`
				} `json:"device_info"`
			} `json:"extensions"`
			CustomerID string `json:"customer_id"`
		} `json:"success"`
	} `json:"response"`
}

// CompleteLink implements stores.Connector. It registers a launcher device
// with the pasted authorization code.
//
// ExternalID is customer_info.user_id (amzn1.account.…), the account id nile
// keys its config by; it is stable across devices and re-links. The
// registration's customer_id is the fallback. DisplayName is the given name,
// then the full name; the e-mail address is never requested or stored.
func (c *Connector) CompleteLink(ctx context.Context, req stores.CompleteLinkRequest) (stores.LinkedAccount, error) {
	const op = "register Amazon device"
	var p pendingState
	if err := json.Unmarshal(req.PendingState, &p); err != nil || p.V != pendingVersion ||
		p.CodeVerifier == "" || !validSerial(p.Serial) || p.ClientID != clientIDFor(p.Serial) {
		return stores.LinkedAccount{}, fmt.Errorf("sign-in state missing or invalid: %w", stores.ErrLinkExpired)
	}
	code, err := extractCode(req.Input)
	if err != nil {
		return stores.LinkedAccount{}, err
	}

	body := map[string]any{
		"auth_data": map[string]any{
			"authorization_code":        code,
			"client_domain":             clientDomain,
			"client_id":                 p.ClientID,
			"code_algorithm":            "SHA-256",
			"code_verifier":             p.CodeVerifier,
			"use_global_authentication": false,
		},
		"registration_data": map[string]any{
			"app_name":      appName,
			"app_version":   appVersion,
			"device_model":  deviceModel,
			"device_name":   nil,
			"device_serial": p.Serial,
			"device_type":   deviceType,
			"domain":        "Device",
			"os_version":    osVersion,
		},
		"requested_extensions": []string{"customer_info", "device_info"},
		"requested_token_type": []string{"bearer", "mac_dms"},
		"user_context_map":     map[string]any{},
	}
	var rr registerResponse
	err = c.postJSON(ctx, op, c.apiBase+"/auth/register", nil, body, maxSmallBody, &rr)
	switch {
	case errors.Is(err, errRejected) || errors.Is(err, errUnauthorized):
		return stores.LinkedAccount{}, fmt.Errorf("sign-in code rejected by Amazon (it may be used or expired): %w", stores.ErrInvalidInput)
	case err != nil:
		return stores.LinkedAccount{}, err
	}
	s := rr.Response.Success
	if s == nil || s.Tokens.Bearer.AccessToken == "" || s.Tokens.Bearer.RefreshToken == "" {
		return stores.LinkedAccount{}, stores.Upstreamf(op, "incomplete registration response")
	}
	externalID := strings.TrimSpace(s.Extensions.CustomerInfo.UserID)
	if externalID == "" {
		externalID = strings.TrimSpace(s.CustomerID)
	}
	if externalID == "" {
		return stores.LinkedAccount{}, stores.Upstreamf(op, "no account id")
	}
	serial := p.Serial
	if got := strings.TrimSpace(s.Extensions.DeviceInfo.DeviceSerialNumber); got != "" && got != serial {
		return stores.LinkedAccount{}, stores.Upstreamf(op, "device serial mismatch")
	}
	cr := credentials{
		V:               credentialsVersion,
		RefreshToken:    s.Tokens.Bearer.RefreshToken,
		AccessToken:     s.Tokens.Bearer.AccessToken,
		AccessExpiresAt: c.expiry(s.Tokens.Bearer.ExpiresIn),
		DeviceSerial:    serial,
	}
	blob, err := cr.marshal()
	if err != nil {
		return stores.LinkedAccount{}, stores.Upstreamf(op, "cannot encode credentials")
	}
	name := strings.TrimSpace(s.Extensions.CustomerInfo.GivenName)
	if name == "" {
		name = strings.TrimSpace(s.Extensions.CustomerInfo.Name)
	}
	if name == "" {
		name = "Amazon account"
	}
	return stores.LinkedAccount{
		ExternalID:  externalID,
		DisplayName: name,
		Credentials: blob,
	}, nil
}

func (c *Connector) expiry(n json.Number) time.Time {
	d := defaultExpiresIn
	if v, err := n.Int64(); err == nil && v > 0 {
		d = time.Duration(v) * time.Second
	}
	return c.now().Add(d).UTC()
}

// refresh trades the refresh token for a new access token. The refresh
// token itself is unchanged.
func (c *Connector) refresh(ctx context.Context, cr credentials) (credentials, error) {
	const op = "refresh Amazon token"
	body := map[string]any{
		"source_token":         cr.RefreshToken,
		"source_token_type":    "refresh_token",
		"requested_token_type": "access_token",
		"app_name":             appName,
		"app_version":          appVersion,
	}
	var tr struct {
		AccessToken  string      `json:"access_token"`
		RefreshToken string      `json:"refresh_token"`
		ExpiresIn    json.Number `json:"expires_in"`
	}
	err := c.postJSON(ctx, op, c.apiBase+"/auth/token", nil, body, maxSmallBody, &tr)
	switch {
	case errors.Is(err, errRejected) || errors.Is(err, errUnauthorized):
		// InvalidValue / InvalidToken: the device was deregistered or the
		// token revoked.
		return credentials{}, fmt.Errorf("refresh token rejected by Amazon: %w", stores.ErrNeedsReauth)
	case err != nil:
		return credentials{}, err
	}
	if tr.AccessToken == "" {
		return credentials{}, stores.Upstreamf(op, "malformed token response")
	}
	next := cr
	next.AccessToken = tr.AccessToken
	next.AccessExpiresAt = c.expiry(tr.ExpiresIn)
	if tr.RefreshToken != "" {
		next.RefreshToken = tr.RefreshToken
	}
	return next, nil
}

// Deregister removes the launcher device registered by CompleteLink, which
// revokes its tokens. Call it when the user unlinks the account. It is not
// part of stores.Connector.
func (c *Connector) Deregister(ctx context.Context, blob []byte) error {
	const op = "deregister Amazon device"
	cr, err := parseCredentials(blob)
	if err != nil {
		return err
	}
	if cr.AccessToken == "" || !c.now().Add(refreshWindow).Before(cr.AccessExpiresAt) {
		if cr, err = c.refresh(ctx, cr); err != nil {
			return err
		}
	}
	h := http.Header{"Authorization": {"bearer " + cr.AccessToken}}
	body := map[string]any{"request_metadata": map[string]any{"app_name": appName, "app_version": appVersion}}
	err = c.postJSON(ctx, op, c.apiBase+"/auth/deregister", h, body, maxSmallBody, nil)
	if errors.Is(err, errRejected) || errors.Is(err, errUnauthorized) {
		return fmt.Errorf("device already removed or token rejected: %w", stores.ErrNeedsReauth)
	}
	return err
}

// validCode reports whether s looks like an Amazon authorization code: 8 to
// 512 URL-safe characters.
func validCode(s string) bool {
	if len(s) < 8 || len(s) > 512 {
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

// extractCode accepts the full redirect URL, its query string, or the bare
// openid.oa2.authorization_code value.
func extractCode(input string) (string, error) {
	in := strings.Trim(strings.TrimSpace(input), `"'`)
	if in == "" {
		return "", fmt.Errorf("empty sign-in input: %w", stores.ErrInvalidInput)
	}
	if strings.Contains(in, codeParam) {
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
			if code := strings.TrimSpace(vals.Get(codeParam)); validCode(code) {
				return code, nil
			}
		}
		return "", fmt.Errorf("no authorization code in the pasted URL: %w", stores.ErrInvalidInput)
	}
	if strings.Contains(in, "://") || strings.Contains(in, "?") || strings.Contains(in, "=") {
		// A URL without the code: usually the sign-in did not finish.
		return "", fmt.Errorf("pasted URL has no authorization code: %w", stores.ErrInvalidInput)
	}
	if validCode(in) {
		return in, nil
	}
	return "", fmt.Errorf("pasted value is not an Amazon sign-in URL or code: %w", stores.ErrInvalidInput)
}

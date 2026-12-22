// SPDX-License-Identifier: AGPL-3.0-or-later

// Package kratos talks to the public API of an Ory Kratos server, which owns
// every browser credential and session (D34). The app itself only asks "whose
// session is this?" (whoami, with a short in-memory cache) and, for invite
// links on the bundled setup, registers new identities.
package kratos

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
	"time"
)

// SessionCookie is the cookie Kratos keeps the browser session in.
const SessionCookie = "ory_kratos_session"

const (
	requestTimeout   = 5 * time.Second
	maxResponseBytes = 1 << 20
	maxCookieBytes   = 8 << 10
)

var (
	// ErrNoSession means Kratos does not recognize the cookie as an active session.
	ErrNoSession = errors.New("kratos: no active session")
	// ErrSecondFactorRequired means the session is valid but the identity has
	// a second factor that was not used yet.
	ErrSecondFactorRequired = errors.New("kratos: second factor required")
	// ErrUnavailable means Kratos could not be reached or answered nonsense.
	// It says nothing about the session, so callers must not sign the user out.
	ErrUnavailable = errors.New("kratos: unavailable")
)

// Session is an active Kratos session with the identity fields the app uses.
type Session struct {
	ID        string
	ExpiresAt time.Time // zero when Kratos did not report one
	Identity  Identity
}

// Identity is the subset of a Kratos identity the app reads.
type Identity struct {
	ID       string
	Email    string
	Username string
	Name     string
	// EmailVerified is true only when Kratos lists Email as a verified address.
	// Traits are user-editable, so an unverified email proves nothing.
	EmailVerified bool
	// Role and LegacyCasdoorID come from metadata_public, which only the Kratos
	// admin API can write.
	Role            string
	LegacyCasdoorID string
}

// Client calls the Kratos public API over the internal network.
type Client struct {
	base string
	http *http.Client
}

// NewClient returns a Client for internalURL (KRATOS_INTERNAL_URL). hc may be nil.
func NewClient(internalURL string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{
			Timeout: requestTimeout,
			// Kratos answers JSON clients directly; following a redirect could
			// send the session cookie somewhere else.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return &Client{base: strings.TrimRight(internalURL, "/"), http: hc}
}

type whoamiResponse struct {
	ID        string    `json:"id"`
	Active    bool      `json:"active"`
	ExpiresAt time.Time `json:"expires_at"`
	Identity  struct {
		ID     string `json:"id"`
		State  string `json:"state"`
		Traits struct {
			Email    looseString `json:"email"`
			Username looseString `json:"username"`
			Name     nameTrait   `json:"name"`
		} `json:"traits"`
		VerifiableAddresses []struct {
			Value    string `json:"value"`
			Verified bool   `json:"verified"`
			Via      string `json:"via"`
		} `json:"verifiable_addresses"`
		MetadataPublic json.RawMessage `json:"metadata_public"`
	} `json:"identity"`
}

// looseString decodes a JSON string and treats every other type as empty, so
// an unusual identity schema cannot break sign-in or be misread.
type looseString string

func (s *looseString) UnmarshalJSON(b []byte) error {
	var v string
	if json.Unmarshal(b, &v) == nil {
		*s = looseString(v)
	}
	return nil
}

// nameTrait accepts "Ada Lovelace" as well as {"first": "Ada", "last": "Lovelace"}.
type nameTrait string

func (n *nameTrait) UnmarshalJSON(b []byte) error {
	var parts struct {
		First looseString `json:"first"`
		Last  looseString `json:"last"`
	}
	var v string
	switch {
	case json.Unmarshal(b, &v) == nil:
		*n = nameTrait(v)
	case json.Unmarshal(b, &parts) == nil:
		*n = nameTrait(strings.TrimSpace(string(parts.First) + " " + string(parts.Last)))
	}
	return nil
}

// Whoami resolves a session cookie value. Only active sessions of active
// identities are returned; everything else is ErrNoSession,
// ErrSecondFactorRequired or ErrUnavailable.
func (c *Client) Whoami(ctx context.Context, cookie string) (Session, error) {
	if cookie == "" || len(cookie) > maxCookieBytes {
		return Session{}, ErrNoSession
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/sessions/whoami", nil)
	if err != nil {
		return Session{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	req.Header.Set("Accept", "application/json")
	// Only the session cookie is forwarded; the app's other cookies are none of
	// Kratos's business.
	req.Header.Set("Cookie", SessionCookie+"="+cookie)
	status, body, err := c.do(req)
	if err != nil {
		return Session{}, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return Session{}, ErrNoSession
	case http.StatusForbidden:
		if errorID(body) == "session_aal2_required" {
			return Session{}, ErrSecondFactorRequired
		}
		return Session{}, ErrNoSession
	default:
		return Session{}, fmt.Errorf("%w: whoami status %d", ErrUnavailable, status)
	}
	var w whoamiResponse
	if err := json.Unmarshal(body, &w); err != nil {
		return Session{}, fmt.Errorf("%w: decode whoami: %w", ErrUnavailable, err)
	}
	if !w.Active || w.ID == "" || w.Identity.ID == "" || (w.Identity.State != "" && w.Identity.State != "active") {
		return Session{}, ErrNoSession
	}
	return w.session(), nil
}

func (w whoamiResponse) session() Session {
	id := Identity{
		ID:       w.Identity.ID,
		Email:    strings.TrimSpace(string(w.Identity.Traits.Email)),
		Username: strings.TrimSpace(string(w.Identity.Traits.Username)),
		Name:     strings.TrimSpace(string(w.Identity.Traits.Name)),
	}
	for _, a := range w.Identity.VerifiableAddresses {
		if a.Verified && a.Via == "email" && id.Email != "" && strings.EqualFold(a.Value, id.Email) {
			id.EmailVerified = true
		}
	}
	var meta struct {
		Role            looseString `json:"role"`
		LegacyCasdoorID looseString `json:"legacy_casdoor_id"`
	}
	if json.Unmarshal(w.Identity.MetadataPublic, &meta) == nil {
		id.Role = string(meta.Role)
		id.LegacyCasdoorID = strings.TrimSpace(string(meta.LegacyCasdoorID))
	}
	return Session{ID: w.ID, ExpiresAt: w.ExpiresAt, Identity: id}
}

func (c *Client) do(req *http.Request) (int, []byte, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return 0, nil, fmt.Errorf("%w: read response: %w", ErrUnavailable, err)
	}
	return resp.StatusCode, body, nil
}

func errorID(body []byte) string {
	var e struct {
		Error struct {
			ID string `json:"id"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	return e.Error.ID
}

// Registration errors.
var (
	// ErrRegistrationDisabled means the Kratos server does not allow sign-ups.
	ErrRegistrationDisabled = errors.New("kratos: registration is disabled")
	// ErrIdentityExists means the email or username is already registered.
	ErrIdentityExists = errors.New("kratos: identity exists")
	// ErrEmailInvalid means Kratos rejected the email address.
	ErrEmailInvalid = errors.New("kratos: invalid email")
	// ErrPasswordRejected means the password violates the Kratos policy.
	ErrPasswordRejected = errors.New("kratos: password rejected")
	// ErrRegistrationRejected covers any other validation failure.
	ErrRegistrationRejected = errors.New("kratos: registration rejected")
)

// Registration is a new password identity.
type Registration struct {
	Email    string
	Username string
	Name     string
	Password string
}

type flowResponse struct {
	ID string `json:"id"`
	UI struct {
		Messages []flowMessage `json:"messages"`
		Nodes    []struct {
			Attributes struct {
				Name string `json:"name"`
			} `json:"attributes"`
			Messages []flowMessage `json:"messages"`
		} `json:"nodes"`
	} `json:"ui"`
}

type flowMessage struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

// messageIdentifierTaken is Kratos's "an account with the same identifier exists already".
const messageIdentifierTaken = 4000007

// Register creates an identity through the registration flow for API clients
// and returns its id. No session is kept: the browser signs in on its own.
func (c *Client) Register(ctx context.Context, in Registration) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/self-service/registration/api", nil)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	req.Header.Set("Accept", "application/json")
	status, body, err := c.do(req)
	if err != nil {
		return "", err
	}
	if status == http.StatusBadRequest || status == http.StatusForbidden || status == http.StatusNotFound {
		return "", ErrRegistrationDisabled
	}
	var flow flowResponse
	if status != http.StatusOK || json.Unmarshal(body, &flow) != nil || flow.ID == "" {
		return "", fmt.Errorf("%w: registration flow status %d", ErrUnavailable, status)
	}

	traits := map[string]string{"email": in.Email, "username": in.Username}
	if in.Name != "" {
		traits["name"] = in.Name
	}
	payload, err := json.Marshal(map[string]any{"method": "password", "password": in.Password, "traits": traits})
	if err != nil {
		return "", fmt.Errorf("kratos: encode registration: %w", err)
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/self-service/registration?flow="+url.QueryEscape(flow.ID), bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	status, body, err = c.do(req)
	if err != nil {
		return "", err
	}
	switch status {
	case http.StatusOK:
	case http.StatusBadRequest:
		return "", registrationError(body)
	default:
		return "", fmt.Errorf("%w: registration status %d", ErrUnavailable, status)
	}
	var done struct {
		Identity struct {
			ID string `json:"id"`
		} `json:"identity"`
		SessionToken string `json:"session_token"`
	}
	if err := json.Unmarshal(body, &done); err != nil || done.Identity.ID == "" {
		return "", fmt.Errorf("%w: registration response without an identity", ErrUnavailable)
	}
	if done.SessionToken != "" {
		c.revokeToken(ctx, done.SessionToken)
	}
	return done.Identity.ID, nil
}

func registrationError(body []byte) error {
	var flow flowResponse
	_ = json.Unmarshal(body, &flow)
	for _, m := range flow.UI.Messages {
		if m.ID == messageIdentifierTaken {
			return ErrIdentityExists
		}
	}
	for _, n := range flow.UI.Nodes {
		for _, m := range n.Messages {
			if m.Type != "error" {
				continue
			}
			switch n.Attributes.Name {
			case "password":
				return ErrPasswordRejected
			case "traits.email":
				return ErrEmailInvalid
			}
		}
	}
	return ErrRegistrationRejected
}

// revokeToken ends the API session Kratos opens after a registration, best effort.
func (c *Client) revokeToken(ctx context.Context, token string) {
	payload, _ := json.Marshal(map[string]string{"session_token": token})
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.base+"/self-service/logout/api", bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	_, _, _ = c.do(req)
}

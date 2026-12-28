// SPDX-License-Identifier: AGPL-3.0-or-later

package amazon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

const (
	maxSmallBody = 1 << 20  // token and registration responses
	maxLargeBody = 32 << 20 // entitlement pages
)

var (
	// errUnauthorized marks a 401 or 403 from an authenticated endpoint.
	errUnauthorized = errors.New("amazon: unauthorized")
	// errRejected marks a 400 (bad code, revoked token, invalid value).
	errRejected = errors.New("amazon: request rejected")
)

// newPost builds a POST request with a JSON body.
func newPost(ctx context.Context, op, rawURL string, body any) (*http.Request, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, stores.Upstreamf(op, "bad request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(b))
	if err != nil {
		return nil, stores.Upstreamf(op, "bad request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	return req, nil
}

// postJSON POSTs body as JSON and decodes a 200 response into out. Errors
// never contain the URL, tokens or body text.
func (c *Connector) postJSON(ctx context.Context, op, rawURL string, headers http.Header, body any, limit int64, out any) error {
	req, err := newPost(ctx, op, rawURL, body)
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header[k] = v
	}
	return stores.DoJSON(c.hc, req, op, limit, map[int]error{
		http.StatusUnauthorized: errUnauthorized,
		http.StatusForbidden:    errUnauthorized,
		http.StatusBadRequest:   errRejected,
	}, out)
}

// postToken is postJSON for the token endpoint, where only the error body tells
// a bad token (errRejected) from any other refusal, such as a firewall page.
func (c *Connector) postToken(ctx context.Context, op, rawURL string, body, out any) error {
	req, err := newPost(ctx, op, rawURL, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.hc.Do(req) //nolint:gosec // G704: built from a fixed host
	if err != nil {
		return stores.RequestError(ctx, op)
	}
	defer resp.Body.Close()
	data, err := stores.ReadBody(resp.Body, maxSmallBody)
	if err != nil {
		return stores.RequestError(ctx, op)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		if json.Unmarshal(data, out) != nil {
			return stores.Upstreamf(op, "malformed response")
		}
		return nil
	case http.StatusTooManyRequests:
		return fmt.Errorf("%s: %w", op, stores.ErrRateLimited)
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		if badToken(data) {
			return errRejected
		}
	}
	return stores.UpstreamError(op, resp.StatusCode)
}

// badToken reports whether an error body names the token as the problem: the
// device was deregistered or the token revoked. Amazon sends the code as
// {"error": "..."} or {"response": {"error": {"code": "..."}}}.
func badToken(body []byte) bool {
	var flat struct {
		Error string `json:"error"`
	}
	var nested struct {
		Response struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		} `json:"response"`
	}
	_ = json.Unmarshal(body, &flat)
	_ = json.Unmarshal(body, &nested)
	for _, code := range []string{flat.Error, nested.Response.Error.Code} {
		switch strings.ToLower(strings.ReplaceAll(code, "_", "")) {
		case "invalidtoken", "invalidgrant", "invalidvalue", "unauthorized":
			return true
		}
	}
	return false
}

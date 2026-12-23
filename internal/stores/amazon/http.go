// SPDX-License-Identifier: AGPL-3.0-or-later

package amazon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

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

// postJSON POSTs body as JSON and decodes a 200 response into out. Errors
// never contain the URL, tokens or body text.
func (c *Connector) postJSON(ctx context.Context, op, rawURL string, headers http.Header, body any, limit int64, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return stores.Upstreamf(op, "bad request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(b))
	if err != nil {
		return stores.Upstreamf(op, "bad request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	for k, v := range headers {
		req.Header[k] = v
	}
	return stores.DoJSON(c.hc, req, op, limit, map[int]error{
		http.StatusUnauthorized: errUnauthorized,
		http.StatusForbidden:    errUnauthorized,
		http.StatusBadRequest:   errRejected,
	}, out)
}

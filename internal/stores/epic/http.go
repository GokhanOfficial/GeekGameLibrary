// SPDX-License-Identifier: AGPL-3.0-or-later

package epic

import (
	"context"
	"errors"
	"net/http"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

const (
	maxSmallBody = 1 << 20  // token and account responses
	maxLargeBody = 32 << 20 // library pages and catalog batches
)

// errUnauthorized marks a 401 from an authenticated endpoint. The library
// code maps it to ErrNeedsReauth after trying one token refresh.
var errUnauthorized = errors.New("epic: unauthorized")

// errNotFound marks a 404.
var errNotFound = errors.New("epic: not found")

// getJSON GETs rawURL, with a bearer token when there is one, and decodes the
// JSON body into out. Errors never contain the URL, token or body text.
func (c *Connector) getJSON(ctx context.Context, op, rawURL, bearer string, limit int64, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return stores.Upstreamf(op, "bad request")
	}
	req.Header.Set("User-Agent", userAgent)
	if bearer != "" {
		req.Header.Set("Authorization", "bearer "+bearer)
	}
	return stores.DoJSON(c.hc, req, op, limit, map[int]error{
		http.StatusUnauthorized: errUnauthorized,
		http.StatusNotFound:     errNotFound,
	}, out)
}

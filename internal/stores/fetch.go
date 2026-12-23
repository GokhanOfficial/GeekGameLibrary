// SPDX-License-Identifier: AGPL-3.0-or-later

package stores

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Upstreamf wraps ErrUpstream with a short, safe description.
func Upstreamf(op, msg string) error {
	return fmt.Errorf("%s: %s: %w", op, msg, ErrUpstream)
}

// RequestError reports a failed round trip without the request URL, which can
// carry an account id, or the transport error text.
func RequestError(ctx context.Context, op string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return Upstreamf(op, "request failed")
}

// ReadBody reads at most limit bytes and fails when the body is larger.
func ReadBody(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("response too large")
	}
	return b, nil
}

// DoJSON sends req and decodes a 200 answer of at most limit bytes into out
// (nil ignores the body). statuses names the errors of statuses that mean
// something to the caller. Errors never contain the URL, tokens or body text.
func DoJSON(hc *http.Client, req *http.Request, op string, limit int64, statuses map[int]error, out any) error {
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req) //nolint:gosec // G704: connectors build these URLs from fixed hosts
	if err != nil {
		return RequestError(req.Context(), op)
	}
	defer resp.Body.Close()

	if err := statuses[resp.StatusCode]; err != nil {
		return err
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusTooManyRequests:
		return fmt.Errorf("%s: %w", op, ErrRateLimited)
	default:
		return UpstreamError(op, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	body, err := ReadBody(resp.Body, limit)
	if err != nil {
		return RequestError(req.Context(), op)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return Upstreamf(op, "malformed response")
	}
	return nil
}

// ImageURL turns protocol-relative and http artwork URLs into https and
// returns "" for anything that is not an absolute https URL.
func ImageURL(s string) string {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return ""
	case strings.HasPrefix(s, "//"):
		s = "https:" + s
	case strings.HasPrefix(s, "http://"):
		s = "https://" + strings.TrimPrefix(s, "http://")
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return s
}

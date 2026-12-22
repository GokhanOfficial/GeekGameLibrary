// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
)

func TestFailRequestMapsRateLimitTo429WithRetryAfter(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/_auth/self-service/login", nil)
	failRequest(slog.New(slog.NewTextHandler(io.Discard, nil)), rec, req, fmt.Errorf("wrapped: %w", &auth.RateLimitedError{RetryAfter: 90 * time.Second}))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "90" {
		t.Fatalf("got %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if body := rec.Body.String(); !strings.Contains(body, `"rate_limited"`) || strings.Contains(body, "wrapped") {
		t.Fatalf("body = %s", body)
	}
}

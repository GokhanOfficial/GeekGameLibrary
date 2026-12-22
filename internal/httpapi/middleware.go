// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

// contentSecurityPolicy fits the bundled SPA: same-origin scripts, styles and
// images (the image proxy is same-origin), inline style attributes for UI
// primitives, and no framing. kratosOrigin is the only other origin scripts may
// talk to; it is empty when Kratos is proxied on this origin.
func contentSecurityPolicy(kratosOrigin string) string {
	connect := "connect-src 'self'"
	if kratosOrigin != "" {
		connect += " " + kratosOrigin
	}
	return "default-src 'self'; " +
		"script-src 'self'; " +
		"style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob:; " +
		"font-src 'self'; " +
		connect + "; " +
		"object-src 'none'; " +
		"base-uri 'self'; " +
		"form-action 'self'; " +
		"frame-ancestors 'none'"
}

func securityHeaders(hsts bool, csp string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if hsts {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// statusRecorder captures the response status and size for logging.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// logPath is the request path as it may appear in logs. An invite token is a
// credential, so whatever follows /invite/ (the link people open) or /invites/
// (the API) is replaced; numeric invite ids of the management routes stay.
func logPath(r *http.Request) string {
	segments := strings.Split(r.URL.Path, "/")
	for i, segment := range segments[:len(segments)-1] {
		if !strings.EqualFold(segment, "invite") && !strings.EqualFold(segment, "invites") {
			continue
		}
		rest := segments[i+1:]
		if _, err := strconv.ParseUint(rest[0], 10, 63); err == nil || len(rest) == 1 && rest[0] == "" {
			continue
		}
		out := strings.Join(segments[:i+1], "/") + "/<redacted>"
		if len(rest) == 2 && (rest[1] == "signup" || rest[1] == "accept") {
			out += "/" + rest[1]
		}
		return out
	}
	return r.URL.Path
}

func logRequests(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		level := slog.LevelInfo
		if r.URL.Path == "/healthz" && rec.status < 500 {
			level = slog.LevelDebug // container health checks are noisy
		}
		log.LogAttrs(r.Context(), level, "request",
			slog.String("method", r.Method),
			slog.String("path", logPath(r)),
			slog.Int("status", rec.status),
			slog.Int64("bytes", rec.bytes),
			slog.Duration("duration", time.Since(start)),
		)
	})
}

// recoverPanics turns a handler panic into a generic 500 without leaking
// details to the client.
func recoverPanics(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				if rec == http.ErrAbortHandler { //nolint:errorlint // sentinel compared by identity per net/http docs
					panic(rec)
				}
				log.ErrorContext(r.Context(), "panic in handler",
					slog.Any("panic", rec),
					slog.String("stack", string(debug.Stack())),
				)
				WriteError(w, http.StatusInternalServerError, "internal", "Internal server error.")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

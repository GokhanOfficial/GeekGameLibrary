// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
)

const (
	kratosProxyTimeout = 15 * time.Second
	kratosProxyMaxBody = 64 << 10
)

// kratosProxy serves the bundled Kratos on the app's own origin (for example
// under /_auth), so the browser needs no CORS and no second hostname. Only the
// self-service calls the SPA makes are let through:
//   - registration is not, because accounts come from invite links (D1, D8) and
//     the invite endpoint registers them itself;
//   - the Kratos admin API listens on another port and is never reachable here.
//
// Kratos has no brute-force protection of its own, so failed sign-ins count
// against the login limiter.
type kratosProxy struct {
	prefix   string
	proxy    *httputil.ReverseProxy
	limiter  *auth.LoginLimiter
	clientIP *auth.ClientIP
	log      *slog.Logger
}

type attemptKey struct{}

func newKratosProxy(d Deps, prefix string) http.Handler {
	p := &kratosProxy{prefix: prefix, limiter: d.LoginLimiter, clientIP: d.ClientIP, log: d.Log}
	target, err := url.Parse(d.Kratos.InternalURL)
	if err != nil { // config validates it; stay closed if it ever is not
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { p.unavailable(w) })
	}
	scheme := "http"
	if u, err := url.Parse(d.BaseURL); err == nil && u.Scheme != "" {
		scheme = u.Scheme
	}
	p.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Path = strings.TrimPrefix(pr.In.URL.Path, prefix)
			pr.Out.URL.RawPath = ""
			pr.SetURL(target)
			pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
			pr.Out.Header.Set("X-Forwarded-Proto", scheme)
			pr.Out.Header.Set("X-Forwarded-For", p.clientIP.Resolve(pr.In))
			// Kratos redirects browsers instead of answering with a status,
			// which would hide failed logins from the limiter.
			pr.Out.Header.Set("Accept", "application/json")
			keepKratosCookies(pr.Out)
		},
		ModifyResponse: func(resp *http.Response) error {
			settleAttempt(resp.Request.Context(), resp.StatusCode)
			// One origin serves both, so Kratos has no CORS policy to announce.
			for name := range resp.Header {
				if strings.HasPrefix(name, "Access-Control-") {
					resp.Header.Del(name)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if !errors.Is(err, context.Canceled) {
				p.log.WarnContext(r.Context(), "kratos proxy failed", "path", logPath(r), "err", err)
			}
			p.unavailable(w)
		},
		ErrorLog: slog.NewLogLogger(d.Log.Handler(), slog.LevelWarn),
	}
	return p
}

func (p *kratosProxy) unavailable(w http.ResponseWriter) {
	WriteError(w, http.StatusServiceUnavailable, "auth_unavailable", "The sign-in service is not reachable. Try again in a moment.")
}

// kratosRouteAllowed lists what the SPA needs: login, settings and logout
// flows, and the user's own sessions.
func kratosRouteAllowed(method, path string) bool {
	switch method {
	case http.MethodGet:
		switch path {
		case "/self-service/login/browser", "/self-service/login/flows",
			"/self-service/settings/browser", "/self-service/settings/flows",
			"/self-service/logout/browser", "/self-service/logout",
			"/self-service/errors", "/sessions", "/sessions/whoami":
			return true
		}
	case http.MethodPost:
		return path == "/self-service/login" || path == "/self-service/settings"
	case http.MethodDelete:
		id, ok := strings.CutPrefix(path, "/sessions/")
		return path == "/sessions" || ok && id != "" && !strings.ContainsAny(id, "/.%")
	}
	return false
}

func (p *kratosProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, p.prefix)
	if !kratosRouteAllowed(r.Method, path) {
		apiNotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), kratosProxyTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	if r.Method == http.MethodPost {
		body, ok := readJSONBody(w, r)
		if !ok {
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		if path == "/self-service/login" {
			name, ok := loginLimitName(body)
			if !ok {
				WriteError(w, http.StatusBadRequest, "invalid_json", "The request body is not a valid sign-in request.")
				return
			}
			att, retry, ok := p.limiter.Begin(p.clientIP.Resolve(r), name)
			if !ok {
				failRequest(p.log, w, r, &auth.RateLimitedError{RetryAfter: retry})
				return
			}
			defer att.Release() // no-op once settled by the response
			r = r.WithContext(context.WithValue(ctx, attemptKey{}, att))
		}
	}
	p.proxy.ServeHTTP(w, r)
}

// readJSONBody buffers a small JSON body. Forms are refused: the SPA never
// sends them, and they would slip past the limiter's look at the identifier.
func readJSONBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || ct != "application/json" {
		WriteError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json.")
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, kratosProxyMaxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			WriteError(w, http.StatusRequestEntityTooLarge, "body_too_large", "The request body is too large.")
		} else {
			WriteError(w, http.StatusBadRequest, "invalid_json", "The request body could not be read.")
		}
		return nil, false
	}
	return body, true
}

// loginLimitName picks the limiter bucket of a login submission: the
// identifier for passwords (password_identifier is Kratos's older name for it),
// one shared bucket per client for everything else (second-factor codes above
// all). '#' cannot occur in a username.
//
// Kratos ignores the case of keys and lets the last copy win, so another
// spelling, a repeated key or both names at once could name a user the limiter
// does not see. Such a body, like one that is not a single JSON object, is
// refused (false).
func loginLimitName(body []byte) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return "", false
	}
	in := map[string]any{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return "", false
		}
		key, _ := t.(string)
		var value any
		if err := dec.Decode(&value); err != nil {
			return "", false
		}
		for _, name := range []string{"method", "identifier", "password_identifier"} {
			if !strings.EqualFold(key, name) {
				continue
			}
			if _, seen := in[name]; seen || key != name {
				return "", false
			}
			in[name] = value
		}
	}
	if _, err := dec.Token(); err != nil { // the closing brace
		return "", false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", false
	}
	_, current := in["identifier"]
	_, older := in["password_identifier"]
	if current && older {
		return "", false
	}
	if in["method"] == "password" {
		for _, name := range []string{"identifier", "password_identifier"} {
			if id, _ := in[name].(string); id != "" {
				return id, true
			}
		}
	}
	return "#other", true
}

// settleAttempt records the outcome of a login submission. A 422 asks for
// another step and proves nothing about the password, so it keeps the earlier
// failures. A redirect is never an answer to a JSON client; it counts as a
// failure.
func settleAttempt(ctx context.Context, status int) {
	att, ok := ctx.Value(attemptKey{}).(*auth.Attempt)
	if !ok {
		return
	}
	switch {
	case status == http.StatusOK:
		att.Succeed()
	case status == http.StatusBadRequest, status == http.StatusUnauthorized, status >= 300 && status < 400:
		att.Fail()
	default:
		att.Release()
	}
}

// keepKratosCookies drops every cookie Kratos did not set itself.
func keepKratosCookies(r *http.Request) {
	cookies := r.Cookies()
	r.Header.Del("Cookie")
	for _, c := range cookies {
		if c.Name == kratos.SessionCookie || strings.HasPrefix(c.Name, "csrf_token_") || strings.HasPrefix(c.Name, "ory_kratos_") {
			r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value}) //nolint:gosec // G124: request cookie, attributes do not apply
		}
	}
}

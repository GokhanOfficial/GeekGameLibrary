// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/httpjson"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
)

// CSRFHeader carries the token the SPA reads from /auth/me.
const CSRFHeader = "X-CSRF-Token"

// SessionResolver turns a Kratos session cookie value into a session.
// kratos.Validator implements it.
type SessionResolver interface {
	Session(ctx context.Context, cookie string) (kratos.Session, error)
	Invalidate(sessionID string)
}

// SessionOptions configure Sessions.
type SessionOptions struct {
	// TrustedOrigins are extra origins (scheme://host[:port]) allowed on
	// unsafe requests, typically the GGL_BASE_URL origin.
	TrustedOrigins []string
	Log            *slog.Logger
}

// Sessions authenticates requests against Kratos. The app keeps no session of
// its own: the ory_kratos_session cookie is the session. The CSRF token is
// HMAC-SHA256(csrfKey, Kratos session id), so it needs no storage and changes
// with every session.
type Sessions struct {
	svc     *Service
	kratos  SessionResolver
	csrfKey []byte
	cop     *http.CrossOriginProtection
	log     *slog.Logger
}

// NewSessions returns a session authenticator. csrfKey is the HKDF "csrf" subkey.
func NewSessions(svc *Service, resolver SessionResolver, csrfKey []byte, opts SessionOptions) *Sessions {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	cop := http.NewCrossOriginProtection()
	for _, o := range opts.TrustedOrigins {
		if err := cop.AddTrustedOrigin(o); err != nil {
			log.Warn("ignoring invalid trusted origin", "origin", o)
		}
	}
	return &Sessions{svc: svc, kratos: resolver, csrfKey: csrfKey, cop: cop, log: log}
}

// Middleware authenticates API requests:
//   - unsafe methods from a cross-origin browser context are rejected (403
//     cross_origin) using Sec-Fetch-Site / Origin;
//   - an active Kratos session puts the Principal into the context. The admin
//     role is decided from the identity on every request, never from the
//     database;
//   - a session that cannot be used (second factor missing, account disabled,
//     Kratos unreachable) leaves the request anonymous but records why, so
//     RequireUser can answer precisely;
//   - with a session, unsafe methods also need X-CSRF-Token equal to the
//     session's CSRF token (403 csrf_invalid).
func (s *Sessions) Middleware(next http.Handler) http.Handler {
	return s.CrossOrigin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		c, err := r.Cookie(kratos.SessionCookie)
		if err != nil || c.Value == "" {
			next.ServeHTTP(w, r)
			return
		}
		v, err := s.authenticate(ctx, c.Value)
		if err != nil {
			s.log.ErrorContext(ctx, "session lookup failed", "err", err)
			httpjson.Error(w, http.StatusInternalServerError, "internal", "Internal server error.")
			return
		}
		if v.ok && !isSafeMethod(r.Method) && !validCSRF(r.Header.Get(CSRFHeader), v.csrf) {
			httpjson.Error(w, http.StatusForbidden, "csrf_invalid", "Missing or invalid CSRF token. Reload the page and try again.")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, ctxKey{}, v)))
	}))
}

// CrossOrigin rejects unsafe cross-origin browser requests.
func (s *Sessions) CrossOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isSafeMethod(r.Method) {
			if err := s.cop.Check(r); err != nil {
				httpjson.Error(w, http.StatusForbidden, "cross_origin", "Cross-origin requests are not allowed.")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// authenticate resolves a cookie value. The error is only for internal
// failures; every expected outcome is part of the returned value.
func (s *Sessions) authenticate(ctx context.Context, cookie string) (ctxValue, error) {
	sess, err := s.kratos.Session(ctx, cookie)
	switch {
	case errors.Is(err, kratos.ErrNoSession):
		return ctxValue{}, nil
	case errors.Is(err, kratos.ErrSecondFactorRequired):
		return ctxValue{denied: denySecondFactor}, nil
	case errors.Is(err, context.Canceled):
		return ctxValue{denied: denyUnavailable}, nil // the client is gone
	case err != nil:
		s.log.WarnContext(ctx, "kratos session check failed", "err", err)
		return ctxValue{denied: denyUnavailable}, nil
	}
	v := ctxValue{sessionID: sess.ID}
	u, err := s.svc.ResolveIdentity(ctx, sess.Identity)
	switch {
	case errors.Is(err, ErrAccountDisabled):
		v.denied = denyDisabled
		return v, nil
	case errors.Is(err, ErrLinkAmbiguous):
		v.denied = denyAmbiguous
		return v, nil
	case err != nil:
		return ctxValue{}, err
	}
	v.ok = true
	v.p = Principal{UserID: u.ID, Role: u.Role}
	v.csrf = s.csrfToken(sess.ID)
	return v, nil
}

// Forget drops the request's session from the cache, so it stops working here
// at once. Kratos itself ends the session: the browser runs its logout flow.
func (s *Sessions) Forget(ctx context.Context) {
	if v, _ := ctx.Value(ctxKey{}).(ctxValue); v.sessionID != "" {
		s.kratos.Invalidate(v.sessionID)
	}
}

func (s *Sessions) csrfToken(sessionID string) string {
	m := hmac.New(sha256.New, s.csrfKey)
	m.Write([]byte(sessionID))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func validCSRF(got, want string) bool {
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func isSafeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

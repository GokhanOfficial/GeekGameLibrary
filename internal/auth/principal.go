// SPDX-License-Identifier: AGPL-3.0-or-later

// Package auth maps Ory Kratos sessions to local users (D34) and implements
// the account operations around them (linking, profile updates), CSRF
// protection and login rate limiting. It never sees or stores a credential.
//
// Request flow: Sessions.Middleware runs on every API request. It rejects
// cross-origin unsafe requests, resolves the ory_kratos_session cookie to a
// Principal stored in the request context, and requires a valid X-CSRF-Token
// on unsafe methods when a session is present. RequireUser and RequireAdmin
// then gate individual handlers; handlers read the caller with PrincipalFrom.
package auth

import (
	"context"
	"net/http"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/httpjson"
)

// Instance roles.
const (
	RoleAdmin = "admin"
	RoleUser  = "user"
)

// Principal is the authenticated caller of a request.
type Principal struct {
	UserID int64
	Role   string
}

// IsAdmin reports whether the caller has the instance admin role.
func (p Principal) IsAdmin() bool { return p.Role == RoleAdmin }

type ctxKey struct{}

type ctxValue struct {
	p    Principal
	ok   bool // p is set
	csrf string
	// sessionID is the Kratos session id, also for sessions that are denied.
	sessionID string
	denied    *denial
}

// denial says why a request with a session cookie is not signed in.
type denial struct {
	status        int
	code, message string
}

var (
	denySecondFactor = &denial{http.StatusForbidden, "second_factor_required", "Confirm the sign-in with your second factor."}
	denyDisabled     = &denial{http.StatusForbidden, "account_disabled", "This account is disabled."}
	denyAmbiguous    = &denial{http.StatusForbidden, "account_link_conflict", "Several existing accounts match this sign-in. Ask the administrator to link yours."}
	denyUnavailable  = &denial{http.StatusServiceUnavailable, "auth_unavailable", "The sign-in service is not reachable. Try again in a moment."}
	denyAnonymous    = &denial{http.StatusUnauthorized, "unauthenticated", "Sign in to continue."}
)

// PrincipalFrom returns the authenticated caller, if any.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	v, _ := ctx.Value(ctxKey{}).(ctxValue)
	return v.p, v.ok
}

// CSRFTokenFrom returns the CSRF token bound to the request's session, or "".
func CSRFTokenFrom(ctx context.Context) string {
	v, _ := ctx.Value(ctxKey{}).(ctxValue)
	return v.csrf
}

// ContextWithPrincipal returns ctx carrying p. Production code gets the
// principal from Sessions.Middleware; this exists for handler tests.
func ContextWithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, ctxValue{p: p, ok: true})
}

func deny(w http.ResponseWriter, r *http.Request) {
	v, _ := r.Context().Value(ctxKey{}).(ctxValue)
	d := v.denied
	if d == nil {
		d = denyAnonymous
	}
	httpjson.Error(w, d.status, d.code, d.message)
}

// RequireUser rejects requests without a usable session: 401 when there is
// none, otherwise the reason it cannot be used.
func RequireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := PrincipalFrom(r.Context()); !ok {
			deny(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireAdmin rejects requests like RequireUser, and non-admins with 403.
func RequireAdmin(next http.Handler) http.Handler {
	return RequireUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, _ := PrincipalFrom(r.Context()); !p.IsAdmin() {
			httpjson.Error(w, http.StatusForbidden, "forbidden", "You do not have permission to do this.")
			return
		}
		next.ServeHTTP(w, r)
	}))
}

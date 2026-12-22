// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos/kratostest"
)

type answer struct {
	status int
	code   string
	p      Principal
	csrf   string
}

// do sends a request with the session cookie through the middleware to a
// handler behind RequireUser or RequireAdmin.
func (f *fixture) do(t *testing.T, method, cookie string, admin bool, hdr ...string) answer {
	t.Helper()
	var out answer
	h := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out.p, _ = PrincipalFrom(r.Context())
		out.csrf = CSRFTokenFrom(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	if admin {
		h = RequireAdmin(h)
	} else {
		h = RequireUser(h)
	}
	req := httptest.NewRequest(method, "http://ggl.example.com/api/v1/x", nil)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: kratos.SessionCookie, Value: cookie})
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	f.sessions.Middleware(h).ServeHTTP(rec, req)
	out.status = rec.Code
	var body struct {
		Error struct{ Code string } `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	out.code = body.Error.Code
	return out
}

func TestMiddlewareAuthenticatesActiveSessions(t *testing.T) {
	f := newFixture(t)
	cookie := f.kratos.SignIn(f.kratos.AddIdentity(kratostest.Identity{Username: "alice", Email: "alice@example.com"}))
	got := f.do(t, "GET", cookie, false)
	if got.status != 204 || got.p.UserID == 0 || got.p.Role != RoleUser || got.csrf == "" {
		t.Fatalf("active session = %+v", got)
	}
	if a := f.do(t, "GET", "", false); a.status != 401 || a.code != "unauthenticated" {
		t.Fatalf("no cookie = %+v", a)
	}
	if a := f.do(t, "GET", "bogus", false); a.status != 401 || a.code != "unauthenticated" {
		t.Fatalf("unknown cookie = %+v", a)
	}
	inactive := f.kratos.SignIn(f.kratos.AddIdentity(kratostest.Identity{Username: "bob"}))
	f.kratos.Revoke(inactive)
	if a := f.do(t, "GET", inactive, false); a.status != 401 || a.code != "unauthenticated" {
		t.Fatalf("inactive session = %+v", a)
	}
}

func TestMiddlewareAdminIsFailClosed(t *testing.T) {
	f := newFixtureWithAdmins(t, AdminPolicy{Emails: []string{"ops@example.com"}})
	for name, tc := range map[string]struct {
		id     kratostest.Identity
		status int
	}{
		"no metadata":      {kratostest.Identity{Username: "u1", Email: "u1@example.com", Verified: true}, 403},
		"role user":        {kratostest.Identity{Username: "u2", Metadata: map[string]any{"role": "user"}}, 403},
		"role not text":    {kratostest.Identity{Username: "u3", Metadata: map[string]any{"role": map[string]any{"admin": true}}}, 403},
		"unverified email": {kratostest.Identity{Username: "u4", Email: "ops@example.com"}, 403},
		"role admin":       {kratostest.Identity{Username: "u5", Metadata: map[string]any{"role": "admin"}}, 204},
		"listed email":     {kratostest.Identity{Username: "u6", Email: "OPS@example.com", Verified: true}, 204},
	} {
		got := f.do(t, "GET", f.kratos.SignIn(f.kratos.AddIdentity(tc.id)), true)
		if got.status != tc.status {
			t.Errorf("%s = %+v, want %d", name, got, tc.status)
		}
	}
	// A stored admin role alone is worth nothing.
	stale := f.kratos.AddIdentity(kratostest.Identity{Username: "u7"})
	cookie := f.kratos.SignIn(stale)
	uid := f.do(t, "GET", cookie, false).p.UserID
	if _, err := f.db.Exec(`UPDATE users SET role = 'admin' WHERE id = ?`, uid); err != nil {
		t.Fatal(err)
	}
	if got := f.do(t, "GET", cookie, true); got.status != 403 {
		t.Fatalf("role from the database only = %+v", got)
	}
}

func TestMiddlewareCSRFAndOrigin(t *testing.T) {
	f := newFixture(t)
	id := f.kratos.AddIdentity(kratostest.Identity{Username: "alice", Metadata: map[string]any{"role": "admin"}})
	a, b := f.kratos.SignIn(id), f.kratos.SignIn(id)
	tokA, tokB := f.do(t, "GET", a, false).csrf, f.do(t, "GET", b, false).csrf
	if tokA == tokB {
		t.Fatal("CSRF token is not bound to the session")
	}
	for _, tc := range []struct {
		name string
		hdr  []string
		want int
		code string
	}{
		{"no token", nil, 403, "csrf_invalid"},
		{"other session's token", []string{CSRFHeader, tokB}, 403, "csrf_invalid"},
		{"foreign origin", []string{CSRFHeader, tokA, "Origin", "https://evil.example.net"}, 403, "cross_origin"},
		{"cross-site fetch", []string{CSRFHeader, tokA, "Sec-Fetch-Site", "cross-site"}, 403, "cross_origin"},
		{"right token and origin", []string{CSRFHeader, tokA, "Origin", "http://ggl.example.com"}, 204, ""},
	} {
		if got := f.do(t, "POST", a, true, tc.hdr...); got.status != tc.want || got.code != tc.code {
			t.Errorf("%s = %+v, want %d %s", tc.name, got, tc.want, tc.code)
		}
	}
}

func TestForgetEndsTheSessionAtOnce(t *testing.T) {
	f := newFixture(t)
	id := f.kratos.AddIdentity(kratostest.Identity{Username: "alice"})
	cookie, other := f.kratos.SignIn(id), f.kratos.SignIn(id)
	f.do(t, "GET", other, false)
	if got := f.do(t, "GET", cookie, false); got.status != 204 {
		t.Fatalf("before logout = %+v", got)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: kratos.SessionCookie, Value: cookie})
	f.sessions.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		f.sessions.Forget(r.Context())
	})).ServeHTTP(httptest.NewRecorder(), req)
	// Kratos still calls the session active; it must be refused here anyway.
	if got := f.do(t, "GET", cookie, false); got.status != 401 {
		t.Fatalf("after logout = %+v", got)
	}
	if got := f.do(t, "GET", other, false); got.status != 204 {
		t.Fatalf("other session = %+v", got)
	}
}

func TestDisabledUserIsRefusedOnTheNextRequest(t *testing.T) {
	f := newFixture(t)
	cookie := f.kratos.SignIn(f.kratos.AddIdentity(kratostest.Identity{Username: "alice", Metadata: map[string]any{"role": "admin"}}))
	uid := f.do(t, "GET", cookie, false).p.UserID
	if _, err := f.db.Exec(`UPDATE users SET disabled_at = 1 WHERE id = ?`, uid); err != nil {
		t.Fatal(err)
	}
	for _, admin := range []bool{false, true} {
		if got := f.do(t, "GET", cookie, admin); got.status != 403 || got.code != "account_disabled" {
			t.Fatalf("disabled (admin=%v) = %+v", admin, got)
		}
	}
}

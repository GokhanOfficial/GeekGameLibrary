// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos/kratostest"
)

func TestSignInAndLogout(t *testing.T) {
	w := newWorld(t)
	c := newClient(t, w.srv)
	st, body, _ := c.call("GET", "/api/v1/auth/me", nil)
	if st != 401 || errCode(body) != "unauthenticated" {
		t.Fatalf("anonymous me = %d %v", st, body)
	}
	if st, body, _ = c.signIn("admin", testPassword); st != 200 {
		t.Fatalf("sign in = %d %v", st, body)
	}
	st, body, _ = c.call("GET", "/api/v1/auth/me", nil)
	user, _ := body["user"].(map[string]any)
	if st != 200 || user["username"] != "admin" || user["role"] != "admin" || body["csrfToken"] == "" {
		t.Fatalf("me = %d %v", st, body)
	}
	if other := w.admin.csrfToken(); other == body["csrfToken"] {
		t.Fatal("two sessions share a CSRF token")
	}

	// Unsafe requests without the token, or with another session's, are refused.
	for _, tok := range []string{"", w.admin.csrfToken()} {
		st, body, _ = c.call("POST", "/api/v1/auth/logout", nil, auth.CSRFHeader, tok)
		if st != 403 || errCode(body) != "csrf_invalid" {
			t.Fatalf("logout with token %q = %d %v", tok, st, body)
		}
	}

	// Logging out works at once, although the whoami answer is still cached and
	// Kratos has not ended the session yet.
	if st, _, _ = c.call("POST", "/api/v1/auth/logout", nil); st != 204 {
		t.Fatalf("logout = %d", st)
	}
	if st, _, _ = c.call("GET", "/api/v1/auth/me", nil); st != 401 {
		t.Fatalf("me after logout = %d", st)
	}
	if st, _, _ = w.admin.call("GET", "/api/v1/auth/me", nil); st != 200 {
		t.Fatalf("another session of the same user = %d, want untouched", st)
	}
	if st, _, _ = c.call("GET", "/_auth/self-service/logout?token=t", nil); st != 204 || c.cookie(kratos.SessionCookie) != "" {
		t.Fatalf("kratos logout = %d, cookie %q", st, c.cookie(kratos.SessionCookie))
	}
}

func TestSessionStatesHaveTheirOwnCodes(t *testing.T) {
	k := kratostest.New(t)
	srv, _ := newTestServerOpts(t, testDist, "", testOpts{kratos: k})
	bob := k.AddIdentity(kratostest.Identity{Username: "bob", Email: "bob@example.com"})

	get := func(cookie string) (int, string) {
		t.Helper()
		c := newClient(t, srv)
		c.useSession(cookie)
		st, body, _ := c.call("GET", "/api/v1/auth/me", nil)
		return st, errCode(body)
	}
	if st, code := get("no-such-session"); st != 401 || code != "unauthenticated" {
		t.Fatalf("unknown session = %d %s", st, code)
	}
	inactive := k.SignIn(bob)
	k.Revoke(inactive)
	if st, code := get(inactive); st != 401 || code != "unauthenticated" {
		t.Fatalf("inactive session = %d %s", st, code)
	}
	half := k.SignIn(bob)
	k.UpdateSession(half, func(s *kratostest.Session) { s.NeedsSecondFactor = true })
	if st, code := get(half); st != 403 || code != "second_factor_required" {
		t.Fatalf("first factor only = %d %s", st, code)
	}
	good := k.SignIn(bob)
	k.SetDown(true)
	if st, code := get(good); st != 503 || code != "auth_unavailable" {
		t.Fatalf("kratos down = %d %s, want 503 so nobody is signed out", st, code)
	}
	k.SetDown(false)
	if st, _ := get(good); st != 200 {
		t.Fatalf("kratos back = %d", st)
	}
	off := k.AddIdentity(kratostest.Identity{Username: "off", Email: "off@example.com", State: "inactive"})
	if st, code := get(k.SignIn(off)); st != 401 || code != "unauthenticated" {
		t.Fatalf("inactive identity = %d %s", st, code)
	}
}

func TestAuthConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		opts       testOpts
		url        string
		portal     any
		signup     bool
		connectSrc string
	}{
		"bundled": {testOpts{}, "/_auth", nil, true, "connect-src 'self';"},
		"central": {testOpts{central: true, portalURL: "https://auth.example.com/settings"}, "https://id.example.com", "https://auth.example.com/settings", false, "connect-src 'self' https://id.example.com;"},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := newTestServerOpts(t, testDist, "", tc.opts)
			st, body, hdr := newClient(t, srv).call("GET", "/api/v1/auth/config", nil)
			if st != 200 || body["kratosPublicUrl"] != tc.url || body["portalSettingsUrl"] != tc.portal || body["inviteSignup"] != tc.signup {
				t.Fatalf("config = %d %v", st, body)
			}
			if hdr.Get("Cache-Control") != "no-store" {
				t.Fatalf("Cache-Control = %q", hdr.Get("Cache-Control"))
			}
			if strings.Contains(toJSON(body), "127.0.0.1") {
				t.Fatalf("internal URL leaked: %v", body)
			}
			resp, _ := get(t, srv.URL+"/")
			if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, tc.connectSrc) {
				t.Fatalf("CSP = %q, want %q", csp, tc.connectSrc)
			}
		})
	}
}

func TestRemovedAuthRoutesAreGone(t *testing.T) {
	w := newWorld(t)
	for _, r := range [][2]string{
		{"GET", "/api/v1/setup/status"}, {"POST", "/api/v1/setup"}, {"POST", "/api/v1/auth/login"},
		{"POST", "/api/v1/auth/password"}, {"GET", "/api/v1/auth/sessions"},
		{"GET", "/api/v1/auth/oidc/login"}, {"GET", "/api/v1/auth/oidc/callback"},
	} {
		if st, _, _ := w.admin.call(r[0], r[1], nil); st != 404 {
			t.Errorf("%s %s = %d, want 404", r[0], r[1], st)
		}
	}
}

func TestCrossOriginRequestsRejected(t *testing.T) {
	w := newWorld(t)
	c := newClient(t, w.srv)
	login := map[string]string{"method": "password", "identifier": "admin", "password": testPassword}
	for _, h := range [][2]string{{"Sec-Fetch-Site", "cross-site"}, {"Origin", "https://evil.example.net"}} {
		st, body, _ := c.call("POST", "/_auth/self-service/login?flow=f", login, h[0], h[1])
		if st != 403 || errCode(body) != "cross_origin" {
			t.Fatalf("login with %s = %d %v", h[0], st, body)
		}
		// Admin mutations need the right origin even with a valid CSRF token.
		st, body, _ = w.admin.call("POST", "/api/v1/admin/invites", map[string]int{"maxUses": 1, "expiresInHours": 1}, h[0], h[1])
		if st != 403 || errCode(body) != "cross_origin" {
			t.Fatalf("admin mutation with %s = %d %v", h[0], st, body)
		}
	}
}

func TestSessionCookieIsNeverSetByTheApp(t *testing.T) {
	w := newWorld(t)
	_, _, hdr := w.admin.call("PATCH", "/api/v1/me", map[string]string{"theme": "dark"})
	if c := (&http.Response{Header: hdr}).Cookies(); len(c) != 0 {
		t.Fatalf("app set cookies: %v", c)
	}
}

func TestPatchMe(t *testing.T) {
	c := newWorld(t).admin

	st, body, _ := c.call("PATCH", "/api/v1/me", map[string]any{"displayName": "Boss", "locale": "tr", "theme": "dark", "avatarHue": 120})
	u, _ := body["user"].(map[string]any)
	if st != 200 || u["displayName"] != "Boss" || u["locale"] != "tr" || u["theme"] != "dark" || u["avatarHue"] != float64(120) || u["hideObscure"] != false {
		t.Fatalf("patch = %d %v", st, body)
	}
	st, body, _ = c.call("PATCH", "/api/v1/me", map[string]any{"hideObscure": true})
	u, _ = body["user"].(map[string]any)
	if st != 200 || u["hideObscure"] != true || u["displayName"] != "Boss" {
		t.Fatalf("enable hideObscure = %d %v", st, body)
	}
	st, body, _ = c.call("GET", "/api/v1/auth/me", nil)
	u, _ = body["user"].(map[string]any)
	if st != 200 || u["hideObscure"] != true {
		t.Fatalf("persisted hideObscure = %d %v", st, body)
	}
	st, body, _ = c.call("PATCH", "/api/v1/me", map[string]any{"hideObscure": false})
	u, _ = body["user"].(map[string]any)
	if st != 200 || u["hideObscure"] != false {
		t.Fatalf("disable hideObscure = %d %v", st, body)
	}
	st, body, _ = c.call("PATCH", "/api/v1/me", `{"locale":null}`)
	u, _ = body["user"].(map[string]any)
	if st != 200 || u["locale"] != nil || u["theme"] != "dark" {
		t.Fatalf("clear locale = %d %v", st, body)
	}
	cases := []struct {
		body any
		code string
		st   int
	}{
		{map[string]any{"role": "admin"}, "unknown_field", 400},
		{map[string]any{"locale": "de"}, "locale_invalid", 400},
		{map[string]any{"avatarHue": 400}, "avatar_hue_invalid", 400},
		{`{"displayName":`, "invalid_json", 400},
		{`{"displayName":"` + strings.Repeat("x", 70000) + `"}`, "body_too_large", 413},
	}
	for i, tc := range cases {
		st, body, _ := c.call("PATCH", "/api/v1/me", tc.body)
		if st != tc.st || errCode(body) != tc.code {
			t.Errorf("case %d = %d %v", i, st, body)
		}
	}
	st, body, _ = c.call("PATCH", "/api/v1/me", `{}`, "Content-Type", "text/plain")
	if st != 415 {
		t.Fatalf("text/plain = %d %v", st, body)
	}
}

func TestDisplayNameInvalidCharacters(t *testing.T) {
	w := newWorld(t)
	for _, r := range []rune{'\u202e', '\u200b', '\u2028', '\u2029'} {
		st, body, _ := w.admin.call("PATCH", "/api/v1/me", map[string]string{"displayName": "a" + string(r) + "b"})
		if st != 400 || errCode(body) != "display_name_chars" {
			t.Errorf("%U: %d %v", r, st, body)
		}
	}
}

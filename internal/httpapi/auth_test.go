// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
)

type client struct {
	t    *testing.T
	base string
	hc   *http.Client
}

func newClient(t *testing.T, srv *httptest.Server) *client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	return &client{t: t, base: srv.URL, hc: &http.Client{Jar: jar}}
}

func (c *client) cookie(name string) string {
	u, _ := url.Parse(c.base)
	for _, ck := range c.hc.Jar.Cookies(u) {
		if ck.Name == name {
			return ck.Value
		}
	}
	return ""
}

// call sends a JSON request; unsafe methods echo the CSRF cookie unless
// noCSRF is set.
func (c *client) call(method, path string, body any, hdr ...string) (int, map[string]any, http.Header) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		if s, ok := body.(string); ok {
			rd = strings.NewReader(s)
		} else {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok := c.cookie(auth.CSRFCookie); tok != "" {
		req.Header.Set(auth.CSRFHeader, tok)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i+1] == "" {
			req.Header.Del(hdr[i])
		} else {
			req.Header.Set(hdr[i], hdr[i+1])
		}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			c.t.Fatalf("%s %s: non-JSON body %q", method, path, raw)
		}
	}
	return resp.StatusCode, out, resp.Header
}

func errCode(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func TestAuthFlow(t *testing.T) {
	srv, _ := newTestServerWith(t, testDist, "")
	c := newClient(t, srv)

	st, body, _ := c.call("GET", "/api/v1/setup/status", nil)
	if st != 200 || body["needsSetup"] != true {
		t.Fatalf("setup status = %d %v", st, body)
	}
	st, body, _ = c.call("GET", "/api/v1/auth/me", nil)
	if st != 401 || errCode(body) != "unauthenticated" {
		t.Fatalf("anonymous me = %d %v", st, body)
	}

	st, body, _ = c.call("POST", "/api/v1/setup", map[string]string{"username": "admin", "displayName": "Admin", "password": "short"})
	if st != 400 || errCode(body) != "password_too_short" {
		t.Fatalf("weak setup = %d %v", st, body)
	}
	st, body, _ = c.call("POST", "/api/v1/setup", map[string]string{"username": "admin", "displayName": "Admin", "password": "password-123"})
	if st != 201 {
		t.Fatalf("setup = %d %v", st, body)
	}
	user := body["user"].(map[string]any)
	if user["role"] != "admin" || user["username"] != "admin" || body["csrfToken"] != c.cookie(auth.CSRFCookie) {
		t.Fatalf("setup body = %v", body)
	}
	if _, leaked := user["passwordHash"]; leaked {
		t.Fatal("password hash leaked")
	}
	st, body, _ = c.call("GET", "/api/v1/setup/status", nil)
	if st != 200 || body["needsSetup"] != false {
		t.Fatalf("status after setup = %v", body)
	}
	other := newClient(t, srv)
	st, body, _ = other.call("POST", "/api/v1/setup", map[string]string{"username": "evil", "displayName": "E", "password": "password-123"})
	if st != 409 || errCode(body) != "already_set_up" {
		t.Fatalf("second setup = %d %v", st, body)
	}

	st, body, _ = c.call("GET", "/api/v1/auth/me", nil)
	if st != 200 || body["user"].(map[string]any)["displayName"] != "Admin" || body["csrfToken"] == "" {
		t.Fatalf("me = %d %v", st, body)
	}

	// Unsafe request without the CSRF header is refused.
	st, body, _ = c.call("POST", "/api/v1/auth/logout", nil, auth.CSRFHeader, "")
	if st != 403 || errCode(body) != "csrf_invalid" {
		t.Fatalf("logout without csrf = %d %v", st, body)
	}
	st, _, _ = c.call("POST", "/api/v1/auth/logout", nil)
	if st != 204 {
		t.Fatalf("logout = %d", st)
	}
	if st, _, _ = c.call("GET", "/api/v1/auth/me", nil); st != 401 {
		t.Fatalf("me after logout = %d", st)
	}

	// Wrong passwords until the username is locked.
	var hdr http.Header
	for i := range 10 {
		st, body, hdr = c.call("POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": "wrong-password"})
		if st == 429 {
			break
		}
		if st != 401 || errCode(body) != "invalid_credentials" {
			t.Fatalf("attempt %d = %d %v", i, st, body)
		}
	}
	if st != 429 || errCode(body) != "rate_limited" {
		t.Fatalf("expected 429, got %d %v", st, body)
	}
	if ra, err := strconv.Atoi(hdr.Get("Retry-After")); err != nil || ra < 1 {
		t.Fatalf("Retry-After = %q", hdr.Get("Retry-After"))
	}
}

func TestLoginPasswordChangeAndSessions(t *testing.T) {
	srv, _ := newTestServerWith(t, testDist, "")
	a := newClient(t, srv)
	if st, _, _ := a.call("POST", "/api/v1/setup", map[string]string{"username": "admin", "displayName": "Admin", "password": "password-123"}); st != 201 {
		t.Fatal("setup failed")
	}
	b := newClient(t, srv)
	st, body, _ := b.call("POST", "/api/v1/auth/login", map[string]string{"username": "ADMIN", "password": "password-123"})
	if st != 200 || body["csrfToken"] == "" {
		t.Fatalf("login = %d %v", st, body)
	}

	st, body, _ = a.call("GET", "/api/v1/auth/sessions", nil)
	list, _ := body["sessions"].([]any)
	if st != 200 || len(list) != 2 {
		t.Fatalf("sessions = %d %v", st, body)
	}
	currents := 0
	var otherID float64
	for _, s := range list {
		m := s.(map[string]any)
		if m["current"] == true {
			currents++
		} else {
			otherID = m["id"].(float64)
		}
	}
	if currents != 1 {
		t.Fatalf("exactly one session must be current: %v", list)
	}

	st, body, _ = a.call("POST", "/api/v1/auth/password", map[string]string{"currentPassword": "nope-nope-nope", "newPassword": "new-password-456"})
	if st != 400 || errCode(body) != "current_password_invalid" {
		t.Fatalf("wrong current = %d %v", st, body)
	}
	st, _, _ = a.call("POST", "/api/v1/auth/password", map[string]string{"currentPassword": "password-123", "newPassword": "new-password-456"})
	if st != 204 {
		t.Fatalf("password change = %d", st)
	}
	if st, _, _ = b.call("GET", "/api/v1/auth/me", nil); st != 401 {
		t.Fatalf("other session after password change = %d", st)
	}
	if st, _, _ = a.call("GET", "/api/v1/auth/me", nil); st != 200 {
		t.Fatalf("current session after password change = %d", st)
	}
	if st, _, _ = a.call("DELETE", "/api/v1/auth/sessions/"+strconv.Itoa(int(otherID)), nil); st != 404 {
		t.Fatalf("deleting a revoked session = %d", st)
	}

	// Log in again with the new password and revoke that session from a.
	st, body, _ = b.call("POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": "new-password-456"})
	if st != 200 {
		t.Fatalf("login with new password = %d %v", st, body)
	}
	_, body, _ = a.call("GET", "/api/v1/auth/sessions", nil)
	for _, s := range body["sessions"].([]any) {
		m := s.(map[string]any)
		if m["current"] != true {
			if st, _, _ := a.call("DELETE", "/api/v1/auth/sessions/"+strconv.Itoa(int(m["id"].(float64))), nil); st != 204 {
				t.Fatalf("delete session = %d", st)
			}
		}
	}
	if st, _, _ = b.call("GET", "/api/v1/auth/me", nil); st != 401 {
		t.Fatalf("revoked session still valid: %d", st)
	}
	if st, _, _ = a.call("DELETE", "/api/v1/auth/sessions/abc", nil); st != 404 {
		t.Fatalf("bad session id = %d", st)
	}
}

func TestPatchMe(t *testing.T) {
	srv, _ := newTestServerWith(t, testDist, "")
	c := newClient(t, srv)
	c.call("POST", "/api/v1/setup", map[string]string{"username": "admin", "displayName": "Admin", "password": "password-123"})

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

func TestCrossOriginLoginRejected(t *testing.T) {
	srv, _ := newTestServerWith(t, testDist, "")
	c := newClient(t, srv)
	st, body, _ := c.call("POST", "/api/v1/setup", map[string]string{"username": "admin", "displayName": "Admin", "password": "password-123"},
		"Sec-Fetch-Site", "cross-site")
	if st != 403 || errCode(body) != "cross_origin" {
		t.Fatalf("cross-site setup = %d %v", st, body)
	}
	st, _, _ = c.call("POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": "password-123"},
		"Origin", "https://evil.example.net")
	if st != 403 {
		t.Fatalf("foreign-origin login = %d", st)
	}
}

func TestConcurrentSetupHTTP(t *testing.T) {
	srv, conn := newTestServerWith(t, testDist, "")
	var wg sync.WaitGroup
	codes := make([]int, 6)
	for i := range codes {
		wg.Go(func() {
			c := newClient(t, srv)
			codes[i], _, _ = c.call("POST", "/api/v1/setup", map[string]string{
				"username": "admin" + strconv.Itoa(i), "displayName": "A", "password": "password-123",
			})
		})
	}
	wg.Wait()
	created := 0
	for _, c := range codes {
		switch c {
		case 201:
			created++
		case 409:
		default:
			t.Fatalf("unexpected status %d", c)
		}
	}
	var n int
	_ = conn.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	if created != 1 || n != 1 {
		t.Fatalf("created=%d users=%d", created, n)
	}
}

func TestAPIResponsesAreNotCached(t *testing.T) {
	srv, _ := newTestServerWith(t, testDist, "")
	_, _, hdr := newClient(t, srv).call("GET", "/api/v1/setup/status", nil)
	if hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", hdr.Get("Cache-Control"))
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

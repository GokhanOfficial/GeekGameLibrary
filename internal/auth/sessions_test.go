// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCreateSetsCookiesAndStoresOnlyHash(t *testing.T) {
	f := newFixture(t)
	uid := f.addUser(t, "alice", "password-123", RoleUser)
	sess, csrf, created := f.login(t, uid)

	if !sess.HttpOnly || !sess.Secure || sess.SameSite != http.SameSiteLaxMode || sess.Path != "/" {
		t.Fatalf("bad session cookie attrs: %+v", sess)
	}
	if csrf.HttpOnly || !csrf.Secure || csrf.Path != "/" {
		t.Fatalf("bad csrf cookie attrs: %+v", csrf)
	}
	if sess.MaxAge != int((30 * 24 * time.Hour).Seconds()) {
		t.Fatalf("MaxAge = %d", sess.MaxAge)
	}
	raw, err := base64.RawURLEncoding.DecodeString(sess.Value)
	if err != nil || len(raw) != 32 {
		t.Fatalf("token must be 32 random bytes, got %d (%v)", len(raw), err)
	}
	if csrf.Value != created.CSRFToken || created.CSRFToken == "" {
		t.Fatal("csrf cookie must match returned token")
	}

	var stored []byte
	if err := f.db.QueryRow(`SELECT token_hash FROM sessions WHERE id = ?`, created.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(sess.Value))
	if !bytes.Equal(stored, sum[:]) {
		t.Fatal("DB must store SHA-256 of the cookie value")
	}
	var n int
	_ = f.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE token_hash = ?`, []byte(sess.Value)).Scan(&n)
	if n != 0 {
		t.Fatal("raw token stored")
	}
}

func TestSecureFlagFollowsOption(t *testing.T) {
	f := newFixture(t)
	f.sessions = NewSessions(f.db, testCSRFKey, SessionOptions{Secure: false, Now: f.clock.Now})
	uid := f.addUser(t, "alice", "password-123", RoleUser)
	sess, csrf, _ := f.login(t, uid)
	if sess.Secure || csrf.Secure {
		t.Fatal("cookies must not be Secure on plain http")
	}
}

func TestLookup(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	uid := f.addUser(t, "alice", "password-123", RoleAdmin)
	sess, _, created := f.login(t, uid)

	p, csrf, err := f.sessions.lookup(ctx, nil, sess.Value)
	if err != nil || p.UserID != uid || p.Role != RoleAdmin || p.SessionID != created.ID || csrf != created.CSRFToken {
		t.Fatalf("lookup = %+v %q %v", p, csrf, err)
	}
	if _, _, err := f.sessions.lookup(ctx, nil, "not-a-token"); !errors.Is(err, ErrNoSession) {
		t.Fatalf("unknown token: %v", err)
	}
	if _, _, err := f.sessions.lookup(ctx, nil, ""); !errors.Is(err, ErrNoSession) {
		t.Fatalf("empty token: %v", err)
	}
}

func TestLookupRejectsExpired(t *testing.T) {
	f := newFixture(t)
	uid := f.addUser(t, "alice", "password-123", RoleUser)
	sess, _, _ := f.login(t, uid)
	f.clock.Advance(30*24*time.Hour + time.Second)
	if _, _, err := f.sessions.lookup(context.Background(), nil, sess.Value); !errors.Is(err, ErrNoSession) {
		t.Fatalf("expired session accepted: %v", err)
	}
}

func TestLookupRejectsDisabledUser(t *testing.T) {
	f := newFixture(t)
	uid := f.addUser(t, "alice", "password-123", RoleUser)
	sess, _, _ := f.login(t, uid)
	if _, err := f.db.Exec(`UPDATE users SET disabled_at = 1 WHERE id = ?`, uid); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.sessions.lookup(context.Background(), nil, sess.Value); !errors.Is(err, ErrNoSession) {
		t.Fatalf("disabled user accepted: %v", err)
	}
}

func TestSlidingExpiryIsThrottled(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	uid := f.addUser(t, "alice", "password-123", RoleUser)
	sess, _, created := f.login(t, uid)
	expiresAt := func() (exp, seen int64) {
		_ = f.db.QueryRow(`SELECT expires_at, last_seen_at FROM sessions WHERE id = ?`, created.ID).Scan(&exp, &seen)
		return
	}
	exp0, seen0 := expiresAt()

	f.clock.Advance(5 * time.Minute)
	rec := httptest.NewRecorder()
	if _, _, err := f.sessions.lookup(ctx, rec, sess.Value); err != nil {
		t.Fatal(err)
	}
	if exp, seen := expiresAt(); exp != exp0 || seen != seen0 {
		t.Fatal("touch must be throttled within the interval")
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatal("cookies must not be re-sent without a touch")
	}

	f.clock.Advance(6 * time.Minute)
	rec = httptest.NewRecorder()
	if _, _, err := f.sessions.lookup(ctx, rec, sess.Value); err != nil {
		t.Fatal(err)
	}
	exp, seen := expiresAt()
	if seen != f.clock.Now().Unix() || exp != f.clock.Now().Add(30*24*time.Hour).Unix() {
		t.Fatalf("touch did not slide expiry: exp=%d seen=%d", exp, seen)
	}
	if len(rec.Result().Cookies()) != 2 {
		t.Fatal("a touch must refresh both cookies")
	}
}

func TestRevokeAllForUser(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	alice := f.addUser(t, "alice", "password-123", RoleUser)
	bob := f.addUser(t, "bob", "password-123", RoleUser)
	a1, _, c1 := f.login(t, alice)
	a2, _, _ := f.login(t, alice)
	b1, _, _ := f.login(t, bob)

	if err := f.sessions.RevokeAllForUser(ctx, alice, &c1.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.sessions.lookup(ctx, nil, a1.Value); err != nil {
		t.Fatal("excepted session must survive")
	}
	if _, _, err := f.sessions.lookup(ctx, nil, a2.Value); !errors.Is(err, ErrNoSession) {
		t.Fatal("other session must be revoked")
	}
	if _, _, err := f.sessions.lookup(ctx, nil, b1.Value); err != nil {
		t.Fatal("other user's session must survive")
	}
	if err := f.sessions.RevokeAllForUser(ctx, alice, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.sessions.lookup(ctx, nil, a1.Value); !errors.Is(err, ErrNoSession) {
		t.Fatal("all sessions must be revoked")
	}
}

func TestRevokeOwnSession(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	alice := f.addUser(t, "alice", "password-123", RoleUser)
	bob := f.addUser(t, "bob", "password-123", RoleUser)
	_, _, ca := f.login(t, alice)
	b, _, cb := f.login(t, bob)
	if err := f.sessions.RevokeForUser(ctx, alice, cb.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoking another user's session: %v", err)
	}
	if _, _, err := f.sessions.lookup(ctx, nil, b.Value); err != nil {
		t.Fatal("bob's session must survive")
	}
	if err := f.sessions.RevokeForUser(ctx, alice, ca.ID); err != nil {
		t.Fatal(err)
	}
	list, err := f.sessions.List(ctx, alice)
	if err != nil || len(list) != 0 {
		t.Fatalf("List after revoke = %v %v", list, err)
	}
}

// --- middleware ---

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := PrincipalFrom(r.Context())
		if ok {
			w.Header().Set("X-User", p.Role)
		}
		w.WriteHeader(http.StatusOK)
	})
}

func (f *fixture) do(t *testing.T, h http.Handler, method string, cookies []*http.Cookie, hdr map[string]string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, "https://ggl.example.com/api/v1/x", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result()
}

func TestMiddlewareCSRF(t *testing.T) {
	f := newFixture(t)
	uid := f.addUser(t, "alice", "password-123", RoleUser)
	sess, csrf, _ := f.login(t, uid)
	h := f.sessions.Middleware(okHandler())
	cookies := []*http.Cookie{sess, csrf}

	if r := f.do(t, h, "GET", cookies, nil); r.StatusCode != 200 || r.Header.Get("X-User") != RoleUser {
		t.Fatalf("GET with session = %d", r.StatusCode)
	}
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		if r := f.do(t, h, m, cookies, nil); r.StatusCode != http.StatusForbidden {
			t.Fatalf("%s without token = %d", m, r.StatusCode)
		}
		if r := f.do(t, h, m, cookies, map[string]string{CSRFHeader: "AAAA" + csrf.Value[4:]}); r.StatusCode != http.StatusForbidden {
			t.Fatalf("%s with wrong token = %d", m, r.StatusCode)
		}
		if r := f.do(t, h, m, cookies, map[string]string{CSRFHeader: csrf.Value}); r.StatusCode != 200 {
			t.Fatalf("%s with token = %d", m, r.StatusCode)
		}
	}
	// A token from another session does not work.
	_, csrf2, _ := f.login(t, uid)
	if r := f.do(t, h, "POST", cookies, map[string]string{CSRFHeader: csrf2.Value}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("token of another session = %d", r.StatusCode)
	}
}

func TestMiddlewareCrossOrigin(t *testing.T) {
	f := newFixture(t)
	h := f.sessions.Middleware(okHandler())
	// Unauthenticated unsafe requests (login, setup) are checked by origin.
	if r := f.do(t, h, "POST", nil, nil); r.StatusCode != 200 {
		t.Fatalf("non-browser POST = %d", r.StatusCode)
	}
	if r := f.do(t, h, "POST", nil, map[string]string{"Sec-Fetch-Site": "same-origin"}); r.StatusCode != 200 {
		t.Fatalf("same-origin POST = %d", r.StatusCode)
	}
	if r := f.do(t, h, "POST", nil, map[string]string{"Sec-Fetch-Site": "cross-site"}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site POST = %d", r.StatusCode)
	}
	if r := f.do(t, h, "POST", nil, map[string]string{"Origin": "https://evil.example.net"}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign Origin POST = %d", r.StatusCode)
	}
	if r := f.do(t, h, "POST", nil, map[string]string{"Origin": "https://ggl.example.com"}); r.StatusCode != 200 {
		t.Fatalf("own Origin POST = %d", r.StatusCode)
	}
	if r := f.do(t, h, "GET", nil, map[string]string{"Sec-Fetch-Site": "cross-site"}); r.StatusCode != 200 {
		t.Fatalf("cross-site GET = %d", r.StatusCode)
	}
}

func TestMiddlewareInvalidCookieIsAnonymousAndCleared(t *testing.T) {
	f := newFixture(t)
	h := f.sessions.Middleware(okHandler())
	r := f.do(t, h, "GET", []*http.Cookie{{Name: HostSessionCookie, Value: "bogus"}}, nil)
	if r.StatusCode != 200 || r.Header.Get("X-User") != "" {
		t.Fatalf("bogus cookie: %d %q", r.StatusCode, r.Header.Get("X-User"))
	}
	cleared := false
	for _, c := range r.Cookies() {
		if c.Name == HostSessionCookie && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("invalid session cookie must be cleared")
	}
}

func TestRequireUserAndAdmin(t *testing.T) {
	f := newFixture(t)
	admin := f.addUser(t, "admin", "password-123", RoleAdmin)
	user := f.addUser(t, "user", "password-123", RoleUser)
	as, _, _ := f.login(t, admin)
	us, _, _ := f.login(t, user)
	needUser := f.sessions.Middleware(RequireUser(okHandler()))
	needAdmin := f.sessions.Middleware(RequireAdmin(okHandler()))

	cases := []struct {
		h      http.Handler
		cookie *http.Cookie
		want   int
	}{
		{needUser, nil, http.StatusUnauthorized},
		{needUser, us, 200},
		{needUser, as, 200},
		{needAdmin, nil, http.StatusUnauthorized},
		{needAdmin, us, http.StatusForbidden},
		{needAdmin, as, 200},
	}
	for i, tc := range cases {
		var cs []*http.Cookie
		if tc.cookie != nil {
			cs = []*http.Cookie{tc.cookie}
		}
		if r := f.do(t, tc.h, "GET", cs, nil); r.StatusCode != tc.want {
			t.Errorf("case %d: got %d, want %d", i, r.StatusCode, tc.want)
		}
	}
	// Without the loading middleware nothing is authenticated.
	rec := httptest.NewRecorder()
	RequireUser(okHandler()).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("RequireUser without middleware = %d", rec.Code)
	}
	// Role changes apply on the next request (role is read per request).
	if _, err := f.db.Exec(`UPDATE users SET role = 'user' WHERE id = ?`, admin); err != nil {
		t.Fatal(err)
	}
	if r := f.do(t, needAdmin, "GET", []*http.Cookie{as}, nil); r.StatusCode != http.StatusForbidden {
		t.Fatalf("demoted admin = %d", r.StatusCode)
	}
}

func TestContextWithPrincipal(t *testing.T) {
	ctx := ContextWithPrincipal(context.Background(), Principal{UserID: 4, Role: RoleUser, SessionID: 9})
	p, ok := PrincipalFrom(ctx)
	if !ok || p.UserID != 4 || p.SessionID != 9 {
		t.Fatalf("got %+v %v", p, ok)
	}
	if _, ok := PrincipalFrom(context.Background()); ok {
		t.Fatal("empty context has no principal")
	}
}

func TestSecureCookiesUseHostPrefix(t *testing.T) {
	f := newFixture(t) // Secure: true
	sess, csrf, _ := f.login(t, f.addUser(t, "alice", "password-123", RoleUser))
	if sess.Name != "__Host-ggl_session" || csrf.Name != "__Host-ggl_csrf" {
		t.Fatalf("cookie names = %q, %q", sess.Name, csrf.Name)
	}
	for _, c := range []*http.Cookie{sess, csrf} {
		// The __Host- prefix demands Secure, Path=/ and no Domain.
		if !c.Secure || c.Path != "/" || c.Domain != "" {
			t.Fatalf("%s violates the __Host- rules: %+v", c.Name, c)
		}
	}
}

func TestInsecureCookiesKeepPlainNames(t *testing.T) {
	f := newFixture(t)
	f.sessions = NewSessions(f.db, testCSRFKey, SessionOptions{Secure: false, Now: f.clock.Now})
	sess, csrf, _ := f.login(t, f.addUser(t, "alice", "password-123", RoleUser))
	if sess.Name != "ggl_session" || csrf.Name != "ggl_csrf" {
		t.Fatalf("cookie names = %q, %q", sess.Name, csrf.Name)
	}
	// The dev-mode middleware reads the plain name.
	h := f.sessions.Middleware(okHandler())
	if r := f.do(t, h, "GET", []*http.Cookie{sess}, nil); r.Header.Get("X-User") != RoleUser {
		t.Fatalf("plain cookie not accepted in insecure mode: %q", r.Header.Get("X-User"))
	}
}

func TestSecureMiddlewareIgnoresUnprefixedSessionCookie(t *testing.T) {
	f := newFixture(t)
	sess, _, _ := f.login(t, f.addUser(t, "alice", "password-123", RoleUser))
	h := f.sessions.Middleware(okHandler())
	// A sibling subdomain can plant a plain ggl_session; the prefixed name is
	// the only one honored over https.
	planted := &http.Cookie{Name: SessionCookie, Value: sess.Value}
	if r := f.do(t, h, "GET", []*http.Cookie{planted}, nil); r.Header.Get("X-User") != "" {
		t.Fatal("unprefixed cookie must not authenticate over https")
	}
	prefixed := &http.Cookie{Name: HostSessionCookie, Value: sess.Value}
	if r := f.do(t, h, "GET", []*http.Cookie{prefixed}, nil); r.Header.Get("X-User") != RoleUser {
		t.Fatal("prefixed cookie must authenticate")
	}
}

func TestClearCookiesExpiresPrefixedAndLegacyNames(t *testing.T) {
	rec := httptest.NewRecorder()
	ClearCookies(rec, true)
	got := map[string]*http.Cookie{}
	for _, c := range rec.Result().Cookies() {
		got[c.Name] = c
	}
	for _, name := range []string{HostSessionCookie, HostCSRFCookie, SessionCookie, CSRFCookie} {
		c := got[name]
		if c == nil || c.MaxAge >= 0 {
			t.Fatalf("%s not expired: %+v", name, c)
		}
	}
	if !got[HostSessionCookie].Secure || got[HostSessionCookie].Path != "/" || got[HostSessionCookie].Domain != "" {
		t.Fatalf("clearing a __Host- cookie needs Secure, Path=/ and no Domain: %+v", got[HostSessionCookie])
	}
	rec = httptest.NewRecorder()
	ClearCookies(rec, false)
	if n := len(rec.Result().Cookies()); n != 2 {
		t.Fatalf("insecure clear sets %d cookies, want 2", n)
	}
}

func TestSessionCapEvictsOldestPerUser(t *testing.T) {
	f := newFixture(t)
	alice := f.addUser(t, "alice", "password-123", RoleUser)
	bob := f.addUser(t, "bob", "password-123", RoleUser)
	f.login(t, bob)
	var ids []int64
	for range 21 {
		_, _, s := f.login(t, alice)
		ids = append(ids, s.ID)
	}
	got, err := f.sessions.List(t.Context(), alice)
	if err != nil || len(got) != 20 || got[19].ID != ids[1] || got[0].ID != ids[20] {
		t.Fatalf("after 21 logins: %d sessions, err=%v", len(got), err)
	}
	if other, err := f.sessions.List(t.Context(), bob); err != nil || len(other) != 1 {
		t.Fatal("other user's session lost", err)
	}
}

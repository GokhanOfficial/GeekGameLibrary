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
	"strings"
	"sync"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos/kratostest"
)

const testPassword = "password-123"

// client is a browser-like API client with its own cookie jar.
type client struct {
	t    *testing.T
	base string
	hc   *http.Client

	mu      sync.Mutex
	csrf    string
	csrfFor string // session cookie csrf belongs to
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

func (c *client) useSession(cookie string) {
	u, _ := url.Parse(c.base)
	c.hc.Jar.SetCookies(u, []*http.Cookie{{Name: kratos.SessionCookie, Value: cookie, Path: "/"}})
}

// signIn runs the password login through the Kratos proxy, like the SPA does.
func (c *client) signIn(identifier, password string) (int, map[string]any, http.Header) {
	c.t.Helper()
	return c.call("POST", "/_auth/self-service/login?flow=flow-1", map[string]string{
		"method": "password", "identifier": identifier, "password": password,
	})
}

// csrfToken reads the token from /auth/me once per session, like the SPA does.
func (c *client) csrfToken() string {
	c.t.Helper()
	sess := c.cookie(kratos.SessionCookie)
	if sess == "" {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.csrfFor == sess && c.csrf != "" {
		return c.csrf
	}
	resp, err := c.hc.Get(c.base + "/api/v1/auth/me")
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var me struct {
		CSRFToken string `json:"csrfToken"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&me)
	c.csrf, c.csrfFor = me.CSRFToken, sess
	return c.csrf
}

// call sends a JSON request; unsafe methods carry the CSRF token unless a
// header overrides it (an empty value removes the header).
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
	if method != "GET" {
		if tok := c.csrfToken(); tok != "" {
			req.Header.Set(auth.CSRFHeader, tok)
		}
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

// adminIdentity is an identity whose metadata_public.role makes it an admin.
func adminIdentity() kratostest.Identity {
	return kratostest.Identity{
		Username: "admin", Name: "Admin", Email: "admin@example.com", Verified: true,
		Password: testPassword, Metadata: map[string]any{"role": "admin"},
	}
}

// newSignedIn adds the identity to the fake Kratos and returns a client with
// an active session, whose first request created the user.
func newSignedIn(t *testing.T, srv *httptest.Server, k *kratostest.Server, id kratostest.Identity) *client {
	t.Helper()
	c := newClient(t, srv)
	c.useSession(k.SignIn(k.AddIdentity(id)))
	if st, body, _ := c.call("GET", "/api/v1/auth/me", nil); st != 200 {
		t.Fatalf("sign in %s = %d %v", id.Username, st, body)
	}
	return c
}

// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/config"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos/kratostest"
)

func TestKratosProxyOnlyServesTheListedRoutes(t *testing.T) {
	k := kratostest.New(t)
	srv, _ := newTestServerOpts(t, testDist, "", testOpts{kratos: k})
	c := newClient(t, srv)
	for _, r := range [][2]string{
		{"GET", "/self-service/registration/browser"}, {"POST", "/self-service/registration"},
		{"GET", "/self-service/registration/api"}, {"GET", "/self-service/login/api"},
		{"GET", "/self-service/recovery/browser"}, {"POST", "/self-service/recovery"},
		{"GET", "/admin/identities"}, {"POST", "/admin/identities"}, {"GET", "/schemas"},
		{"GET", "/"}, {"PUT", "/self-service/login"}, {"GET", "/self-service/login"},
		{"DELETE", "/sessions/../admin/identities/1"}, {"DELETE", "/sessions/a%2Fb"}, {"DELETE", "/sessions/"},
		{"GET", "/sessions/whoami/../../admin/identities"},
	} {
		st, _, raw := c.raw(r[0], "/_auth"+r[1], nil)
		if st != 404 && (st < 300 || st > 399) { // ServeMux redirects unclean paths
			t.Errorf("%s %s = %d %s", r[0], r[1], st, raw)
		}
	}
	if last := k.LastRequest(); last != nil {
		t.Fatalf("a blocked request reached Kratos: %s %s", last.Method, last.URL)
	}
	if st, body, _ := c.call("GET", "/_auth/self-service/login/browser", nil); st != 200 || body["id"] != "flow-1" {
		t.Fatalf("login flow = %d %v", st, body)
	}
}

func TestKratosProxyForwardsOnlyWhatKratosNeeds(t *testing.T) {
	k := kratostest.New(t)
	srv, _ := newTestServerOpts(t, testDist, "https://ggl.example.com", testOpts{kratos: k})
	req, _ := http.NewRequest("GET", srv.URL+"/_auth/self-service/login/browser?refresh=true", nil)
	for _, name := range []string{"ory_kratos_session", "csrf_token_abc", "ory_kratos_continuity", "other_app_session"} {
		req.AddCookie(&http.Cookie{Name: name, Value: "v"})
	}
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("X-Forwarded-Proto", "gopher")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	got := k.LastRequest()
	if got.URL.Path != "/self-service/login/browser" || got.URL.RawQuery != "refresh=true" {
		t.Fatalf("forwarded %s", got.URL)
	}
	if ck := got.Header.Get("Cookie"); strings.Contains(ck, "other_app") || len(got.Cookies()) != 3 {
		t.Fatalf("Cookie = %q", ck)
	}
	if got.Header.Get("X-Forwarded-Proto") != "https" || got.Header.Get("X-Forwarded-For") != "127.0.0.1" {
		t.Fatalf("forwarding headers = %v", got.Header)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", resp.Header.Get("Cache-Control"))
	}
}

func TestKratosProxyBodyRules(t *testing.T) {
	w := newWorld(t)
	c := newClient(t, w.srv)
	const path = "/_auth/self-service/login?flow=f"
	st, body, _ := c.call("POST", path, "identifier=admin&password=x", "Content-Type", "application/x-www-form-urlencoded")
	if st != 415 || errCode(body) != "unsupported_media_type" {
		t.Fatalf("form post = %d %v", st, body)
	}
	st, body, _ = c.call("POST", path, `{"method":"password","password":"`+strings.Repeat("x", 70000)+`"}`)
	if st != 413 || errCode(body) != "body_too_large" {
		t.Fatalf("large body = %d %v", st, body)
	}
}

func TestKratosProxyLimitsSecondFactorGuesses(t *testing.T) {
	w := newWorld(t)
	c := newClient(t, w.srv)
	last := 0
	for range 20 {
		if last, _, _ = c.call("POST", "/_auth/self-service/login?flow=f", map[string]string{"method": "totp", "totp_code": "000000"}); last == 429 {
			break
		}
	}
	if last != 429 {
		t.Fatalf("TOTP guesses never limited: %d", last)
	}
	// A password login of the same client is counted separately.
	if st, body, _ := c.signIn("admin", testPassword); st != 200 {
		t.Fatalf("password login = %d %v", st, body)
	}
}

// loginProxy serves the proxy in front of a Kratos whose login endpoint is
// login, and returns a function that submits a password and reports the status.
func loginProxy(t *testing.T, login http.HandlerFunc) func(password, accept string) int {
	t.Helper()
	upstream := httptest.NewServer(login)
	t.Cleanup(upstream.Close)
	h := newKratosProxy(Deps{
		Kratos:       config.KratosConfig{PublicURL: "/_auth", InternalURL: upstream.URL},
		LoginLimiter: auth.NewLoginLimiter(auth.DefaultLimiterConfig),
		ClientIP:     auth.NewClientIP(nil, false),
		Log:          slog.New(slog.DiscardHandler),
	}, "/_auth")
	return func(password, accept string) int {
		body := fmt.Sprintf(`{"method":"password","identifier":"admin","password":%q}`, password)
		r := httptest.NewRequest("POST", "/_auth/self-service/login?flow=f", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", accept)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
}

// Kratos answers a browser's failed login with a redirect, which must not hide
// the failure from the limiter.
func TestKratosProxyLimitsLoginsThatAskForHTML(t *testing.T) {
	for name, redirectAll := range map[string]bool{"redirects browsers": false, "redirects everyone": true} {
		t.Run(name, func(t *testing.T) {
			submit := loginProxy(t, func(w http.ResponseWriter, r *http.Request) {
				if redirectAll || r.Header.Get("Accept") != "application/json" {
					w.Header().Set("Location", "/login?flow=f")
					w.WriteHeader(http.StatusSeeOther)
					return
				}
				w.WriteHeader(http.StatusBadRequest)
			})
			for i := range 5 {
				if st := submit("wrong", "text/html"); st == http.StatusTooManyRequests {
					t.Fatalf("limited after %d failures", i)
				}
			}
			// The failure after the free ones starts the lockout.
			submit("wrong", "text/html")
			if st := submit("wrong", "text/html"); st != http.StatusTooManyRequests {
				t.Fatalf("status = %d, want 429 after the free failures", st)
			}
		})
	}
}

func TestKratosProxyKeepsFailuresAfter422(t *testing.T) {
	submit := loginProxy(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Password string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Password == "second-factor" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	})
	for range 5 {
		submit("wrong", "application/json")
	}
	if st := submit("second-factor", "application/json"); st != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", st)
	}
	submit("wrong", "application/json")
	if st := submit("wrong", "application/json"); st != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429: a 422 must not clear earlier failures", st)
	}
}

func TestKratosProxyWhenKratosIsDown(t *testing.T) {
	w := newWorld(t)
	w.kratos.Close()
	st, body, _ := newClient(t, w.srv).call("GET", "/_auth/self-service/login/browser", nil)
	if st != 503 || errCode(body) != "auth_unavailable" {
		t.Fatalf("proxy with kratos down = %d %v", st, body)
	}
	if strings.Contains(toJSON(body), "127.0.0.1") {
		t.Fatalf("internal address leaked: %v", body)
	}
}

func TestCentralKratosIsNotProxied(t *testing.T) {
	srv, _ := newTestServerOpts(t, testDist, "", testOpts{central: true})
	resp, body := get(t, srv.URL+"/_auth/self-service/login/browser")
	if resp.StatusCode != 200 || body != "<html>app</html>" {
		t.Fatalf("central mode serves /_auth: %d %q", resp.StatusCode, body)
	}
}

// The limiter must read the name Kratos will use. Kratos decodes keys without
// regard to case, so any other spelling of them is refused.
func TestLoginLimitName(t *testing.T) {
	for _, tc := range []struct {
		body, want string
		ok         bool
	}{
		{`{"method":"password","identifier":"alice","password":"x"}`, "alice", true},
		{`{"method":"password","password_identifier":"alice"}`, "alice", true},
		{`{"method":"password","identifier":"","password_identifier":"alice"}`, "", false},
		{`{"method":"password","identifier":"alice","password_identifier":"bob"}`, "", false},
		{`{"password_identifier":"alice","identifier":"alice","method":"password"}`, "", false},
		{`{"method":"password","identifier":null,"password_identifier":"alice"}`, "", false},
		{`{"method":"password"}`, "#other", true},
		{`{"method":"password","identifier":7}`, "#other", true},
		{`{"method":"totp","identifier":"alice"}`, "#other", true},
		{`{"method":"totp","transient_payload":{"IDENTIFIER":"x"}}`, "#other", true},
		{`{"method":"password","IDENTIFIER":"alice","password_identifier":"decoy"}`, "", false},
		{`{"method":"password","identifier":"decoy","Identifier":"alice"}`, "", false},
		{`{"method":"password","identifier":"decoy","identifier":"alice"}`, "", false},
		{`{"METHOD":"password","method":"totp","identifier":"alice"}`, "", false},
		{`{"method":"password","Password_Identifier":"alice"}`, "", false},
		{`{"method":"password","pa\u017fsword_identifier":"alice"}`, "", false}, // folds to an s
		{`{"method":"password","identifier":"alice"} {}`, "", false},
		{`{"method":"password","identifier":"alice"`, "", false},
		{`["password"]`, "", false},
		{``, "", false},
	} {
		if got, ok := loginLimitName([]byte(tc.body)); got != tc.want || ok != tc.ok {
			t.Errorf("loginLimitName(%s) = %q, %v; want %q, %v", tc.body, got, ok, tc.want, tc.ok)
		}
	}
}

func TestKratosProxyLimitsEverySpellingOfTheUser(t *testing.T) {
	w := newWorld(t)
	c := newClient(t, w.srv)
	const path = "/_auth/self-service/login?flow=f"
	st, body, _ := c.call("POST", path, `{"method":"password","IDENTIFIER":"admin","password_identifier":"decoy","password":"x"}`)
	if st != 400 || errCode(body) != "invalid_json" {
		t.Fatalf("other spelling = %d %v", st, body)
	}
	st, body, _ = c.call("POST", path, `{"method":"password","identifier":"decoy","password_identifier":"admin","password":"x"}`)
	if st != 400 || errCode(body) != "invalid_json" {
		t.Fatalf("both names = %d %v", st, body)
	}
	last := 0
	for i := range 8 {
		field := []string{"identifier", "password_identifier"}[i%2]
		last, _, _ = c.call("POST", path, map[string]string{"method": "password", field: "admin", "password": "wrong"})
		if last == 429 {
			break
		}
	}
	if last != 429 {
		t.Fatalf("status = %d, want 429 for one user under two field names", last)
	}
}

// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/config"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/groups"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/imgproxy"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/invites"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos/kratostest"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/library"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/settings"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/users"
)

func newTestServer(t *testing.T, dist fs.FS) (*httptest.Server, *sql.DB) {
	t.Helper()
	return newTestServerWith(t, dist, "https://ggl.example.com")
}

// newTestServerWith builds the full handler with auth wired against a fresh,
// migrated database and a fake Kratos.
func newTestServerWith(t *testing.T, dist fs.FS, baseURL string) (*httptest.Server, *sql.DB) {
	t.Helper()
	return newTestServerOpts(t, dist, baseURL, testOpts{})
}

// testOpts are the knobs tests turn on top of the default wiring.
type testOpts struct {
	kratos      *kratostest.Server // a new one by default
	central     bool               // Kratos on its own origin instead of proxied
	portalURL   string
	unlinker    users.AccountUnlinker
	trusted     []netip.Prefix
	trustCF     bool
	withLibrary bool
}

func newTestServerOpts(t *testing.T, dist fs.FS, baseURL string, o testOpts) (*httptest.Server, *sql.DB) {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := db.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if o.kratos == nil {
		o.kratos = kratostest.New(t)
	}
	inviteLimiter := auth.NewLoginLimiter(auth.DefaultInviteLimiterConfig)
	var origins []string
	if baseURL != "" {
		origins = []string{baseURL}
	}
	authSvc := auth.NewService(auth.ServiceDeps{DB: conn, Log: log})
	kratosClient := kratos.NewClient(o.kratos.URL, nil)
	kratosCfg := config.KratosConfig{PublicURL: "/_auth", InternalURL: o.kratos.URL, PortalSettingsURL: o.portalURL}
	inviteDeps := invites.Deps{DB: conn, Auth: authSvc, Registrar: kratosClient, Limiter: inviteLimiter, BaseURL: baseURL}
	if o.central {
		kratosCfg.PublicURL = "https://id.example.com"
		inviteDeps.Registrar = nil
	}
	settingsSvc, err := settings.New(conn, settings.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var store StoreDeps
	if o.withLibrary {
		store.Library = library.New(conn, imgproxy.NewSigner(bytes.Repeat([]byte{5}, 32)), nil)
	}
	srv := httptest.NewServer(NewHandler(Deps{
		DB: conn, Log: log, Dist: dist, BaseURL: baseURL,
		Auth:     authSvc,
		Sessions: auth.NewSessions(authSvc, kratos.NewValidator(kratosClient, 0, nil), bytes.Repeat([]byte{9}, 32), auth.SessionOptions{TrustedOrigins: origins, Log: log}),
		Kratos:   kratosCfg, LoginLimiter: auth.NewLoginLimiter(auth.DefaultLimiterConfig),
		ClientIP: auth.NewClientIP(o.trusted, o.trustCF),
		Groups:   groups.New(conn, nil),
		Invites:  invites.New(inviteDeps),
		Users:    newUsersService(conn, o),
		Settings: settingsSvc,
		Store:    store,
	}))
	t.Cleanup(srv.Close)
	return srv, conn
}

func get(t *testing.T, url string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

var testDist = fstest.MapFS{
	"index.html":        {Data: []byte("<html>app</html>")},
	"assets/app-abc.js": {Data: []byte("console.log(1)")},
	"favicon.svg":       {Data: []byte("<svg/>")},
}

func TestHealthz(t *testing.T) {
	srv, conn := newTestServer(t, testDist)
	resp, body := get(t, srv.URL+"/healthz")
	if resp.StatusCode != 200 || strings.TrimSpace(body) != `{"status":"ok"}` {
		t.Fatalf("healthz = %d %q", resp.StatusCode, body)
	}
	_ = conn.Close()
	resp, body = get(t, srv.URL+"/healthz")
	if resp.StatusCode != http.StatusServiceUnavailable || strings.Contains(body, "closed") {
		t.Fatalf("healthz with dead DB = %d %q", resp.StatusCode, body)
	}
}

func TestAPINotFoundShape(t *testing.T) {
	srv, _ := newTestServer(t, testDist)
	resp, body := get(t, srv.URL+"/api/v1/nope")
	if resp.StatusCode != 404 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("got %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var parsed struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil || parsed.Error.Code != "not_found" || parsed.Error.Message == "" {
		t.Fatalf("bad error body %q (%v)", body, err)
	}
}

func TestSPA(t *testing.T) {
	srv, _ := newTestServer(t, testDist)

	resp, body := get(t, srv.URL+"/")
	if resp.StatusCode != 200 || body != "<html>app</html>" || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("index: %d %q %q", resp.StatusCode, body, resp.Header.Get("Cache-Control"))
	}

	resp, body = get(t, srv.URL+"/library/groups/3")
	if resp.StatusCode != 200 || body != "<html>app</html>" {
		t.Fatalf("fallback: %d %q", resp.StatusCode, body)
	}

	resp, _ = get(t, srv.URL+"/assets/app-abc.js")
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("asset: %d %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}

	resp, _ = get(t, srv.URL+"/assets/missing.js")
	if resp.StatusCode != 404 {
		t.Fatalf("missing asset = %d, want 404", resp.StatusCode)
	}

	resp, _ = get(t, srv.URL+"/favicon.svg")
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("favicon: %d %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}

	// Path traversal attempts never escape the embedded FS.
	resp, _ = get(t, srv.URL+"/..%2f..%2fetc/passwd")
	if resp.StatusCode != 200 && resp.StatusCode != 404 {
		t.Fatalf("traversal: %d", resp.StatusCode)
	}

	r, err := http.Post(srv.URL+"/", "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST / = %d", r.StatusCode)
	}
}

func TestSPAMissingIndex(t *testing.T) {
	srv, _ := newTestServer(t, fstest.MapFS{".gitkeep": {}})
	resp, body := get(t, srv.URL+"/")
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "not embedded") {
		t.Fatalf("fallback: %d %q", resp.StatusCode, body)
	}
}

func TestSecurityHeaders(t *testing.T) {
	srv, _ := newTestServer(t, testDist)
	resp, _ := get(t, srv.URL+"/")
	for _, h := range []string{"Content-Security-Policy", "X-Content-Type-Options", "Referrer-Policy", "X-Frame-Options", "Strict-Transport-Security"} {
		if resp.Header.Get(h) == "" {
			t.Errorf("missing header %s", h)
		}
	}
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Error("X-Frame-Options must be DENY")
	}
}

func newUsersService(conn *sql.DB, o testOpts) *users.Service {
	svc := users.New(conn, nil)
	if o.unlinker != nil {
		svc = svc.WithAccountUnlinker(o.unlinker)
	}
	return svc
}

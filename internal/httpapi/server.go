// SPDX-License-Identifier: AGPL-3.0-or-later

// Package httpapi wires the HTTP router, middleware and handlers.
package httpapi

import (
	"context"
	"database/sql"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/config"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/groups"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/invites"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/settings"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/users"
)

// Deps are the collaborators the HTTP layer needs.
type Deps struct {
	DB      *sql.DB
	Log     *slog.Logger
	Dist    fs.FS  // built SPA; may be empty or missing index.html
	BaseURL string // public URL; enables HSTS when https

	Auth     *auth.Service
	Sessions *auth.Sessions
	ClientIP *auth.ClientIP
	Kratos   config.KratosConfig
	// LoginLimiter budgets failed sign-ins that pass through the Kratos proxy.
	LoginLimiter *auth.LoginLimiter

	Groups   *groups.Service
	Invites  *invites.Service
	Users    *users.Service
	Settings *settings.Service
	// Store holds the library, store account, sync and image proxy services.
	Store StoreDeps
}

// NewHandler builds the full HTTP handler tree.
func NewHandler(d Deps) http.Handler {
	hsts := false
	if u, err := url.Parse(d.BaseURL); err == nil && u.Scheme == "https" {
		hsts = true
	}

	// API routes get session loading, CSRF and origin checks, and no-store.
	api := http.NewServeMux()
	api.HandleFunc("/api/v1/", apiNotFound)
	authH := &authAPI{svc: d.Auth, sessions: d.Sessions, clientIP: d.ClientIP, config: authConfig(d), log: d.Log}
	authH.register(api)
	(&groupsAPI{groups: d.Groups, invites: d.Invites, log: d.Log}).register(api)
	(&invitesAPI{svc: d.Invites, auth: authH, log: d.Log}).register(api)
	(&adminAPI{users: d.Users, invites: d.Invites, settings: d.Settings, log: d.Log}).register(api)
	registerStoreRoutes(api, d.Store, d.Log)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz(d.DB))
	mux.Handle("/api/v1/", noStore(d.Sessions.Middleware(api)))
	mux.Handle("/img/", imagesHandler(d.Store))
	if prefix := d.Kratos.ProxyPath(); prefix != "" {
		mux.Handle(prefix+"/", noStore(d.Sessions.CrossOrigin(newKratosProxy(d, prefix))))
	}
	mux.Handle("/", spaHandler(d.Dist))

	var h http.Handler = mux
	h = securityHeaders(hsts, contentSecurityPolicy(kratosOrigin(d.Kratos)), h)
	h = logRequests(d.Log, h)
	h = recoverPanics(d.Log, h)
	return h
}

func authConfig(d Deps) authConfigJSON {
	c := authConfigJSON{KratosPublicURL: d.Kratos.PublicURL, InviteSignup: d.Invites.SignupAllowed()}
	if d.Kratos.PortalSettingsURL != "" {
		c.PortalSettingsURL = &d.Kratos.PortalSettingsURL
	}
	return c
}

// kratosOrigin is the origin of a central Kratos, or "" for the proxied one.
func kratosOrigin(k config.KratosConfig) string {
	u, err := url.Parse(k.PublicURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// NewServer returns an http.Server with conservative timeouts.
func NewServer(addr string, h http.Handler, log *slog.Logger) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		// No WriteTimeout: the image proxy streams responses and enforces its
		// own per-request deadlines.
	}
}

func healthz(conn *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		w.Header().Set("Cache-Control", "no-store")
		if err := conn.PingContext(ctx); err != nil {
			WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func apiNotFound(w http.ResponseWriter, _ *http.Request) {
	WriteError(w, http.StatusNotFound, "not_found", "The requested resource was not found.")
}

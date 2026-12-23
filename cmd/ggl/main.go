// SPDX-License-Identifier: AGPL-3.0-or-later

// Command ggl is the GeekGameLibrary server.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/config"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/crypto"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/groups"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/httpapi"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/invites"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/settings"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/users"
	"github.com/GokhanOfficial/GeekGameLibrary/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const shutdownTimeout = 15 * time.Second

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "serve":
		return serve(getenv, stderr)
	case "healthcheck":
		return healthcheck(getenv, stderr)
	case "backup":
		return backup(args[1:], getenv, stdout, stderr)
	case "link-user":
		return linkUser(args[1:], getenv, stdout, stderr)
	case "dev-seed": // hidden: gated by GGL_DEV_SEED=1, see devseed.go
		return devSeed(getenv, stdout, stderr)
	case "version", "--version", "-v":
		fmt.Fprintln(stdout, "ggl", version)
		return 0
	case "help", "--help", "-h":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "ggl: unknown command %q\n\n", cmd)
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage: ggl [command]

Commands:
  serve        Run the server (default)
  healthcheck  Probe the local server's /healthz and exit 0 or 1
  backup       Copy the database while the server runs, and print the path:
               ggl backup [--dir <directory>] [--keep <count>]
  link-user    Link an existing user to a Kratos identity:
               ggl link-user <username> <identity-id>
  version      Print the version

Configuration is read from environment variables; see .env.example.
`)
}

func newLogger(w io.Writer, format string) *slog.Logger {
	if format == "json" {
		return slog.New(slog.NewJSONHandler(w, nil))
	}
	return slog.New(slog.NewTextHandler(w, nil))
}

func serve(getenv func(string) string, stderr io.Writer) int {
	cfg, err := config.Load(getenv, config.Options{RequireMasterKey: true, RequireKratos: true})
	if err != nil {
		fmt.Fprintf(stderr, "ggl: configuration error: %v\n", err)
		return 1
	}
	log := newLogger(stderr, cfg.LogFormat)
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := runServer(ctx, cfg, getenv, log); err != nil {
		log.Error("fatal", "err", err)
		return 1
	}
	return 0
}

// fixedSettings exposes process configuration as locked admin-panel values (D20).
func fixedSettings(cfg config.Config) map[string]settings.Fixed {
	fixed := map[string]settings.Fixed{
		settings.KeyGiveawaySources: {
			Value:  strings.Join(cfg.EnabledGiveawaySources(), ","),
			Source: string(cfg.Source(config.SettingGiveawaySources)),
		},
	}
	if raw, src, ok := cfg.SyncIntervalOverride(); ok {
		fixed[settings.KeySyncInterval] = settings.Fixed{Value: raw, Source: string(src)}
	}
	return fixed
}

func runServer(ctx context.Context, cfg config.Config, getenv func(string) string, log *slog.Logger) error {
	conn, err := db.Open(ctx, cfg.DataDir)
	if err != nil {
		return err
	}
	defer conn.Close()

	applied, snapshot, err := db.Upgrade(ctx, conn, cfg.DataDir)
	if snapshot != "" {
		log.Info("backed up the database before migrating", "path", snapshot)
	}
	if err != nil {
		return err
	}

	// Subkeys are derived once; the master key is not used directly anywhere.
	keys, err := crypto.DeriveKeys(cfg.MasterKey)
	if err != nil {
		return err
	}

	limiter := auth.NewLoginLimiter(auth.DefaultLimiterConfig)
	// Invalid invite-token attempts get a budget of their own, so spraying
	// invite links cannot lock real users out of logging in.
	inviteLimiter := auth.NewLoginLimiter(auth.DefaultInviteLimiterConfig)
	if w := cfg.ProxyWarning(); w != "" {
		log.Warn(w)
	}
	if cfg.TrustCFConnectingIP && len(cfg.TrustedProxies) == 0 {
		log.Warn(config.EnvTrustCFConnectingIP + " has no effect while " + config.EnvTrustedProxies + " is empty")
	}
	if old := config.RemovedEnv(getenv); len(old) > 0 {
		log.Warn("these variables no longer do anything and can be removed: sign-in is handled by Ory Kratos", "variables", strings.Join(old, ", "))
	}
	sessionOpts := auth.SessionOptions{Log: log}
	if u, err := url.Parse(cfg.BaseURL); err == nil && cfg.BaseURL != "" {
		sessionOpts.TrustedOrigins = []string{u.Scheme + "://" + u.Host}
	}

	admins := auth.AdminPolicy{RoleName: cfg.Kratos.AdminRoleName, Emails: cfg.Kratos.AdminEmails}
	authSvc := auth.NewService(auth.ServiceDeps{DB: conn, Admins: admins, Log: log})
	kratosClient := kratos.NewClient(cfg.Kratos.InternalURL, nil)
	inviteDeps := invites.Deps{DB: conn, Auth: authSvc, Limiter: inviteLimiter, BaseURL: cfg.BaseURL}
	if cfg.Kratos.ProxyPath() != "" {
		// Only the bundled Kratos takes sign-ups, and only through invites.
		inviteDeps.Registrar = kratosClient
	}
	log.Info("sign-in through ory kratos", "public_url", cfg.Kratos.PublicURL, "proxied", cfg.Kratos.ProxyPath() != "")
	settingsSvc, err := settings.New(conn, settings.Options{Getenv: getenv, Fixed: fixedSettings(cfg)})
	if err != nil {
		return fmt.Errorf("configuration error: %w", err)
	}
	store, err := newStoreServices(conn, cfg, keys, settingsSvc, log)
	if err != nil {
		return err
	}

	handler := httpapi.NewHandler(httpapi.Deps{
		DB:       conn,
		Log:      log,
		Dist:     web.Dist(),
		BaseURL:  cfg.BaseURL,
		Auth:     authSvc,
		Sessions: auth.NewSessions(authSvc, kratos.NewValidator(kratosClient, 0, nil), keys.CSRF, sessionOpts),
		ClientIP: auth.NewClientIP(cfg.TrustedProxies, cfg.TrustCFConnectingIP),
		Kratos:   cfg.Kratos,

		LoginLimiter: limiter,

		Groups:   groups.New(conn, nil),
		Invites:  invites.New(inviteDeps),
		Users:    users.New(conn, nil).WithAccountUnlinker(store.deps.Accounts),
		Settings: settingsSvc,
		Store:    store.deps,
	})
	srv := httpapi.NewServer(cfg.Listen, handler, log)

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Listen, err)
	}
	log.Info("starting",
		"version", version,
		"listen", ln.Addr().String(),
		"data_dir", cfg.DataDir,
		"migrations_applied", applied,
	)

	// Background jobs stop with bgCtx and are awaited before the DB closes.
	bgCtx, stopBg := context.WithCancel(context.Background())
	var bg sync.WaitGroup
	defer func() {
		stopBg()
		bg.Wait()
	}()
	janitor := auth.NewJanitor(conn, limiter, nil, log).WithLimiters(inviteLimiter)
	bg.Go(func() { janitor.Run(bgCtx, auth.DefaultJanitorInterval) })
	store.start(bgCtx, &bg)

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}

// healthcheck probes the local /healthz. It exists because the distroless
// runtime image has no curl.
func healthcheck(getenv func(string) string, stderr io.Writer) int {
	cfg, err := config.Load(getenv, config.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "ggl healthcheck: %v\n", err)
		return 1
	}
	url, err := healthURL(cfg.Listen)
	if err != nil {
		fmt.Fprintf(stderr, "ggl healthcheck: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		fmt.Fprintf(stderr, "ggl healthcheck: %v\n", err)
		return 1
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintf(stderr, "ggl healthcheck: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "ggl healthcheck: unexpected status %d\n", resp.StatusCode)
		return 1
	}
	return 0
}

// healthURL turns a listen address such as ":8080" or "0.0.0.0:8080" into the
// loopback health URL.
func healthURL(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("invalid listen address %q: %w", listen, err)
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz", nil
}

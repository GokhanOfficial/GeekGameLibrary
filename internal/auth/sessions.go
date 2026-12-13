// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/httpjson"
)

// Cookie and header names. Over https the cookies carry the __Host- prefix, so
// browsers refuse a copy planted from a sibling subdomain or over plain http
// (Secure, Path=/ and no Domain are required for the prefix). Plain-http
// development keeps the unprefixed names, which cannot be Secure.
const (
	SessionCookie     = "ggl_session"
	CSRFCookie        = "ggl_csrf"
	HostSessionCookie = "__Host-" + SessionCookie
	HostCSRFCookie    = "__Host-" + CSRFCookie
	CSRFHeader        = "X-CSRF-Token"
)

// CookieNames returns the session and CSRF cookie names for a deployment.
// The SPA does not need them: it reads the CSRF token from /auth/me.
func CookieNames(secure bool) (session, csrf string) {
	if secure {
		return HostSessionCookie, HostCSRFCookie
	}
	return SessionCookie, CSRFCookie
}

// Session defaults.
const (
	DefaultSessionTTL    = 30 * 24 * time.Hour
	DefaultTouchInterval = 10 * time.Minute
	tokenBytes           = 32
	maxUserAgentBytes    = 256
)

var (
	// ErrNoSession means the token is unknown, expired, revoked or belongs to
	// a disabled user.
	ErrNoSession = errors.New("auth: no valid session")
	// ErrNotFound means the resource does not exist or is not the caller's.
	ErrNotFound = errors.New("auth: not found")
)

// SessionOptions configure Sessions. Zero values take the defaults.
type SessionOptions struct {
	TTL           time.Duration // sliding lifetime (30 days)
	TouchInterval time.Duration // minimum time between last_seen/expiry writes (10 minutes)
	Secure        bool          // set the Secure cookie flag (when GGL_BASE_URL is https)
	// TrustedOrigins are extra origins (scheme://host[:port]) allowed on
	// unsafe requests, typically the GGL_BASE_URL origin.
	TrustedOrigins []string
	Now            func() time.Time
	Log            *slog.Logger
}

// Sessions manages server-side sessions. The cookie carries a random 32-byte
// token; the database stores only its SHA-256. The CSRF token for a session
// is HMAC-SHA256(csrfKey, token hash), so it needs no storage and changes
// with every session.
type Sessions struct {
	db      *sql.DB
	q       *sqlc.Queries
	csrfKey []byte
	opts    SessionOptions
	cop     *http.CrossOriginProtection
	log     *slog.Logger
}

// NewSessions returns a session manager. csrfKey is the HKDF "csrf" subkey.
func NewSessions(db *sql.DB, csrfKey []byte, opts SessionOptions) *Sessions {
	if opts.TTL <= 0 {
		opts.TTL = DefaultSessionTTL
	}
	if opts.TouchInterval <= 0 {
		opts.TouchInterval = DefaultTouchInterval
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	cop := http.NewCrossOriginProtection()
	for _, o := range opts.TrustedOrigins {
		if err := cop.AddTrustedOrigin(o); err != nil {
			log.Warn("ignoring invalid trusted origin", "origin", o)
		}
	}
	return &Sessions{db: db, q: sqlc.New(db), csrfKey: csrfKey, opts: opts, cop: cop, log: log}
}

// CreatedSession describes a new session.
type CreatedSession struct {
	ID        int64
	CSRFToken string
}

// Create starts a session for userID, stores it and sets the session and CSRF
// cookies on w. Callers must have verified the user (password, invite).
func (s *Sessions) Create(ctx context.Context, w http.ResponseWriter, r *http.Request, userID int64) (CreatedSession, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return CreatedSession{}, fmt.Errorf("auth: session token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	hash := hashToken(token)
	now := s.opts.Now()
	expires := now.Add(s.opts.TTL)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CreatedSession{}, fmt.Errorf("auth: begin session: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := s.q.WithTx(tx)
	id, err := q.CreateSession(ctx, sqlc.CreateSessionParams{
		TokenHash:  hash,
		UserID:     userID,
		CreatedAt:  now.Unix(),
		ExpiresAt:  expires.Unix(),
		LastSeenAt: now.Unix(),
		UserAgent:  truncateUA(r.UserAgent()),
	})
	if err != nil {
		return CreatedSession{}, fmt.Errorf("auth: create session: %w", err)
	}
	if err := q.PruneUserSessions(ctx, sqlc.PruneUserSessionsParams{UserID: userID, ExpiresAt: now.Unix()}); err != nil {
		return CreatedSession{}, fmt.Errorf("auth: prune sessions: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return CreatedSession{}, fmt.Errorf("auth: commit session: %w", err)
	}
	csrf := s.csrfToken(hash)
	s.setCookies(w, token, csrf)
	return CreatedSession{ID: id, CSRFToken: csrf}, nil
}

// Destroy deletes the request's current session, if any, and clears the
// cookies. Used by logout.
func (s *Sessions) Destroy(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	ClearCookies(w, s.opts.Secure)
	if p, ok := PrincipalFrom(ctx); ok {
		if err := s.q.DeleteSession(ctx, p.SessionID); err != nil {
			return fmt.Errorf("auth: delete session: %w", err)
		}
	}
	return nil
}

// RevokeAllForUser deletes all of the user's sessions, except exceptSessionID
// when given. Use it on password change, password reset and user disable.
func (s *Sessions) RevokeAllForUser(ctx context.Context, userID int64, exceptSessionID *int64) error {
	return revokeAll(ctx, s.q, userID, exceptSessionID)
}

func revokeAll(ctx context.Context, q *sqlc.Queries, userID int64, except *int64) error {
	var err error
	if except != nil {
		err = q.DeleteUserSessionsExcept(ctx, sqlc.DeleteUserSessionsExceptParams{UserID: userID, ID: *except})
	} else {
		err = q.DeleteUserSessions(ctx, userID)
	}
	if err != nil {
		return fmt.Errorf("auth: revoke sessions: %w", err)
	}
	return nil
}

// RevokeForUser deletes one session if it belongs to userID; otherwise it
// returns ErrNotFound.
func (s *Sessions) RevokeForUser(ctx context.Context, userID, sessionID int64) error {
	n, err := s.q.DeleteUserSession(ctx, sqlc.DeleteUserSessionParams{ID: sessionID, UserID: userID})
	if err != nil {
		return fmt.Errorf("auth: revoke session: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// SessionInfo is one of a user's active sessions.
type SessionInfo struct {
	ID         int64
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
	UserAgent  string
}

// List returns the user's unexpired sessions, most recently used first.
func (s *Sessions) List(ctx context.Context, userID int64) ([]SessionInfo, error) {
	rows, err := s.q.ListUserSessions(ctx, sqlc.ListUserSessionsParams{UserID: userID, ExpiresAt: s.opts.Now().Unix()})
	if err != nil {
		return nil, fmt.Errorf("auth: list sessions: %w", err)
	}
	out := make([]SessionInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, SessionInfo{
			ID:         r.ID,
			CreatedAt:  time.Unix(r.CreatedAt, 0).UTC(),
			LastSeenAt: time.Unix(r.LastSeenAt, 0).UTC(),
			ExpiresAt:  time.Unix(r.ExpiresAt, 0).UTC(),
			UserAgent:  r.UserAgent,
		})
	}
	return out, nil
}

// Middleware authenticates API requests:
//   - unsafe methods from a cross-origin browser context are rejected (403
//     cross_origin) using Sec-Fetch-Site / Origin; this is the only CSRF
//     defense for unauthenticated endpoints such as login and setup;
//   - a valid session cookie (ggl_session, __Host-ggl_session over https) puts the Principal into the context; an
//     invalid one is cleared and the request continues anonymously;
//   - with a session, unsafe methods also need X-CSRF-Token equal to the
//     session's CSRF token (403 csrf_invalid).
func (s *Sessions) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unsafe := !isSafeMethod(r.Method)
		if unsafe {
			if err := s.cop.Check(r); err != nil {
				httpjson.Error(w, http.StatusForbidden, "cross_origin", "Cross-origin requests are not allowed.")
				return
			}
		}
		sessionName, _ := CookieNames(s.opts.Secure)
		c, err := r.Cookie(sessionName)
		if err != nil || c.Value == "" {
			next.ServeHTTP(w, r)
			return
		}
		p, csrf, err := s.lookup(r.Context(), w, c.Value)
		switch {
		case errors.Is(err, ErrNoSession):
			ClearCookies(w, s.opts.Secure)
			next.ServeHTTP(w, r)
			return
		case err != nil:
			s.log.ErrorContext(r.Context(), "session lookup failed", "err", err)
			httpjson.Error(w, http.StatusInternalServerError, "internal", "Internal server error.")
			return
		}
		if unsafe && !validCSRF(r.Header.Get(CSRFHeader), csrf) {
			httpjson.Error(w, http.StatusForbidden, "csrf_invalid", "Missing or invalid CSRF token. Reload the page and try again.")
			return
		}
		next.ServeHTTP(w, r.WithContext(withSession(r.Context(), p, csrf)))
	})
}

// lookup resolves a raw cookie token. It rejects unknown and expired sessions
// and disabled users, and slides the expiry at most once per TouchInterval,
// re-sending the cookies on w (when non-nil) with the new lifetime.
func (s *Sessions) lookup(ctx context.Context, w http.ResponseWriter, token string) (Principal, string, error) {
	if token == "" || len(token) > 128 {
		return Principal{}, "", ErrNoSession
	}
	hash := hashToken(token)
	row, err := s.q.GetSessionByTokenHash(ctx, hash)
	if errors.Is(err, sql.ErrNoRows) {
		return Principal{}, "", ErrNoSession
	}
	if err != nil {
		return Principal{}, "", fmt.Errorf("auth: session lookup: %w", err)
	}
	now := s.opts.Now()
	if row.ExpiresAt <= now.Unix() || row.DisabledAt.Valid {
		return Principal{}, "", ErrNoSession
	}
	csrf := s.csrfToken(hash)
	if now.Unix()-row.LastSeenAt >= int64(s.opts.TouchInterval/time.Second) {
		err := s.q.TouchSession(ctx, sqlc.TouchSessionParams{
			LastSeenAt: now.Unix(),
			ExpiresAt:  now.Add(s.opts.TTL).Unix(),
			ID:         row.ID,
		})
		if err != nil {
			// Not fatal: the session is still valid until its stored expiry.
			s.log.WarnContext(ctx, "session touch failed", "err", err)
		} else if w != nil {
			s.setCookies(w, token, csrf)
		}
	}
	return Principal{UserID: row.UserID, Role: row.Role, SessionID: row.ID}, csrf, nil
}

func (s *Sessions) csrfToken(tokenHash []byte) string {
	m := hmac.New(sha256.New, s.csrfKey)
	m.Write(tokenHash)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func validCSRF(got, want string) bool {
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func (s *Sessions) setCookies(w http.ResponseWriter, token, csrf string) {
	maxAge := int(s.opts.TTL / time.Second)
	sessionName, csrfName := CookieNames(s.opts.Secure)
	// Secure follows GGL_BASE_URL so plain-http development still works.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is set whenever the instance is served over https
		Name: sessionName, Value: token, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: s.opts.Secure, SameSite: http.SameSiteLaxMode,
	})
	// The SPA gets the token from /auth/me and echoes it in X-CSRF-Token. The
	// cookie is kept as a non-HttpOnly convenience for plain-http development
	// clients; nothing on the server reads it.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: must be readable by JS (double-submit token); Secure follows GGL_BASE_URL
		Name: csrfName, Value: csrf, Path: "/", MaxAge: maxAge,
		HttpOnly: false, Secure: s.opts.Secure, SameSite: http.SameSiteLaxMode,
	})
}

// ClearCookies expires the session and CSRF cookies. Over https it also
// expires the pre-prefix names that earlier versions set.
func ClearCookies(w http.ResponseWriter, secure bool) {
	names := []string{SessionCookie, CSRFCookie}
	if secure {
		names = []string{HostSessionCookie, HostCSRFCookie, SessionCookie, CSRFCookie}
	}
	for _, name := range names {
		http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: expiring cookie; Secure follows GGL_BASE_URL
			Name: name, Value: "", Path: "/", MaxAge: -1,
			HttpOnly: name == SessionCookie || name == HostSessionCookie, Secure: secure, SameSite: http.SameSiteLaxMode,
		})
	}
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func isSafeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

func truncateUA(ua string) string {
	if len(ua) <= maxUserAgentBytes {
		return ua
	}
	ua = ua[:maxUserAgentBytes]
	for !utf8.ValidString(ua) {
		ua = ua[:len(ua)-1]
	}
	return strings.TrimSpace(ua)
}

// SPDX-License-Identifier: AGPL-3.0-or-later

// Package kratostest is an in-memory stand-in for the parts of the Ory Kratos
// public API the app uses. Response shapes follow Kratos v1.3.1.
package kratostest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Identity is a fake Kratos identity.
type Identity struct {
	ID       string
	Email    string
	Username string
	Name     string
	Verified bool
	Password string
	// Metadata is metadata_public.
	Metadata map[string]any
	// State defaults to "active".
	State string
}

// Session is a fake session.
type Session struct {
	ID         string
	IdentityID string
	Active     bool
	// NeedsSecondFactor makes whoami answer session_aal2_required.
	NeedsSecondFactor bool
	ExpiresAt         time.Time
}

// Server is the fake. Methods are safe for concurrent use.
type Server struct {
	*httptest.Server

	mu         sync.Mutex
	next       int
	identities map[string]*Identity
	sessions   map[string]*Session // by cookie value
	whoami     int
	down       bool
	hold       chan struct{}
	noSignup   bool
	last       *http.Request
}

// New starts a fake Kratos and stops it with the test.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{identities: map[string]*Identity{}, sessions: map[string]*Session{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /sessions/whoami", s.handleWhoami)
	mux.HandleFunc("GET /self-service/registration/api", s.handleRegistrationFlow)
	mux.HandleFunc("POST /self-service/registration", s.handleRegister)
	mux.HandleFunc("DELETE /self-service/logout/api", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /self-service/login/browser", func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "csrf_token_test", Value: "csrf", Path: "/"}) //nolint:gosec // G124: tests run over plain http
		reply(w, http.StatusOK, map[string]any{"id": "flow-1", "ui": map[string]any{"nodes": []any{}}})
	})
	mux.HandleFunc("POST /self-service/login", s.handleLogin)
	mux.HandleFunc("GET /self-service/logout", s.handleLogout)
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		down, hold := s.down, s.hold
		s.last = r.Clone(r.Context())
		s.mu.Unlock()
		if hold != nil && r.URL.Path == "/sessions/whoami" {
			defer func() { <-hold }()
		}
		if down {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, id string) {
	reply(w, status, map[string]any{"error": map[string]any{"id": id, "code": status}})
}

// AddIdentity stores id, generating an ID when it has none, and returns the ID.
func (s *Server) AddIdentity(id Identity) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addIdentity(id)
}

func (s *Server) addIdentity(id Identity) string {
	if id.ID == "" {
		s.next++
		id.ID = fmt.Sprintf("00000000-0000-4000-8000-%012d", s.next)
	}
	s.identities[id.ID] = &id
	return id.ID
}

// Update changes an identity in place.
func (s *Server) Update(identityID string, change func(*Identity)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s.identities[identityID])
}

// SignIn opens an active session and returns its cookie value.
func (s *Server) SignIn(identityID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.signIn(identityID)
}

func (s *Server) signIn(identityID string) string {
	s.next++
	cookie := fmt.Sprintf("cookie-%d", s.next)
	s.sessions[cookie] = &Session{ID: fmt.Sprintf("session-%d", s.next), IdentityID: identityID, Active: true, ExpiresAt: time.Now().Add(24 * time.Hour)}
	return cookie
}

// UpdateSession changes the session behind a cookie value.
func (s *Server) UpdateSession(cookie string, change func(*Session)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s.sessions[cookie])
}

// Revoke ends the session behind a cookie value.
func (s *Server) Revoke(cookie string) {
	s.UpdateSession(cookie, func(x *Session) { x.Active = false })
}

// SetDown makes every request fail with 502.
func (s *Server) SetDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

// HoldWhoami makes whoami compute its answer at once but send it only after
// the returned function is called.
func (s *Server) HoldWhoami() (release func()) {
	ch := make(chan struct{})
	s.mu.Lock()
	s.hold = ch
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.hold = nil
		s.mu.Unlock()
		close(ch)
	}
}

// DisableRegistration turns sign-ups off.
func (s *Server) DisableRegistration() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noSignup = true
}

// WhoamiCalls counts whoami requests.
func (s *Server) WhoamiCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.whoami
}

// LastRequest returns the headers and URL of the most recent request.
func (s *Server) LastRequest() *http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

func (s *Server) handleWhoami(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.whoami++
	c, err := r.Cookie("ory_kratos_session")
	if err != nil {
		fail(w, http.StatusUnauthorized, "session_inactive")
		return
	}
	sess := s.sessions[c.Value]
	if sess == nil {
		fail(w, http.StatusUnauthorized, "session_inactive")
		return
	}
	if sess.NeedsSecondFactor {
		fail(w, http.StatusForbidden, "session_aal2_required")
		return
	}
	id := s.identities[sess.IdentityID]
	state := id.State
	if state == "" {
		state = "active"
	}
	reply(w, http.StatusOK, map[string]any{
		"id": sess.ID, "active": sess.Active, "expires_at": sess.ExpiresAt,
		"identity": map[string]any{
			"id": id.ID, "state": state,
			"traits": map[string]any{"email": id.Email, "username": id.Username, "name": id.Name},
			"verifiable_addresses": []any{
				map[string]any{"value": strings.ToLower(id.Email), "verified": id.Verified, "via": "email"},
			},
			"metadata_public": id.Metadata,
		},
	})
}

func (s *Server) handleRegistrationFlow(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noSignup {
		fail(w, http.StatusBadRequest, "self_service_flow_disabled")
		return
	}
	reply(w, http.StatusOK, map[string]any{"id": "reg-1", "ui": map[string]any{}})
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
		Traits   struct{ Email, Username, Name string }
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	s.mu.Lock()
	defer s.mu.Unlock()
	node := func(name string) {
		reply(w, http.StatusBadRequest, map[string]any{"id": "reg-1", "ui": map[string]any{"nodes": []any{
			map[string]any{"attributes": map[string]any{"name": name}, "messages": []any{map[string]any{"id": 4000001, "type": "error"}}},
		}}})
	}
	if !strings.Contains(in.Traits.Email, "@") {
		node("traits.email")
		return
	}
	if strings.Contains(in.Password, "breached") {
		node("password")
		return
	}
	for _, id := range s.identities {
		if strings.EqualFold(id.Email, in.Traits.Email) || strings.EqualFold(id.Username, in.Traits.Username) {
			reply(w, http.StatusBadRequest, map[string]any{"id": "reg-1", "ui": map[string]any{"messages": []any{map[string]any{"id": 4000007, "type": "error"}}}})
			return
		}
	}
	id := s.addIdentity(Identity{Email: in.Traits.Email, Username: in.Traits.Username, Name: in.Traits.Name, Password: in.Password})
	reply(w, http.StatusOK, map[string]any{"identity": map[string]any{"id": id}, "session_token": "token"})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var in struct{ Identifier, Password string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.identities {
		if id.Password != "" && id.Password == in.Password && (strings.EqualFold(id.Username, in.Identifier) || strings.EqualFold(id.Email, in.Identifier)) {
			http.SetCookie(w, &http.Cookie{Name: "ory_kratos_session", Value: s.signIn(id.ID), Path: "/", HttpOnly: true}) //nolint:gosec // G124: tests run over plain http
			reply(w, http.StatusOK, map[string]any{"session": map[string]any{"active": true}})
			return
		}
	}
	reply(w, http.StatusBadRequest, map[string]any{"id": "flow-1", "ui": map[string]any{"messages": []any{map[string]any{"id": 4000006, "type": "error"}}}})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("ory_kratos_session"); err == nil {
		s.mu.Lock()
		delete(s.sessions, c.Value)
		s.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: "ory_kratos_session", Path: "/", MaxAge: -1}) //nolint:gosec // G124: tests run over plain http
	w.WriteHeader(http.StatusNoContent)
}

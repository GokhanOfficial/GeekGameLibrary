// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
)

// authAPI holds the account endpoints. Signing in and out happens between the
// browser and Ory Kratos; these handlers only describe the result.
type authAPI struct {
	svc      *auth.Service
	sessions *auth.Sessions
	clientIP *auth.ClientIP
	config   authConfigJSON
	log      *slog.Logger
}

// authConfigJSON tells the SPA where to sign in.
type authConfigJSON struct {
	KratosPublicURL   string  `json:"kratosPublicUrl"`
	PortalSettingsURL *string `json:"portalSettingsUrl"`
	// InviteSignup is true when invite links can create accounts.
	InviteSignup bool `json:"inviteSignup"`
}

func (a *authAPI) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/auth/config", a.authConfig)
	mux.HandleFunc("POST /api/v1/auth/logout", a.logout)
	mux.Handle("GET /api/v1/auth/me", auth.RequireUser(http.HandlerFunc(a.me)))
	mux.Handle("PATCH /api/v1/me", auth.RequireUser(http.HandlerFunc(a.patchMe)))
}

// userJSON is the public view of a user (docs/api.md `User`).
type userJSON struct {
	ID             int64   `json:"id"`
	Username       string  `json:"username"`
	DisplayName    string  `json:"displayName"`
	Role           string  `json:"role"`
	Locale         *string `json:"locale"`
	Theme          string  `json:"theme"`
	AvatarHue      int64   `json:"avatarHue"`
	DefaultGroupID *int64  `json:"defaultGroupId"`
	HideObscure    bool    `json:"hideObscure"`
}

func toUserJSON(u sqlc.User) userJSON {
	out := userJSON{
		ID: u.ID, Username: u.Username, DisplayName: u.DisplayName, Role: u.Role,
		Theme: u.Theme, AvatarHue: u.AvatarHue, HideObscure: u.HideObscure != 0,
	}
	if u.Locale.Valid {
		out.Locale = &u.Locale.String
	}
	if u.DefaultGroupID.Valid {
		out.DefaultGroupID = &u.DefaultGroupID.Int64
	}
	return out
}

func (a *authAPI) authConfig(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, a.config)
}

// logout drops the session from the whoami cache. The browser calls it right
// before it ends the session at Kratos.
func (a *authAPI) logout(w http.ResponseWriter, r *http.Request) {
	a.sessions.Forget(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

func (a *authAPI) me(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	u, err := a.svc.User(r.Context(), p.UserID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"user": toUserJSON(u), "csrfToken": auth.CSRFTokenFrom(r.Context())})
}

func (a *authAPI) patchMe(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DisplayName *string         `json:"displayName"`
		Locale      json.RawMessage `json:"locale"` // absent, null or a string
		Theme       *string         `json:"theme"`
		AvatarHue   *int64          `json:"avatarHue"`
		// DefaultGroupID: absent, null (clear) or a group id I belong to.
		DefaultGroupID json.RawMessage `json:"defaultGroupId"`
		HideObscure    *bool           `json:"hideObscure"`
	}
	if !decode(w, r, &in) {
		return
	}
	up := auth.ProfileUpdate{DisplayName: in.DisplayName, Theme: in.Theme, AvatarHue: in.AvatarHue, HideObscure: in.HideObscure}
	if in.Locale != nil {
		up.LocaleSet = true
		if string(in.Locale) != "null" {
			var loc string
			if err := json.Unmarshal(in.Locale, &loc); err != nil {
				WriteError(w, http.StatusBadRequest, "locale_invalid", "Locale must be one of: en, tr.")
				return
			}
			up.Locale = &loc
		}
	}
	if in.DefaultGroupID != nil {
		up.DefaultGroupSet = true
		if string(in.DefaultGroupID) != "null" {
			var gid int64
			if err := json.Unmarshal(in.DefaultGroupID, &gid); err != nil {
				WriteError(w, http.StatusBadRequest, "default_group_invalid", "Choose a group you belong to.")
				return
			}
			up.DefaultGroupID = &gid
		}
	}
	p, _ := auth.PrincipalFrom(r.Context())
	u, err := a.svc.UpdateProfile(r.Context(), p.UserID, up)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"user": toUserJSON(u)})
}

func (a *authAPI) fail(w http.ResponseWriter, r *http.Request, err error) {
	failRequest(a.log, w, r, err)
}

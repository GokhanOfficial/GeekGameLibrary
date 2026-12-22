// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/invites"
)

// invitesAPI holds the invite-link endpoints used by recipients: preview,
// accept and sign-up. Creating and revoking invites lives with groups and
// the admin API.
type invitesAPI struct {
	svc  *invites.Service
	auth *authAPI
	log  *slog.Logger
}

func (a *invitesAPI) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/invites/{token}", a.preview)
	mux.Handle("POST /api/v1/invites/{token}/accept", auth.RequireUser(http.HandlerFunc(a.accept)))
	mux.HandleFunc("POST /api/v1/invites/{token}/signup", a.signup)
}

func (a *invitesAPI) fail(w http.ResponseWriter, r *http.Request, err error) {
	failRequest(a.log, w, r, err)
}

// preview is public and reveals only the kind and group name of a valid
// link; every invalid link gets the identical response.
func (a *invitesAPI) preview(w http.ResponseWriter, r *http.Request) {
	p, err := a.svc.Preview(r.Context(), r.PathValue("token"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := struct {
		Kind      *string `json:"kind"`
		GroupName *string `json:"groupName"`
		Valid     bool    `json:"valid"`
	}{Valid: p.Valid}
	if p.Valid {
		out.Kind = &p.Kind
		if p.GroupName != "" {
			out.GroupName = &p.GroupName
		}
	}
	WriteJSON(w, http.StatusOK, out)
}

func (a *invitesAPI) accept(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	j, err := a.svc.Accept(r.Context(), a.auth.clientIP.Resolve(r), p.UserID, r.PathValue("token"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"group": map[string]any{"id": j.GroupID, "name": j.GroupName}})
}

// signup creates the account; the browser then signs in through Kratos like
// anyone else.
func (a *invitesAPI) signup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username    string `json:"username"`
		DisplayName string `json:"displayName"`
		Email       string `json:"email"`
		Password    string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	u, err := a.svc.Signup(r.Context(), a.auth.clientIP.Resolve(r), r.PathValue("token"), invites.SignupInput{
		Username: in.Username, DisplayName: in.DisplayName, Email: in.Email, Password: in.Password,
	})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, map[string]any{"user": toUserJSON(u)})
}

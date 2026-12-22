// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/invites"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/settings"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/users"
)

// adminAPI holds the instance-admin endpoints for users, instance invites and
// runtime settings. Every route requires the admin role.
type adminAPI struct {
	users    *users.Service
	invites  *invites.Service
	settings *settings.Service
	log      *slog.Logger
}

func (a *adminAPI) register(mux *http.ServeMux) {
	admin := func(h http.HandlerFunc) http.Handler { return auth.RequireAdmin(h) }
	mux.Handle("GET /api/v1/admin/users", admin(a.listUsers))
	mux.Handle("PATCH /api/v1/admin/users/{id}", admin(a.patchUser))
	mux.Handle("DELETE /api/v1/admin/users/{id}", admin(a.deleteUser))
	mux.Handle("GET /api/v1/admin/invites", admin(a.listInvites))
	mux.Handle("POST /api/v1/admin/invites", admin(a.createInvite))
	mux.Handle("DELETE /api/v1/admin/invites/{id}", admin(a.revokeInvite))
	mux.Handle("GET /api/v1/admin/settings", admin(a.getSettings))
	mux.Handle("PATCH /api/v1/admin/settings", admin(a.patchSettings))
}

func (a *adminAPI) fail(w http.ResponseWriter, r *http.Request, err error) {
	failRequest(a.log, w, r, err)
}

type adminUserJSON struct {
	ID          int64      `json:"id"`
	Username    string     `json:"username"`
	DisplayName string     `json:"displayName"`
	Role        string     `json:"role"`
	AvatarHue   int64      `json:"avatarHue"`
	InvitedBy   *int64     `json:"invitedBy"`
	CreatedAt   time.Time  `json:"createdAt"`
	Disabled    bool       `json:"disabled"`
	DisabledAt  *time.Time `json:"disabledAt"`
	GroupCount  int64      `json:"groupCount"`
}

func toAdminUserJSON(u users.User) adminUserJSON {
	return adminUserJSON{
		ID: u.ID, Username: u.Username, DisplayName: u.DisplayName, Role: u.Role, AvatarHue: u.AvatarHue,
		InvitedBy: u.InvitedBy, CreatedAt: u.CreatedAt, Disabled: u.DisabledAt != nil, DisabledAt: u.DisabledAt,
		GroupCount: u.GroupCount,
	}
}

func (a *adminAPI) listUsers(w http.ResponseWriter, r *http.Request) {
	list, err := a.users.List(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := make([]adminUserJSON, 0, len(list))
	for _, u := range list {
		out = append(out, toAdminUserJSON(u))
	}
	WriteJSON(w, http.StatusOK, map[string]any{"users": out})
}

func (a *adminAPI) patchUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var in struct {
		Disabled *bool `json:"disabled"`
	}
	if !decode(w, r, &in) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	u, err := a.users.Patch(r.Context(), p.UserID, id, users.PatchInput{Disabled: in.Disabled})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"user": toAdminUserJSON(u)})
}

func (a *adminAPI) deleteUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	if err := a.users.Delete(r.Context(), p.UserID, id); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *adminAPI) listInvites(w http.ResponseWriter, r *http.Request) {
	// kind=instance (the default, as before), group or all.
	list, err := a.invites.ListInvites(r.Context(), r.URL.Query().Get("kind"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"invites": toInvitesJSON(list)})
}

func (a *adminAPI) createInvite(w http.ResponseWriter, r *http.Request) {
	var in createInviteBody
	if !decode(w, r, &in) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	c, err := a.invites.CreateInstanceInvite(r.Context(), p.UserID, invites.CreateInput{MaxUses: in.MaxUses, ExpiresInHours: in.ExpiresInHours})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, map[string]any{"url": c.URL, "invite": toInviteJSON(c.Invite)})
}

func (a *adminAPI) revokeInvite(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	if err := a.invites.RevokeInvite(r.Context(), id); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *adminAPI) getSettings(w http.ResponseWriter, r *http.Request) {
	all, err := a.settings.All(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, all)
}

func (a *adminAPI) patchSettings(w http.ResponseWriter, r *http.Request) {
	var in map[string]json.RawMessage
	if !decode(w, r, &in) {
		return
	}
	all, err := a.settings.Patch(r.Context(), in)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, all)
}

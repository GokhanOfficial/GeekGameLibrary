// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/giveaways"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/library"
)

type giveawayAPI struct {
	svc *giveaways.Service
	log *slog.Logger
}

func (a *giveawayAPI) register(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/giveaways", auth.RequireUser(http.HandlerFunc(a.list)))
	mux.Handle("POST /api/v1/admin/giveaways/refresh", auth.RequireAdmin(http.HandlerFunc(a.refresh)))
}

func (a *giveawayAPI) list(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	rawScope := query.Get("scope")
	if rawScope == "" {
		rawScope = "me"
	}
	scope, ok := library.ParseScope(rawScope)
	if !ok {
		notFound(w)
		return
	}
	mature := query.Get("mature")
	if mature != "" && mature != "0" && mature != "1" {
		WriteError(w, http.StatusBadRequest, "invalid_query", "Invalid query parameter: mature.")
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	out, err := a.svc.List(r.Context(), p.UserID, scope, mature == "1")
	if errors.Is(err, library.ErrNotFound) {
		notFound(w)
		return
	}
	if err != nil {
		failRequest(a.log, w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	WriteJSON(w, http.StatusOK, out)
}

func (a *giveawayAPI) refresh(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, map[string]bool{"configured": a.svc.Configured(), "queued": a.svc.Queue()})
}

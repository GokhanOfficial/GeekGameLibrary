// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/accounts"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/httpjson"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores/steam"
	syncsvc "github.com/GokhanOfficial/GeekGameLibrary/internal/sync"
)

type accountsAPI struct {
	svc  *accounts.Service
	sync *syncsvc.Service
	log  *slog.Logger
}

func (a *accountsAPI) register(mux *http.ServeMux) {
	user := func(h http.HandlerFunc) http.Handler { return auth.RequireUser(h) }
	mux.Handle("GET /api/v1/accounts", user(a.list))
	// "link/{store}" and "{id}/sync" overlap in ServeMux's eyes, so one
	// pattern dispatches both.
	mux.Handle("POST /api/v1/accounts/{first}/{second}", user(a.postTwoSegments))
	mux.Handle("POST /api/v1/accounts/link/{store}/complete", user(a.complete))
	// The Steam return URL is a top-level browser navigation: it answers with
	// redirects (also for a missing session), never JSON.
	mux.HandleFunc("GET /api/v1/accounts/link/steam/callback", a.steamCallback)
	mux.Handle("PUT /api/v1/accounts/{id}/steam-api-key", user(a.setSteamKey))
	mux.Handle("DELETE /api/v1/accounts/{id}/steam-api-key", user(a.clearSteamKey))
	mux.Handle("DELETE /api/v1/accounts/{id}", user(a.remove))
	mux.Handle("GET /api/v1/admin/sync", auth.RequireAdmin(http.HandlerFunc(a.adminSync)))
}

type accountJSON struct {
	ID                    int64      `json:"id"`
	Store                 string     `json:"store"`
	DisplayName           string     `json:"displayName"`
	Status                string     `json:"status"`
	StatusCode            *string    `json:"statusCode"`
	LastError             *string    `json:"lastError"`
	LastSyncAt            *time.Time `json:"lastSyncAt"`
	LastSuccessAt         *time.Time `json:"lastSuccessAt"`
	Syncing               bool       `json:"syncing"`
	ItemCount             int64      `json:"itemCount"`
	ManualSyncAvailableAt *time.Time `json:"manualSyncAvailableAt"`
	HasOwnAPIKey          bool       `json:"hasOwnApiKey"`
}

func toAccountJSON(v accounts.View) accountJSON {
	return accountJSON{
		ID: v.ID, Store: v.Store, DisplayName: v.DisplayName, Status: v.Status, StatusCode: v.StatusCode,
		LastError: v.LastError, LastSyncAt: v.LastSyncAt, LastSuccessAt: v.LastSuccessAt, Syncing: v.Syncing,
		ItemCount: v.ItemCount, ManualSyncAvailableAt: v.ManualSyncAvailableAt, HasOwnAPIKey: v.HasOwnAPIKey,
	}
}

func (a *accountsAPI) list(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	views, err := a.svc.List(r.Context(), p.UserID)
	if err != nil {
		internalError(w, r, a.log, err)
		return
	}
	out := make([]accountJSON, len(views))
	for i, v := range views {
		out[i] = toAccountJSON(v)
	}
	WriteJSON(w, http.StatusOK, out)
}

func parseStore(r *http.Request) (stores.Store, bool) {
	s := stores.Store(r.PathValue("store"))
	return s, s.Valid()
}

// postTwoSegments serves POST /accounts/link/{store} and
// POST /accounts/{id}/sync.
func (a *accountsAPI) postTwoSegments(w http.ResponseWriter, r *http.Request) {
	first, second := r.PathValue("first"), r.PathValue("second")
	switch {
	case first == "link":
		r.SetPathValue("store", second)
		a.begin(w, r)
	case second == "sync":
		r.SetPathValue("id", first)
		a.syncNow(w, r)
	default:
		notFound(w)
	}
}

func (a *accountsAPI) begin(w http.ResponseWriter, r *http.Request) {
	store, ok := parseStore(r)
	if !ok {
		WriteError(w, http.StatusBadRequest, "invalid_store", "Unknown store.")
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	ls, err := a.svc.Begin(r.Context(), p.UserID, store)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	var hint *string
	if ls.PasteHint != "" {
		hint = &ls.PasteHint
	}
	WriteJSON(w, http.StatusOK, map[string]any{
		"flowId": ls.FlowID, "mode": ls.Mode, "url": ls.URL, "pasteHint": hint,
	})
}

func (a *accountsAPI) complete(w http.ResponseWriter, r *http.Request) {
	store, ok := parseStore(r)
	if !ok {
		WriteError(w, http.StatusBadRequest, "invalid_store", "Unknown store.")
		return
	}
	if store == stores.Steam {
		WriteError(w, http.StatusBadRequest, "wrong_flow", "Steam accounts are linked by signing in on Steam, not by pasting a code.")
		return
	}
	var in struct {
		FlowID string `json:"flowId"`
		Input  string `json:"input"`
	}
	if !decode(w, r, &in) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	v, err := a.svc.CompletePaste(r.Context(), p.UserID, store, in.FlowID, in.Input)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, toAccountJSON(v))
}

// steamCallback finishes the Steam OpenID flow and sends the browser back to
// the SPA with the outcome in the query string.
func (a *accountsAPI) steamCallback(w http.ResponseWriter, r *http.Request) {
	redirect := func(q url.Values) {
		http.Redirect(w, r, "/accounts?"+q.Encode(), http.StatusSeeOther)
	}
	p, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		redirect(url.Values{"error": {"session_required"}})
		return
	}
	v, err := a.svc.CompleteSteam(r.Context(), p.UserID, r.URL.Query().Get("flow"), r.URL.Query())
	if err != nil {
		code := "link_failed"
		switch {
		case errors.Is(err, accounts.ErrFlowExpired):
			code = "link_expired"
		case errors.Is(err, accounts.ErrLinkedElsewhere):
			code = "account_linked_elsewhere"
		case errors.Is(err, accounts.ErrStoreUnavailable):
			code = "store_unavailable"
		case errors.Is(err, stores.ErrInvalidInput):
			code = "invalid_input"
		default:
			a.log.WarnContext(r.Context(), "steam link failed", "err", err)
		}
		redirect(url.Values{"error": {code}})
		return
	}
	redirect(url.Values{"linked": {v.Store}})
}

func (a *accountsAPI) syncNow(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		notFound(w)
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	err := a.sync.RequestManual(r.Context(), p.UserID, id)
	var cd *syncsvc.CooldownError
	switch {
	case errors.As(err, &cd):
		secs := int(math.Ceil(cd.RetryAfter.Seconds()))
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		httpjson.Write(w, http.StatusTooManyRequests, map[string]any{
			"error":      map[string]string{"code": "sync_cooldown", "message": "This account was synced a moment ago. Try again later."},
			"retryAfter": secs,
		})
		return
	case errors.Is(err, syncsvc.ErrNotFound):
		notFound(w)
		return
	case err != nil:
		internalError(w, r, a.log, err)
		return
	}
	a.respondAccount(w, r, p.UserID, id, http.StatusAccepted)
}

func (a *accountsAPI) respondAccount(w http.ResponseWriter, r *http.Request, userID, id int64, status int) {
	views, err := a.svc.List(r.Context(), userID)
	if err != nil {
		internalError(w, r, a.log, err)
		return
	}
	for _, v := range views {
		if v.ID == id {
			WriteJSON(w, status, toAccountJSON(v))
			return
		}
	}
	notFound(w)
}

func (a *accountsAPI) setSteamKey(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		notFound(w)
		return
	}
	var in struct {
		APIKey string `json:"apiKey"`
	}
	if !decode(w, r, &in) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	if err := a.svc.SetSteamKey(r.Context(), p.UserID, id, in.APIKey); err != nil {
		a.fail(w, r, err)
		return
	}
	a.respondAccount(w, r, p.UserID, id, http.StatusOK)
}

func (a *accountsAPI) clearSteamKey(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		notFound(w)
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	if err := a.svc.ClearSteamKey(r.Context(), p.UserID, id); err != nil {
		a.fail(w, r, err)
		return
	}
	a.respondAccount(w, r, p.UserID, id, http.StatusOK)
}

func (a *accountsAPI) remove(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		notFound(w)
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	if err := a.svc.Delete(r.Context(), p.UserID, id); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type adminSyncJSON struct {
	ID            int64      `json:"id"`
	UserID        int64      `json:"userId"`
	Username      string     `json:"username"`
	UserName      string     `json:"userDisplayName"`
	Store         string     `json:"store"`
	DisplayName   string     `json:"displayName"`
	Status        string     `json:"status"`
	StatusCode    *string    `json:"statusCode"`
	LastError     *string    `json:"lastError"`
	LastSyncAt    *time.Time `json:"lastSyncAt"`
	LastSuccessAt *time.Time `json:"lastSuccessAt"`
	NextSyncAt    time.Time  `json:"nextSyncAt"`
	ItemCount     int64      `json:"itemCount"`
	Syncing       bool       `json:"syncing"`
}

func (a *accountsAPI) adminSync(w http.ResponseWriter, r *http.Request) {
	rows, err := a.svc.AdminOverview(r.Context())
	if err != nil {
		internalError(w, r, a.log, err)
		return
	}
	out := make([]adminSyncJSON, len(rows))
	for i, x := range rows {
		out[i] = adminSyncJSON{
			ID: x.ID, UserID: x.UserID, Username: x.Username, UserName: x.UserName, Store: x.Store, DisplayName: x.DisplayName,
			Status: x.Status, StatusCode: x.StatusCode, LastError: x.LastError, LastSyncAt: x.LastSyncAt,
			LastSuccessAt: x.LastSuccessAt, NextSyncAt: x.NextSyncAt, ItemCount: x.ItemCount, Syncing: x.Syncing,
		}
	}
	WriteJSON(w, http.StatusOK, out)
}

// fail maps account errors to responses. Connector error text is never sent.
func (a *accountsAPI) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, accounts.ErrNotFound):
		notFound(w)
	case errors.Is(err, accounts.ErrStoreUnavailable):
		WriteError(w, http.StatusBadRequest, "store_unavailable", "This store is not available on this server.")
	case errors.Is(err, accounts.ErrNotSteam):
		WriteError(w, http.StatusBadRequest, "not_steam_account", "Only Steam accounts take a Steam Web API key.")
	case errors.Is(err, accounts.ErrFlowExpired):
		WriteError(w, http.StatusBadRequest, "link_expired", "The sign-in expired. Start again.")
	case errors.Is(err, accounts.ErrLinkedElsewhere):
		WriteError(w, http.StatusConflict, "account_linked_elsewhere", "This store account is already linked to another user.")
	case errors.Is(err, steam.ErrInvalidAPIKey):
		WriteError(w, http.StatusBadRequest, "invalid_api_key", "Steam did not accept this API key.")
	case errors.Is(err, steam.ErrKeyCannotReadLibrary):
		WriteError(w, http.StatusBadRequest, "api_key_cannot_read_library", "This API key cannot read this library. It must belong to the same Steam account.")
	case errors.Is(err, stores.ErrInvalidInput):
		WriteError(w, http.StatusBadRequest, "invalid_input", "That sign-in value could not be used. Copy it again from the store's page.")
	case errors.Is(err, stores.ErrLinkExpired):
		WriteError(w, http.StatusBadRequest, "link_expired", "The sign-in expired. Start again.")
	case errors.Is(err, stores.ErrRateLimited):
		WriteError(w, http.StatusTooManyRequests, "rate_limited", "The store is rate limiting requests. Try again later.")
	case errors.Is(err, stores.ErrNeedsReauth), errors.Is(err, stores.ErrUpstream):
		a.log.WarnContext(r.Context(), "store request failed", "path", logPath(r), "err", err)
		WriteError(w, http.StatusBadGateway, "upstream_error", "The store could not be reached or returned an unexpected response. Try again.")
	default:
		internalError(w, r, a.log, err)
	}
}

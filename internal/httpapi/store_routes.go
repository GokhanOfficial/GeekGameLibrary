// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"log/slog"
	"net/http"
	"strconv"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/accounts"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/giveaways"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/library"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/matching"
	syncsvc "github.com/GokhanOfficial/GeekGameLibrary/internal/sync"
)

// StoreDeps are the collaborators of the library, store account, sync and
// image proxy endpoints. A zero value leaves those routes unregistered, which
// keeps handler tests for other areas small.
type StoreDeps struct {
	Library   *library.Service
	Giveaways *giveaways.Service
	Accounts  *accounts.Service
	Sync      *syncsvc.Service
	// Matching powers the admin catalog (search, merge, split).
	Matching *matching.Service
	// Images serves /img/; nil answers 404.
	Images http.Handler
}

// registerStoreRoutes adds the library, store account and admin sync routes.
func registerStoreRoutes(api *http.ServeMux, d StoreDeps, log *slog.Logger) {
	if d.Library != nil {
		(&libraryAPI{svc: d.Library, log: log}).register(api)
	}
	if d.Giveaways != nil {
		(&giveawayAPI{svc: d.Giveaways, log: log}).register(api)
	}
	if d.Accounts != nil {
		(&accountsAPI{svc: d.Accounts, sync: d.Sync, log: log}).register(api)
	}
	if d.Matching != nil {
		(&catalogAPI{svc: d.Matching, log: log}).register(api)
	}
}

// imagesHandler returns the /img/ handler.
func imagesHandler(d StoreDeps) http.Handler {
	if d.Images == nil {
		return http.NotFoundHandler()
	}
	return d.Images
}

// parsePathID parses a positive integer path value without writing a response.
func parsePathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil && id >= 1
}

func notFound(w http.ResponseWriter) {
	WriteError(w, http.StatusNotFound, "not_found", "The requested resource was not found.")
}

func internalError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	log.ErrorContext(r.Context(), "request failed", "path", logPath(r), "err", err)
	WriteError(w, http.StatusInternalServerError, "internal", "Internal server error.")
}

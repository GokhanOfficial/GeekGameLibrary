// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/apierr"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
)

// failRequest maps a service error to the API error shape. Unknown errors are
// logged and reported as a generic 500 without detail.
func failRequest(log *slog.Logger, w http.ResponseWriter, r *http.Request, err error) {
	var (
		ve *auth.ValidationError
		rl *auth.RateLimitedError
		ae *apierr.Error
	)
	switch {
	case errors.As(err, &ve):
		WriteError(w, http.StatusBadRequest, ve.Code, ve.Message)
	case errors.As(err, &rl):
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(rl.RetryAfter.Seconds()))))
		WriteError(w, http.StatusTooManyRequests, "rate_limited", "Too many attempts. Try again later.")
	case errors.As(err, &ae):
		WriteError(w, statusOf(ae.Kind), ae.Code, ae.Message)
	case errors.Is(err, kratos.ErrUnavailable):
		log.WarnContext(r.Context(), "kratos request failed", "path", logPath(r), "err", err)
		WriteError(w, http.StatusServiceUnavailable, "auth_unavailable", "The sign-in service is not reachable. Try again in a moment.")
	case errors.Is(err, auth.ErrUsernameTaken):
		WriteError(w, http.StatusConflict, "username_taken", "That username is already taken.")
	case errors.Is(err, auth.ErrNotFound):
		WriteError(w, http.StatusNotFound, "not_found", "The requested resource was not found.")
	default:
		log.ErrorContext(r.Context(), "request failed", "path", logPath(r), "err", err)
		WriteError(w, http.StatusInternalServerError, "internal", "Internal server error.")
	}
}

func statusOf(k apierr.Kind) int {
	switch k {
	case apierr.KindNotFound:
		return http.StatusNotFound
	case apierr.KindForbidden:
		return http.StatusForbidden
	case apierr.KindConflict:
		return http.StatusConflict
	case apierr.KindInvalid:
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

// pathID parses a positive numeric path value. A bad id is a 404, the same as
// a missing resource.
func pathID(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id < 1 {
		WriteError(w, http.StatusNotFound, "not_found", "The requested resource was not found.")
		return 0, false
	}
	return id, true
}

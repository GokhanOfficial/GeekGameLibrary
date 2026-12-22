// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestLogsNeverContainInviteTokens(t *testing.T) {
	token := strings.Repeat("Token-", 7)
	for path, want := range map[string]string{
		"/invite/" + token:                     "/invite/<redacted>",
		"/invites/" + token:                    "/invites/<redacted>",
		"/api/v1/invites/" + token:             "/api/v1/invites/<redacted>",
		"/api/v1/invites/" + token + "/signup": "/api/v1/invites/<redacted>/signup",
		"/api/v1/invites/" + token + "/accept": "/api/v1/invites/<redacted>/accept",
		"/api/v1/invites/x/" + token:           "/api/v1/invites/<redacted>",
		"/api/v1/invites/" + token + "/":       "/api/v1/invites/<redacted>",
		"/Invite//" + token:                    "/Invite/<redacted>",
		"/api/v1/admin/invites/12":             "/api/v1/admin/invites/12",
		"/api/v1/groups/3/invites/7":           "/api/v1/groups/3/invites/7",
		"/api/v1/groups/3/invites":             "/api/v1/groups/3/invites",
		"/api/v1/invites/":                     "/api/v1/invites/",
		"/l/me":                                "/l/me",
		"/":                                    "/",
		"":                                     "",
	} {
		var buf bytes.Buffer
		log := slog.New(slog.NewTextHandler(&buf, nil))
		// The request log and the error log of a failing handler.
		h := logRequests(log, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			failRequest(log, w, r, errors.New("boom"))
		}))
		h.ServeHTTP(httptest.NewRecorder(), &http.Request{Method: "GET", URL: &url.URL{Path: path}})
		if strings.Contains(buf.String(), token) {
			t.Errorf("%q leaked into the log: %s", path, buf.String())
		}
		if got := logPath(&http.Request{URL: &url.URL{Path: path}}); got != want {
			t.Errorf("logPath(%q) = %q, want %q", path, got, want)
		}
	}
}

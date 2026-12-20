// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/library"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

type libraryAPI struct {
	svc *library.Service
	log *slog.Logger
}

func (a *libraryAPI) register(mux *http.ServeMux) {
	user := func(h http.HandlerFunc) http.Handler { return auth.RequireUser(h) }
	mux.Handle("GET /api/v1/libraries", user(a.list))
	mux.Handle("GET /api/v1/libraries/{scope}", user(a.snapshot))
	mux.Handle("GET /api/v1/libraries/{scope}/games", user(a.games))
	mux.Handle("GET /api/v1/libraries/{scope}/recent", user(a.recent))
	mux.Handle("GET /api/v1/games/{id}", user(a.game))
	mux.Handle("PUT /api/v1/games/{id}/hidden", user(a.hide))
	mux.Handle("DELETE /api/v1/games/{id}/hidden", user(a.unhide))
}

func (a *libraryAPI) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, library.ErrNotFound) {
		notFound(w)
		return
	}
	internalError(w, r, a.log, err)
}

func (a *libraryAPI) scope(w http.ResponseWriter, r *http.Request, raw string) (library.Scope, bool) {
	sc, ok := library.ParseScope(raw)
	if !ok {
		notFound(w)
	}
	return sc, ok
}

func (a *libraryAPI) list(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	out, err := a.svc.List(r.Context(), p.UserID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

// snapshot serves a whole library with a content ETag.
func (a *libraryAPI) snapshot(w http.ResponseWriter, r *http.Request) {
	sc, ok := a.scope(w, r, r.PathValue("scope"))
	if !ok {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	snap, err := a.svc.Snapshot(r.Context(), p.UserID, sc)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.writeRevalidated(w, r, snap.ETag, func() ([]byte, error) { b, err := json.Marshal(snap); return append(b, '\n'), err })
}

// games serves one filtered and sorted page of a library.
func (a *libraryAPI) games(w http.ResponseWriter, r *http.Request) {
	sc, ok := a.scope(w, r, r.PathValue("scope"))
	if !ok {
		return
	}
	pq, bad := parsePageQuery(r.URL.Query())
	if bad != "" {
		WriteError(w, http.StatusBadRequest, "invalid_query", "Invalid query parameter: "+bad+".")
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	page, err := a.svc.Page(r.Context(), p.UserID, sc, pq)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.writeRevalidated(w, r, page.ETag, func() ([]byte, error) { return page.Body, nil })
}

// parsePageQuery reads the listing parameters; bad names the first invalid one.
// Empty values mean "not set".
func parsePageQuery(v url.Values) (q library.PageQuery, bad string) {
	q = library.PageQuery{Limit: library.DefaultPageLimit, Own: library.OwnAll, Sort: library.SortByTitle}
	if s := v.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			return q, "limit"
		}
		q.Limit = min(max(n, 1), library.MaxPageLimit)
	}
	if s := v.Get("offset"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return q, "offset"
		}
		q.Offset = n
	}
	switch s := v.Get("own"); s {
	case "":
	case library.OwnAll, library.OwnMine, library.OwnMissing, library.OwnEveryone:
		q.Own = s
	default:
		return q, "own"
	}
	switch s := v.Get("sort"); s {
	case "":
	case library.SortByTitle, library.SortByRecent, library.SortByPlaytime:
		q.Sort = s
	default:
		return q, "sort"
	}
	switch s := v.Get("locale"); s {
	case "", "en", "tr":
		q.Locale = s
	default:
		return q, "locale"
	}
	// The store allowlist also bounds the number of distinct stores.
	for s := range strings.SplitSeq(v.Get("stores"), ",") {
		if s == "" || slices.Contains(q.Stores, s) {
			continue
		}
		if !slices.Contains(stores.All, stores.Store(s)) {
			return q, "stores"
		}
		q.Stores = append(q.Stores, s)
	}
	const maxOwners = 50
	seen := make(map[int64]bool)
	for s := range strings.SplitSeq(v.Get("owners"), ",") {
		if s == "" {
			continue
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 1 {
			return q, "owners"
		}
		if seen[n] {
			continue
		}
		if len(seen) >= maxOwners {
			return q, "owners"
		}
		seen[n] = true
		q.Owners = append(q.Owners, n)
	}
	q.Search = v.Get("q")
	hide, ok := parseFlag(v.Get("hideObscure"))
	if !ok {
		return q, "hideObscure"
	}
	q.HideObscure = hide
	return q, ""
}

// parseFlag reads an optional boolean parameter; unset is false.
func parseFlag(s string) (value, ok bool) {
	switch s {
	case "", "false", "0":
		return false, true
	case "true", "1":
		return true, true
	}
	return false, false
}

// writeRevalidated sends a caller-dependent library response. It is private and
// must be revalidated, so Cache-Control is "private, no-cache" instead of the
// API default "no-store"; large bodies are gzipped when the client accepts it.
func (a *libraryAPI) writeRevalidated(w http.ResponseWriter, r *http.Request, etag string, encode func() ([]byte, error)) {
	h := w.Header()
	h.Set("Cache-Control", "private, no-cache")
	h.Add("Vary", "Cookie")
	h.Add("Vary", "Accept-Encoding")
	tag := `W/"` + etag + `"`
	h.Set("ETag", tag)
	if etagMatches(r.Header.Get("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	body, err := encode()
	if err != nil {
		internalError(w, r, a.log, err)
		return
	}

	h.Set("Content-Type", "application/json; charset=utf-8")
	if len(body) > 1024 && acceptsGzip(r) {
		if compressed := gzipBytes(body); compressed != nil {
			body = compressed
			h.Set("Content-Encoding", "gzip")
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

var gzipWriters = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}

func gzipBytes(body []byte) []byte {
	var buf bytes.Buffer
	zw := gzipWriters.Get().(*gzip.Writer)
	zw.Reset(&buf)
	_, writeErr := zw.Write(body)
	closeErr := zw.Close()
	zw.Reset(io.Discard)
	gzipWriters.Put(zw)
	if writeErr != nil || closeErr != nil {
		return nil
	}
	return buf.Bytes()
}

// etagMatches implements If-None-Match weak comparison for one validator.
func etagMatches(header, tag string) bool {
	if header == "" {
		return false
	}
	want := strings.TrimPrefix(tag, "W/")
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "*" || strings.TrimPrefix(part, "W/") == want {
			return true
		}
	}
	return false
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(name), "gzip") {
			if params == "" {
				return true
			}
			k, v, _ := strings.Cut(params, "=")
			quality, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			return strings.EqualFold(strings.TrimSpace(k), "q") && err == nil && quality > 0 && quality <= 1
		}
	}
	return false
}

func (a *libraryAPI) recent(w http.ResponseWriter, r *http.Request) {
	sc, ok := a.scope(w, r, r.PathValue("scope"))
	if !ok {
		return
	}
	hide, ok := parseFlag(r.URL.Query().Get("hideObscure"))
	if !ok {
		WriteError(w, http.StatusBadRequest, "invalid_query", "Invalid query parameter: hideObscure.")
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	out, err := a.svc.Recent(r.Context(), p.UserID, sc, hide)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

func (a *libraryAPI) game(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		notFound(w)
		return
	}
	raw := r.URL.Query().Get("scope")
	if raw == "" {
		raw = "me"
	}
	sc, ok := a.scope(w, r, raw)
	if !ok {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	d, err := a.svc.Game(r.Context(), p.UserID, sc, id)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, d)
}

func (a *libraryAPI) hide(w http.ResponseWriter, r *http.Request)   { a.setHidden(w, r, true) }
func (a *libraryAPI) unhide(w http.ResponseWriter, r *http.Request) { a.setHidden(w, r, false) }

func (a *libraryAPI) setHidden(w http.ResponseWriter, r *http.Request, hide bool) {
	id, ok := parsePathID(r, "id")
	if !ok {
		notFound(w)
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	var err error
	if hide {
		err = a.svc.Hide(r.Context(), p.UserID, id)
	} else {
		err = a.svc.Unhide(r.Context(), p.UserID, id)
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

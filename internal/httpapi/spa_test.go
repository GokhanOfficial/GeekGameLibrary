// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestSPAGzipAndRevalidation(t *testing.T) {
	for _, name := range []string{"index.html", "assets/a.js", "assets/a.css", "assets/a.json", "assets/a.svg"} {
		t.Run(name, func(t *testing.T) {
			path, cache := "/"+name, cacheImmutable
			if name == "index.html" {
				path, cache = "/library", cacheRevalidate
			}
			h := spaHandler(fstest.MapFS{name: &fstest.MapFile{Data: []byte(name)}})
			get := func(enc, tag string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(http.MethodGet, path, nil)
				r.Header.Set("Accept-Encoding", enc)
				r.Header.Set("If-None-Match", tag)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w
			}
			w := get("gzip;q=0.5", "")
			tag := w.Header().Get("ETag")
			if w.Code != 200 || tag == "" || w.Header().Get("Content-Encoding") != "gzip" || w.Header().Get("Vary") != "Accept-Encoding" || w.Header().Get("Cache-Control") != cache {
				t.Fatal(w.Code, w.Header())
			}
			z, err := gzip.NewReader(w.Body)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = z.Close() }()
			if b, err := io.ReadAll(z); err != nil || string(b) != name {
				t.Fatal(string(b), err)
			}
			if plain := get("gzip;q=0", ""); plain.Body.String() != name || plain.Header().Get("Content-Encoding") != "" {
				t.Fatal(plain.Header())
			}
			if cached := get("", tag); cached.Code != 304 || cached.Body.Len() != 0 {
				t.Fatal(cached.Code)
			}
		})
	}
}

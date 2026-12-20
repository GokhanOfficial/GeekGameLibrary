// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

const (
	cacheImmutable  = "public, max-age=31536000, immutable"
	cacheRevalidate = "no-cache"

	fallbackMessage = "GeekGameLibrary is running, but the web app is not embedded in this build.\n" +
		"Build it with `make build`, or use `make web-dev` for frontend development.\n"
)

// spaHandler serves the built single-page app from dist. Existing files are
// served as-is; any other path falls back to index.html so client-side routes
// work. Hashed build output under /assets/ is cached forever; everything else
// must be revalidated.
func spaHandler(dist fs.FS) http.Handler {
	files := map[string]spaFile{}
	if dist != nil {
		_ = fs.WalkDir(dist, ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return nil
			}
			body, err := fs.ReadFile(dist, name)
			if err != nil {
				return nil
			}
			f := spaFile{body: body, tag: fmt.Sprintf(`W/"%x"`, sha256.Sum256(body))}
			switch path.Ext(name) {
			case ".js", ".css", ".html", ".svg", ".json":
				f.compressed = gzipBytes(body)
			}
			files[name] = f
			return nil
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			name = "index.html"
		}

		if name != "index.html" && serveFile(w, r, files, name) {
			return
		}
		// A missing hashed asset must be a real 404, not HTML.
		if strings.HasPrefix(name, "assets/") {
			http.NotFound(w, r)
			return
		}
		if !serveFile(w, r, files, "index.html") {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			if r.Method != http.MethodHead {
				_, _ = w.Write([]byte(fallbackMessage))
			}
		}
	})
}

type spaFile struct {
	body, compressed []byte
	tag              string
}

func serveFile(w http.ResponseWriter, r *http.Request, files map[string]spaFile, name string) bool {
	f, ok := files[name]
	if !ok {
		return false
	}
	w.Header().Set("ETag", f.tag)
	body := f.body
	if f.compressed != nil {
		w.Header().Add("Vary", "Accept-Encoding")
		if acceptsGzip(r) {
			body = f.compressed
			w.Header().Set("Content-Encoding", "gzip")
		}
	}
	switch {
	case strings.HasPrefix(name, "assets/"):
		w.Header().Set("Cache-Control", cacheImmutable)
	default:
		w.Header().Set("Cache-Control", cacheRevalidate)
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
	return true
}

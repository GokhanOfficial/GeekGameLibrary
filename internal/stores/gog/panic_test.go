// SPDX-License-Identifier: AGPL-3.0-or-later

package gog

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// panicOn stands in for a bug that an unexpected store answer triggers.
type panicOn struct {
	path string
	next http.RoundTripper
}

func (p panicOn) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.Contains(r.URL.Path, p.path) {
		panic("unexpected answer from " + p.path)
	}
	return p.next.RoundTrip(r)
}

// A panic must neither end the process nor lose the rotated refresh token:
// GOG has already invalidated the old one.
func TestFetchLibraryPanicKeepsRotatedCredentials(t *testing.T) {
	for name, path := range map[string]string{"library page": "/releases", "product worker": "/products"} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			client := f.srv.Client()
			client.Transport = panicOn{path, client.Transport}
			blob := credsBlob(t, "fake-access-stale", "fake-refresh-1", testNow.Add(-time.Hour))
			res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
			if err == nil || !strings.Contains(err.Error(), "panic") {
				t.Fatalf("err = %v, want the panic", err)
			}
			var cr credentials
			if jerr := json.Unmarshal(res.Credentials, &cr); jerr != nil || cr.RefreshToken != "fake-refresh-2" {
				t.Fatalf("rotated credentials lost: %v", jerr)
			}
			if len(res.Items) != 0 {
				t.Fatalf("partial result returned: %d items", len(res.Items))
			}
		})
	}
}

func TestArtworkPanicKeepsItems(t *testing.T) {
	f := newFake(t)
	client := f.srv.Client()
	client.Transport = panicOn{"/external_releases/", client.Transport}
	blob := credsBlob(t, "fake-access-1", "fake-refresh-1", testNow.Add(30*time.Minute))
	res, err := f.connector().FetchLibrary(context.Background(), acct, blob)
	if err != nil || len(res.Items) != 2 {
		t.Fatalf("items = %d, err = %v; want 2 games without artwork", len(res.Items), err)
	}
}

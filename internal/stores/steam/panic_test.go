// SPDX-License-Identifier: AGPL-3.0-or-later

package steam

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
)

type panicOnArtwork struct{ next http.RoundTripper }

func (p panicOnArtwork) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.Contains(r.URL.Path, "/IStoreBrowseService/") {
		panic("unexpected artwork answer")
	}
	return p.next.RoundTrip(r)
}

func TestArtworkPanicFallsBackToClassicURLs(t *testing.T) {
	f := newFake(t)
	client := f.srv.Client()
	client.Transport = panicOnArtwork{client.Transport}
	res, err := f.connector(testInstanceKey).FetchLibrary(context.Background(), stores.AccountRef{ExternalID: testSteamID}, nil)
	if err != nil || len(res.Items) != 3 {
		t.Fatalf("items = %d, err = %v; want 3", len(res.Items), err)
	}
	for _, it := range res.Items {
		if !strings.HasSuffix(it.CoverURL, "/library_600x900.jpg") {
			t.Errorf("%s: CoverURL = %q, want the classic one", it.ProductID, it.CoverURL)
		}
	}
}

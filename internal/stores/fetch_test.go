// SPDX-License-Identifier: AGPL-3.0-or-later

package stores

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDoJSON(t *testing.T) {
	special := errors.New("special")
	for name, tc := range map[string]struct {
		status int
		body   string
		want   error
	}{
		"ok":           {200, `{"name":"x"}`, nil},
		"mapped":       {403, `secret`, special},
		"rate limited": {429, `secret`, ErrRateLimited},
		"other status": {500, `secret`, ErrUpstream},
		"malformed":    {200, `secret`, ErrUpstream},
		"too large":    {200, `{"name":"` + strings.Repeat("secret", 20) + `"}`, ErrUpstream},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Accept") != "application/json" {
					t.Error("missing Accept header")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/private-path", nil)
			var out struct{ Name string }
			err := DoJSON(srv.Client(), req, "fetch", 64, map[int]error{403: special}, &out)
			if !errors.Is(err, tc.want) || (tc.want == nil && (err != nil || out.Name != "x")) {
				t.Fatalf("err = %v, out = %+v", err, out)
			}
			if err != nil && (strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "private-path")) {
				t.Fatalf("error leaks details: %v", err)
			}
		})
	}
}

func TestDoJSONReportsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:1/private-path", nil)
	if err := DoJSON(http.DefaultClient, req, "fetch", 64, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestImageURL(t *testing.T) {
	for in, want := range map[string]string{
		"": "", " https://a.example.com/x.jpg ": "https://a.example.com/x.jpg",
		"//a.example.com/x.jpg": "https://a.example.com/x.jpg", "http://a.example.com/x.jpg": "https://a.example.com/x.jpg",
		"ftp://a.example.com/x.jpg": "", "/x.jpg": "", "https://": "", "javascript:alert(1)": "",
	} {
		if got := ImageURL(in); got != want {
			t.Errorf("ImageURL(%q) = %q, want %q", in, got, want)
		}
	}
}

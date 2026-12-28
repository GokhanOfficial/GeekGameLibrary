// SPDX-License-Identifier: AGPL-3.0-or-later

package imgproxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var testKey = bytes.Repeat([]byte{9}, 32)

// upstream starts a TLS server and returns a client that sends every https
// request, whatever its host, to that server.
func upstream(t *testing.T, h http.HandlerFunc) *http.Client {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	return &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test server
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}}
}

func newTestHandler(client *http.Client, mod func(*Options)) (*Handler, *Signer) {
	s := NewSigner(testKey)
	o := Options{Signer: s, Client: client, Timeout: 2 * time.Second}
	if mod != nil {
		mod(&o)
	}
	return NewHandler(o), s
}

func get(h http.Handler, method, path string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func png() []byte { return []byte("\x89PNG\r\n\x1a\nfake-image-bytes") }

func TestSignerURLShape(t *testing.T) {
	s := NewSigner(testKey)
	cases := []struct{ src, ext string }{
		{"https://images.igdb.com/igdb/image/upload/t_cover_big/abc.png", "png"},
		{"https://shared.steamstatic.com/store_item_assets/steam/apps/620/library_600x900.jpg?t=1", "jpg"},
		{"https://images.gog-statics.com/abc_glx_vertical_cover.WEBP", "webp"},
		{"https://cdn.example.com/noext", "jpg"},
		{"https://cdn.example.com/a.exe", "jpg"},
	}
	for _, c := range cases {
		u := s.URL(c.src)
		if !strings.HasPrefix(u, "/img/") || !strings.HasSuffix(u, "."+c.ext) {
			t.Errorf("URL(%q) = %q, want .%s", c.src, u, c.ext)
		}
		if strings.Count(u, "/") != 3 {
			t.Errorf("URL(%q) = %q: want /img/<sig>/<payload>.<ext>", c.src, u)
		}
	}
	if s.URL("  ") != "" || s.OptionalURL("") != nil {
		t.Error("empty source must give no URL")
	}
	if a, b := s.URL(cases[0].src), s.URL(cases[0].src); a != b {
		t.Error("URL must be deterministic so browsers can cache it")
	}
	if NewSigner(bytes.Repeat([]byte{1}, 32)).URL(cases[0].src) == s.URL(cases[0].src) {
		t.Error("different keys must give different signatures")
	}
}

func TestHostAllowed(t *testing.T) {
	ok := []string{
		"shared.steamstatic.com", "cdn.cloudflare.steamstatic.com", "steamcdn-a.akamaihd.net",
		"images.gog.com", "images-1.gog.com", "images-3.gog-statics.com", "images.gog-statics.com",
		"cdn1.epicgames.com", "cdn2.unrealengine.com", "static-assets-prod.epicgames.com",
		"m.media-amazon.com", "images-na.ssl-images-amazon.com", "images-eu.ssl-images-amazon.com", "images.igdb.com", "IMAGES.IGDB.COM",
	}
	bad := []string{
		"", "evil.com", "steamstatic.com.evil.com", "evilsteamstatic.com", "images.igdb.com.evil.com",
		"www.gog.com", "api.gog.com", "auth.gog.com", "gog-statics.com", "127.0.0.1", "localhost",
		"cdn3.unrealengine.com", "media-amazon.com", "xsteamcdn-a.akamaihd.net",
	}
	for _, h := range ok {
		if !hostAllowed(DefaultAllowedHosts, h) {
			t.Errorf("host %q should be allowed", h)
		}
	}
	for _, h := range bad {
		if hostAllowed(DefaultAllowedHosts, h) {
			t.Errorf("host %q must not be allowed", h)
		}
	}
}

func TestServeSuccess(t *testing.T) {
	var gotCookie, gotAuth, gotUA string
	client := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		gotCookie, gotAuth, gotUA = r.Header.Get("Cookie"), r.Header.Get("Authorization"), r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png())
	})
	h, s := newTestHandler(client, nil)
	rec := get(h, http.MethodGet, s.URL("https://images.igdb.com/a/b.png"),
		"Cookie", "ggl_session=secret", "Authorization", "Bearer x")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if !bytes.Equal(rec.Body.Bytes(), png()) {
		t.Error("body mismatch")
	}
	for k, want := range map[string]string{
		"Content-Type":           "image/png",
		"Cache-Control":          "public, max-age=2592000, immutable",
		"X-Content-Type-Options": "nosniff",
	} {
		if got := rec.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if gotCookie != "" || gotAuth != "" {
		t.Errorf("client credentials leaked upstream: cookie=%q auth=%q", gotCookie, gotAuth)
	}
	if gotUA != "GeekGameLibrary" {
		t.Errorf("unexpected upstream user agent %q", gotUA)
	}
	if rec.Header().Get("Set-Cookie") != "" {
		t.Error("response must not set cookies")
	}

	head := get(h, http.MethodHead, s.URL("https://images.igdb.com/a/b.png"))
	if head.Code != 200 || head.Body.Len() != 0 {
		t.Errorf("HEAD: %d with %d body bytes", head.Code, head.Body.Len())
	}
	if post := get(h, http.MethodPost, s.URL("https://images.igdb.com/a/b.png")); post.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST status %d", post.Code)
	}
}

func TestRejectsBadRequests(t *testing.T) {
	var hits atomic.Int32
	client := upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png())
	})
	h, s := newTestHandler(client, nil)
	good := s.URL("https://images.igdb.com/a/b.png")
	parts := strings.Split(good, "/") // "", img, sig, payload.ext
	sig, file := parts[2], parts[3]
	other := NewSigner(bytes.Repeat([]byte{5}, 32))

	paths := map[string]string{
		"forged signature":   "/img/" + strings.Repeat("A", len(sig)) + "/" + file,
		"signature of other": other.URL("https://images.igdb.com/a/b.png"),
		"truncated sig":      "/img/" + sig[:10] + "/" + file,
		"tampered payload":   "/img/" + sig + "/" + s.URL("https://images.igdb.com/other.png")[len("/img/")+len(sig)+1:],
		"unsigned host":      s.URL("https://evil.example.com/a.png"),
		"http scheme":        s.URL("http://images.igdb.com/a.png"),
		"userinfo":           s.URL("https://user:pw@images.igdb.com/a.png"),
		"odd port":           s.URL("https://images.igdb.com:8443/a.png"),
		"loopback":           s.URL("https://127.0.0.1/a.png"),
		"file scheme":        s.URL("file:///etc/passwd"),
		"no payload":         "/img/" + sig + "/",
		"no sig":             "/img//" + file,
		"extra segment":      "/img/" + sig + "/x/" + file,
		"garbage":            "/img/a/b",
		"bare":               "/img/",
	}
	for name, p := range paths {
		if rec := get(h, http.MethodGet, p); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", name, rec.Code)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("upstream was contacted %d times for rejected requests", hits.Load())
	}
	if rec := get(h, http.MethodGet, good); rec.Code != 200 {
		t.Errorf("control request failed: %d", rec.Code)
	}
}

func TestUpstreamValidation(t *testing.T) {
	big := bytes.Repeat([]byte("x"), 2048)
	client := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<script>alert(1)</script>"))
		case "/svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte("<svg/>"))
		case "/none":
			_, _ = w.Write([]byte{})
		case "/404":
			http.NotFound(w, r)
		case "/500":
			http.Error(w, "boom", 500)
		case "/big":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(big)
		case "/exact":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(big[:1024])
		}
	})
	h, s := newTestHandler(client, func(o *Options) { o.MaxBytes = 1024 })
	cases := []struct {
		path string
		want int
	}{
		{"/html", 502}, {"/svg", 502}, {"/none", 502}, {"/404", 404}, {"/500", 502}, {"/big", 502}, {"/exact", 200},
	}
	for _, c := range cases {
		rec := get(h, http.MethodGet, s.URL("https://images.igdb.com"+c.path))
		if rec.Code != c.want {
			t.Errorf("%s: status %d, want %d", c.path, rec.Code, c.want)
		}
		if rec.Code != 200 && strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
			t.Errorf("%s: error response must not be cached", c.path)
		}
	}
}

func TestOversizedChunkedBodyAbortsConnection(t *testing.T) {
	client := upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		f := w.(http.Flusher)
		for range 8 {
			_, _ = w.Write(bytes.Repeat([]byte("y"), 512))
			f.Flush() // forces chunked encoding: no Content-Length
		}
	})
	h, s := newTestHandler(client, func(o *Options) { o.MaxBytes = 1024 })
	srv := httptest.NewServer(h)
	defer srv.Close()

	resp, err := http.Get(srv.URL + s.URL("https://images.igdb.com/a.jpg")) //nolint:noctx // test
	if err != nil {
		return // aborted before headers: also fine
	}
	defer resp.Body.Close()
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Error("an oversized stream must end in a transport error, not a clean (cacheable) response")
	}
}

func TestRedirects(t *testing.T) {
	client := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ok-redirect":
			http.Redirect(w, r, "https://images.gog.com/final.png", http.StatusFound)
		case r.URL.Path == "/evil-redirect":
			http.Redirect(w, r, "https://evil.example.com/x.png", http.StatusFound)
		case r.URL.Path == "/http-redirect":
			http.Redirect(w, r, "http://images.gog.com/x.png", http.StatusFound)
		case r.URL.Path == "/internal-redirect":
			http.Redirect(w, r, "https://127.0.0.1/x.png", http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/loop"):
			http.Redirect(w, r, "/loop2", http.StatusFound)
		default:
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(png())
		}
	})
	h, s := newTestHandler(client, nil)
	for path, want := range map[string]int{
		"/ok-redirect": 200, "/evil-redirect": 502, "/http-redirect": 502, "/internal-redirect": 502, "/loop": 502,
	} {
		if rec := get(h, http.MethodGet, s.URL("https://images.igdb.com"+path)); rec.Code != want {
			t.Errorf("%s: status %d, want %d", path, rec.Code, want)
		}
	}
}

func TestUpstreamTimeout(t *testing.T) {
	client := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(3 * time.Second):
		case <-r.Context().Done():
		}
		w.Header().Set("Content-Type", "image/png")
	})
	h, s := newTestHandler(client, func(o *Options) { o.Timeout = 150 * time.Millisecond })
	start := time.Now()
	rec := get(h, http.MethodGet, s.URL("https://images.igdb.com/slow.png"))
	if rec.Code != 502 {
		t.Errorf("status %d, want 502", rec.Code)
	}
	if time.Since(start) > 2*time.Second {
		t.Error("timeout was not enforced")
	}
}

func TestConcurrencyIsBounded(t *testing.T) {
	release := make(chan struct{})
	var inflight, peak atomic.Int32
	client := upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		n := inflight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		<-release
		inflight.Add(-1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png())
	})
	h, s := newTestHandler(client, func(o *Options) {
		o.MaxConcurrent = 2
		o.AcquireTimeout = 100 * time.Millisecond
		o.Timeout = 5 * time.Second
	})

	var wg sync.WaitGroup
	codes := make([]int, 5)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = get(h, http.MethodGet, s.URL("https://images.igdb.com/"+string(rune('a'+i))+".png")).Code
		}()
	}
	time.Sleep(400 * time.Millisecond) // waiters time out while two fetches hold the slots
	close(release)
	wg.Wait()

	var ok, busy int
	for _, c := range codes {
		switch c {
		case 200:
			ok++
		case 503:
			busy++
		}
	}
	if ok != 2 || busy != 3 {
		t.Errorf("codes %v: want 2 served and 3 refused", codes)
	}
	if peak.Load() > 2 {
		t.Errorf("peak concurrent upstream fetches %d, want <= 2", peak.Load())
	}
}

func TestSafeTransportRefusesPrivateAddresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png())
	}))
	defer srv.Close()
	c := &http.Client{Transport: safeTransport(time.Second)}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if resp, err := c.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("loopback must be refused by the default transport")
	}
}

func TestContentTypeIsCanonicalizedNotPassedThrough(t *testing.T) {
	client := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		// Whatever the upstream sends for the type goes in the query.
		w.Header().Set("Content-Type", r.URL.Query().Get("ct"))
		_, _ = w.Write(png())
	})
	h, s := newTestHandler(client, nil)
	cases := []struct {
		upstream string
		want     string // canonical type served, empty means refused with 502
	}{
		{"image/png", "image/png"},
		{"IMAGE/PNG", "image/png"},
		{"image/jpeg; charset=utf-8", "image/jpeg"},
		{" image/webp ;q=1", "image/webp"},
		{"image/gif", "image/gif"},
		{"image/avif", "image/avif"},
		{"image/png; x=<script>alert(1)</script>", "image/png"},
		{"image/svg+xml", ""},
		{"image/x-icon", ""},
		{"image/jpg", ""},
		{"image/", ""},
		{"image/*", ""},
		{"image/png, text/html", ""}, // not a valid media type
		{"text/html", ""},
		{"text/html; image/png", ""},
		{"application/octet-stream", ""},
		{"", ""},
	}
	for _, c := range cases {
		rec := get(h, http.MethodGet, s.URL("https://images.igdb.com/a?ct="+url.QueryEscape(c.upstream)))
		if c.want == "" {
			if rec.Code != 502 || strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
				t.Errorf("%q: status %d cache %q, want uncached 502", c.upstream, rec.Code, rec.Header().Get("Cache-Control"))
			}
			continue
		}
		if rec.Code != 200 || rec.Header().Get("Content-Type") != c.want {
			t.Errorf("%q: status %d Content-Type %q, want %q exactly", c.upstream, rec.Code, rec.Header().Get("Content-Type"), c.want)
		}
	}
}

func TestBlockedAddresses(t *testing.T) {
	blocked := []string{
		// IPv4 special-purpose registry
		"0.0.0.0", "0.1.2.3", "10.1.2.3", "100.64.0.1", "100.127.255.254", "127.0.0.1", "127.255.255.255",
		"169.254.169.254", "172.16.0.1", "172.31.255.255", "192.0.0.1", "192.0.0.170", "192.0.2.1", "192.88.99.1",
		"192.168.1.1", "198.18.0.1", "198.19.255.255", "198.51.100.1", "203.0.113.1", "224.0.0.1", "239.255.255.250",
		"240.0.0.1", "255.255.255.255",
		// IPv4-mapped forms of the above
		"::ffff:127.0.0.1", "::ffff:100.64.0.1", "::ffff:10.0.0.1", "::ffff:169.254.169.254",
		// IPv6 special-purpose registry
		"::", "::1", "64:ff9b::1", "64:ff9b::7f00:1", "64:ff9b:1::1", "64:ff9b:1:ffff::1", "100::1",
		"2001::1", "2001:2::1", "2001:db8::1", "2001:db8:ffff::1", "2002::1", "2002:7f00:1::1", "3fff::1", "5f00::1",
		"fc00::1", "fd12:3456::1", "fe80::1", "fec0::1", "ff02::1", "ff0e::1",
	}
	for _, s := range blocked {
		if !blockedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s must be blocked", s)
		}
	}
	allowed := []string{
		"1.1.1.1", "8.8.8.8", "93.184.216.34", "100.63.255.255", "100.128.0.1", "172.15.255.255", "172.32.0.1",
		"192.0.1.1", "192.169.0.1", "198.17.255.255", "198.20.0.1", "223.255.255.255",
		"2606:4700:4700::1111", "2a00:1450:4001:81b::200e", "2400:cb00::1",
	}
	for _, s := range allowed {
		if blockedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s is public and must be allowed", s)
		}
	}
}

func TestSafeTransportRefusesSpecialPurposeAddresses(t *testing.T) {
	tr := safeTransport(time.Second)
	for _, addr := range []string{"100.64.0.1:443", "[64:ff9b::808:808]:443", "[64:ff9b:1::1]:443", "192.0.0.1:443", "198.18.0.1:443", "240.0.0.1:443", "[fc00::1]:443", "[::ffff:10.0.0.1]:443"} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		conn, err := tr.DialContext(ctx, "tcp", addr)
		cancel()
		if err == nil {
			_ = conn.Close()
			t.Errorf("dial %s succeeded", addr)
			continue
		}
		if !strings.Contains(err.Error(), "refusing non-public address") {
			t.Errorf("dial %s failed for the wrong reason: %v", addr, err)
		}
	}
}

// A client that stops reading must not hold a fetch slot.
func TestStalledClientReleasesItsSlot(t *testing.T) {
	big := bytes.Repeat([]byte("x"), 32<<20) // more than the socket buffers hold
	client := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		if r.URL.Path == "/big.png" {
			_, _ = w.Write(big)
			return
		}
		_, _ = w.Write(png())
	})
	h, s := newTestHandler(client, func(o *Options) {
		o.MaxConcurrent, o.MaxBytes = 1, int64(len(big))
		o.Timeout, o.AcquireTimeout, o.WriteTimeout = time.Minute, 5*time.Second, 50*time.Millisecond
	})
	srv := httptest.NewServer(h)
	defer srv.Close()

	stalled, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stalled.Close() }()
	if _, err := io.WriteString(stalled, "GET "+s.URL("https://images.igdb.com/big.png")+" HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); len(h.sem) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the first request never started")
		}
	}

	// Two requests on one connection: the deadline must not outlive a response.
	for range 2 {
		resp, err := http.Get(srv.URL + s.URL("https://images.igdb.com/a.png"))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != 200 || err != nil || !bytes.Equal(body, png()) {
			t.Fatalf("status %d, %d bytes, %v", resp.StatusCode, len(body), err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// SPDX-License-Identifier: AGPL-3.0-or-later

package imgproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Limits and defaults. Tests override them through Options.
const (
	DefaultMaxBytes       = 15 << 20
	DefaultTimeout        = 30 * time.Second
	DefaultMaxRedirects   = 3
	DefaultMaxConcurrent  = 32
	DefaultAcquireTimeout = 5 * time.Second
	DefaultWriteTimeout   = 30 * time.Second

	cacheControl = "public, max-age=2592000, immutable"
)

// Options configures a Handler. Only Signer is required.
type Options struct {
	Signer *Signer
	Log    *slog.Logger
	// Hosts is the allowlist; DefaultAllowedHosts when empty.
	Hosts []string
	// Client performs upstream requests. The default client refuses private
	// and loopback addresses, has the Timeout and applies the redirect
	// policy. When set, its CheckRedirect is replaced by the same policy.
	Client *http.Client

	MaxBytes       int64
	Timeout        time.Duration
	MaxRedirects   int
	MaxConcurrent  int
	AcquireTimeout time.Duration
	// WriteTimeout bounds how long sending an image to the client may take.
	WriteTimeout time.Duration
}

// Handler is the /img/ endpoint.
type Handler struct {
	signer         *Signer
	log            *slog.Logger
	hosts          []string
	client         *http.Client
	maxBytes       int64
	maxRedirects   int
	acquireTimeout time.Duration
	writeTimeout   time.Duration
	sem            chan struct{}
}

// NewHandler returns the image proxy handler.
func NewHandler(o Options) *Handler {
	h := &Handler{
		signer:         o.Signer,
		log:            o.Log,
		hosts:          o.Hosts,
		maxBytes:       o.MaxBytes,
		maxRedirects:   o.MaxRedirects,
		acquireTimeout: o.AcquireTimeout,
		writeTimeout:   o.WriteTimeout,
	}
	if h.log == nil {
		h.log = slog.Default()
	}
	if len(h.hosts) == 0 {
		h.hosts = DefaultAllowedHosts
	}
	if h.maxBytes <= 0 {
		h.maxBytes = DefaultMaxBytes
	}
	if h.maxRedirects <= 0 {
		h.maxRedirects = DefaultMaxRedirects
	}
	if h.acquireTimeout <= 0 {
		h.acquireTimeout = DefaultAcquireTimeout
	}
	if h.writeTimeout <= 0 {
		h.writeTimeout = DefaultWriteTimeout
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	n := o.MaxConcurrent
	if n <= 0 {
		n = DefaultMaxConcurrent
	}
	h.sem = make(chan struct{}, n)

	h.client = o.Client
	if h.client == nil {
		h.client = &http.Client{Transport: safeTransport(timeout)}
	}
	c := *h.client
	if c.Timeout == 0 {
		c.Timeout = timeout
	}
	c.Jar = nil // never carry cookies upstream
	c.CheckRedirect = h.checkRedirect
	h.client = &c
	return h
}

// safeTransport refuses to connect to loopback, private, link-local and other
// non-public addresses, so an allowlisted name that resolves somewhere
// internal cannot be used to reach the local network.
func safeTransport(timeout time.Duration) *http.Transport {
	d := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip, err := netip.ParseAddr(host)
			if err != nil {
				return err
			}
			if blockedAddr(ip) {
				return errors.New("imgproxy: refusing non-public address")
			}
			return nil
		},
	}
	return &http.Transport{
		DialContext:           d.DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		// A library grid requests many images from a few CDNs at once, so
		// keep connections for reuse. HTTP/2 must be requested explicitly
		// because of the custom DialContext.
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     60 * time.Second,
		DisableCompression:  true, // pass bytes through; sizes are counted as sent
	}
}

// blockedPrefixes lists the IANA special-purpose address blocks (IPv4 and IPv6
// Special-Purpose Address Registries) that a public CDN never uses. The
// standard library helpers cover loopback, link-local, multicast and the RFC
// 1918/4193 private ranges; the rest (CGNAT, benchmarking, documentation,
// NAT64, 6to4, Teredo and so on) would otherwise pass IsGlobalUnicast.
var blockedPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		// IPv4
		"0.0.0.0/8",       // "this network"
		"10.0.0.0/8",      // private
		"100.64.0.0/10",   // shared address space (CGNAT)
		"127.0.0.0/8",     // loopback
		"169.254.0.0/16",  // link-local, cloud metadata
		"172.16.0.0/12",   // private
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // TEST-NET-1
		"192.88.99.0/24",  // deprecated 6to4 relay anycast
		"192.168.0.0/16",  // private
		"198.18.0.0/15",   // benchmarking
		"198.51.100.0/24", // TEST-NET-2
		"203.0.113.0/24",  // TEST-NET-3
		"224.0.0.0/4",     // multicast
		"240.0.0.0/4",     // reserved, including the limited broadcast address
		// IPv6
		"::/128",         // unspecified
		"::1/128",        // loopback
		"::ffff:0:0/96",  // IPv4-mapped (also unmapped before the IPv4 checks)
		"64:ff9b::/96",   // NAT64: embeds an IPv4 address the gateway would dial
		"64:ff9b:1::/48", // local-use NAT64
		"100::/64",       // discard-only
		"2001::/23",      // IETF protocol assignments: Teredo, benchmarking, ORCHID, ...
		"2001:db8::/32",  // documentation
		"2002::/16",      // 6to4: embeds an IPv4 address
		"3fff::/20",      // documentation (RFC 9637)
		"5f00::/16",      // segment routing SIDs
		"fc00::/7",       // unique local
		"fe80::/10",      // link-local
		"fec0::/10",      // deprecated site-local
		"ff00::/8",       // multicast
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// blockedAddr reports whether the proxy must refuse to connect to ip. An
// IPv4-mapped IPv6 address is judged by the IPv4 address it wraps.
func blockedAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || !ip.IsGlobalUnicast() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func (h *Handler) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > h.maxRedirects {
		return errors.New("too many redirects")
	}
	if err := h.checkURL(req.URL); err != nil {
		return err
	}
	return nil
}

// checkURL enforces https, no credentials, the default port and the allowlist.
func (h *Handler) checkURL(u *url.URL) error {
	if u.Scheme != "https" || u.User != nil || u.Hostname() == "" {
		return errors.New("source must be a plain https URL")
	}
	if p := u.Port(); p != "" && p != "443" {
		return errors.New("source port not allowed")
	}
	if !hostAllowed(h.hosts, u.Hostname()) {
		return errors.New("source host not allowed")
	}
	return nil
}

// parse extracts and verifies the signature, returning the source URL.
func (h *Handler) parse(urlPath string) (*url.URL, bool) {
	rest, ok := strings.CutPrefix(urlPath, PathPrefix)
	if !ok {
		return nil, false
	}
	sig, file, ok := strings.Cut(rest, "/")
	if !ok || sig == "" || file == "" || strings.Contains(file, "/") {
		return nil, false
	}
	payload := file
	if i := strings.LastIndexByte(file, '.'); i >= 0 {
		payload = file[:i]
		if ext := file[i+1:]; ext == "" || len(ext) > 5 {
			return nil, false
		}
	}
	if len(payload) == 0 || len(payload) > 4096 || !h.signer.valid(sig, payload) {
		return nil, false
	}
	raw, err := enc.DecodeString(payload)
	if err != nil {
		return nil, false
	}
	u, err := url.Parse(string(raw))
	if err != nil {
		return nil, false
	}
	return u, true
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	src, ok := h.parse(r.URL.Path)
	if !ok || h.checkURL(src) != nil {
		http.NotFound(w, r)
		return
	}

	// Bound concurrent upstream fetches; excess requests wait briefly and
	// then get a retryable error instead of piling up.
	timer := time.NewTimer(h.acquireTimeout)
	defer timer.Stop()
	select {
	case h.sem <- struct{}{}:
		defer func() { <-h.sem }()
	case <-timer.C:
		w.Header().Set("Retry-After", "2")
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	case <-r.Context().Done():
		return
	}

	h.fetch(w, r, src)
}

func (h *Handler) fetch(w http.ResponseWriter, r *http.Request, src *url.URL) {
	// The URL is signed by this server and passed the host allowlist.
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, src.String(), nil) //nolint:gosec // G704: allowlisted, signed source
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// Only fixed headers go upstream: no cookies, no Authorization, no
	// forwarded client data.
	req.Header.Set("User-Agent", "GeekGameLibrary")
	req.Header.Set("Accept", "image/*")

	resp, err := h.client.Do(req) //nolint:gosec // G704: allowlisted, signed source
	if err != nil {
		if r.Context().Err() == nil {
			h.log.Warn("image proxy upstream failed", "host", src.Hostname(), "err", sanitize(err))
		}
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		status := http.StatusBadGateway
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
			status = http.StatusNotFound
		}
		http.Error(w, http.StatusText(status), status)
		return
	}
	ct, ok := canonicalImageType(resp.Header.Get("Content-Type"))
	if !ok {
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}
	if resp.ContentLength > h.maxBytes {
		http.Error(w, "image too large", http.StatusBadGateway)
		return
	}

	// The server has no write timeout, so a client that stops reading would keep
	// its fetch slot. net/http clears the deadline after the response.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(h.writeTimeout))

	hd := w.Header()
	hd.Set("Content-Type", ct)
	hd.Set("Cache-Control", cacheControl)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	hd.Set("Cross-Origin-Resource-Policy", "same-site")
	if resp.ContentLength >= 0 {
		hd.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}

	// Copy at most maxBytes+1: reading the extra byte tells an exactly-at-
	// limit body from an oversized one. Headers are already sent, so a
	// failure mid-stream aborts the connection; the browser then sees a
	// failed (and uncacheable) response instead of a truncated image.
	n, err := io.Copy(w, io.LimitReader(resp.Body, h.maxBytes+1))
	if err == nil && n <= h.maxBytes && (resp.ContentLength < 0 || n == resp.ContentLength) {
		return
	}
	if r.Context().Err() == nil {
		h.log.Warn("image proxy stream aborted", "host", src.Hostname(), "bytes", n)
	}
	panic(http.ErrAbortHandler)
}

// imageTypes are the raster types the proxy serves. SVG is refused: it can
// carry script and the proxy serves from the application's own origin.
var imageTypes = map[string]string{
	"image/jpeg": "image/jpeg",
	"image/png":  "image/png",
	"image/webp": "image/webp",
	"image/gif":  "image/gif",
	"image/avif": "image/avif",
}

// canonicalImageType parses an upstream Content-Type and returns the
// canonical type to serve. Parameters are dropped, so nothing the upstream
// wrote reaches the response header; anything that is not one of imageTypes
// (or does not parse) is refused.
func canonicalImageType(ct string) (string, bool) {
	mt, _, err := mime.ParseMediaType(ct)
	// A malformed parameter still leaves a valid type; the parameters are
	// discarded either way, so tolerate it.
	if err != nil && !errors.Is(err, mime.ErrInvalidMediaParameter) {
		return "", false
	}
	canon, ok := imageTypes[mt] // ParseMediaType lower-cases the type
	return canon, ok
}

// sanitize reduces a transport error to a loggable class without URLs.
func sanitize(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return fmt.Sprintf("%T", err)
}

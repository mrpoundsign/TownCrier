package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/idna"
)

const (
	defaultSafeClientTimeout         = 15 * time.Second
	defaultSafeDialTimeout           = 5 * time.Second
	defaultSafeTLSHandshakeTimeout   = 5 * time.Second
	defaultSafeResponseHeaderTimeout = 5 * time.Second
	defaultSafeIdleConnTimeout       = 60 * time.Second
	defaultSafeMaxIdleConns          = 32
	defaultSafeMaxIdleConnsPerHost   = 8
	defaultSafeMaxRedirects          = 10
)

var (
	// ErrBlockedOutboundIP is returned when an outbound dial resolves to a non-globally-routable IP.
	ErrBlockedOutboundIP = errors.New("netguard: outbound connection to blocked IP address")
	// ErrBlockedRedirect is returned when an outbound HTTP redirect violates scheme, downgrade, or hop rules.
	ErrBlockedRedirect = errors.New("netguard: outbound HTTP redirect blocked")
	// ErrNoResolvedIPs is returned when DNS lookup succeeds with zero IP addresses.
	ErrNoResolvedIPs = errors.New("netguard: DNS lookup returned no IP addresses")
	// ErrInvalidOutboundURL is returned when an outbound URL is malformed, uses a disallowed scheme, or carries userinfo.
	ErrInvalidOutboundURL = errors.New("netguard: invalid outbound URL")
)

var blockedOutboundPrefixes = mustParsePrefixes(
	// IPv4 special-purpose / non-globally-routable ranges
	"0.0.0.0/8",       // "This host on this network" (RFC 1122)
	"100.64.0.0/10",   // Carrier-Grade NAT (RFC 6598)
	"192.0.0.0/24",    // IETF Protocol Assignments (RFC 6890)
	"192.0.2.0/24",    // TEST-NET-1 (RFC 5737)
	"192.31.196.0/24", // AS112-v4 (RFC 7535)
	"192.52.193.0/24", // AMT (RFC 7450)
	"192.88.99.0/24",  // 6to4 Relay Anycast (RFC 7526)
	"192.175.48.0/24", // Direct Delegation AS112 (RFC 7534)
	"198.18.0.0/15",   // Benchmarking (RFC 2544)
	"198.51.100.0/24", // TEST-NET-2 (RFC 5737)
	"203.0.113.0/24",  // TEST-NET-3 (RFC 5737)
	"240.0.0.0/4",     // Reserved / Class E incl. 255.255.255.255/32 (RFC 1112)

	// IPv6 special-purpose / transition / non-globally-routable ranges
	"::/96",               // IPv4-compatible IPv6 (deprecated, RFC 4291)
	"0:0:0:0:ffff:0:0:0/96", // SIIT IPv4-translated IPv6 (RFC 2765; ::ffff:0:0:0/96)
	"64:ff9b::/96",     // NAT64 well-known prefix (RFC 6052)
	"64:ff9b:1::/48",   // NAT64 local-use prefix (RFC 8215)
	"100::/64",         // Discard-Only (RFC 6666)
	"2001::/32",        // Teredo tunneling (RFC 4380)
	"2001:1::1/128",    // Port Control Protocol Anycast (RFC 7723)
	"2001:1::2/128",    // Traversal Using Relays around NAT Anycast (RFC 8155)
	"2001:2::/48",      // Benchmarking (RFC 5180)
	"2001:3::/32",      // AMT (RFC 7450)
	"2001:4:112::/48",  // AS112-v6 (RFC 7535)
	"2001:10::/28",     // Deprecated ORCHID (RFC 4843)
	"2001:20::/28",     // ORCHIDv2 (RFC 7343)
	"2001:db8::/32",    // Documentation (RFC 3849)
	"2002::/16",        // 6to4 (RFC 3056)
	"3fff::/20",        // Documentation (RFC 9637)
	"5f00::/16",        // Segment Routing SIDs (RFC 9602)
	"fec0::/10",        // Deprecated site-local (RFC 3879)
)

func mustParsePrefixes(raw ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(raw))
	for _, s := range raw {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

// IsBlockedOutboundIP reports whether addr refers to a non-globally-routable, special-use,
// loopback, private, link-local/metadata, multicast, unspecified, or IPv4-mapped blocked address.
func IsBlockedOutboundIP(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.WithZone("").Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return true
	}
	for _, p := range blockedOutboundPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// IsBlockedOutboundNetIP adapts net.IP to IsBlockedOutboundIP, failing closed for invalid/nil inputs.
func IsBlockedOutboundNetIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return IsBlockedOutboundIP(addr)
}

// ValidateOutboundURL parses rawURL and verifies it uses an allowed scheme (http/https or https-only),
// has a non-empty hostname, and contains no embedded userinfo credentials.
func ValidateOutboundURL(rawURL string, requireHTTPS bool) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty URL", ErrInvalidOutboundURL)
	}
	u, err := url.Parse(trimmed)
	if err != nil || u == nil {
		return nil, fmt.Errorf("%w: malformed URL", ErrInvalidOutboundURL)
	}
	scheme := strings.ToLower(u.Scheme)
	if requireHTTPS {
		if scheme != "https" {
			return nil, fmt.Errorf("%w: scheme %q must be https", ErrInvalidOutboundURL, u.Scheme)
		}
	} else if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: scheme %q not allowed", ErrInvalidOutboundURL, u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("%w: missing hostname", ErrInvalidOutboundURL)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: embedded credentials are disallowed", ErrInvalidOutboundURL)
	}
	return u, nil
}

// SafeClientOptions configures SSRF-safe outbound dialers, transports, and HTTP clients.
type SafeClientOptions struct {
	Timeout               time.Duration
	DialTimeout           time.Duration
	TLSHandshakeTimeout   time.Duration
	ResponseHeaderTimeout time.Duration
	IdleConnTimeout       time.Duration
	MaxIdleConns          int
	MaxIdleConnsPerHost   int
	MaxRedirects          int
	RequireHTTPS          bool
	AllowHTTPSDowngrade   bool
	CheckRedirect         func(req *http.Request, via []*http.Request) error

	// Optional test/integration seams. When nil, standard net.DefaultResolver and net.Dialer are used.
	LookupNetIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
}

func (o SafeClientOptions) withDefaults() SafeClientOptions {
	if o.Timeout <= 0 {
		o.Timeout = defaultSafeClientTimeout
	}
	if o.DialTimeout <= 0 {
		o.DialTimeout = defaultSafeDialTimeout
	}
	if o.TLSHandshakeTimeout <= 0 {
		o.TLSHandshakeTimeout = defaultSafeTLSHandshakeTimeout
	}
	if o.ResponseHeaderTimeout <= 0 {
		o.ResponseHeaderTimeout = defaultSafeResponseHeaderTimeout
	}
	if o.IdleConnTimeout <= 0 {
		o.IdleConnTimeout = defaultSafeIdleConnTimeout
	}
	if o.MaxIdleConns <= 0 {
		o.MaxIdleConns = defaultSafeMaxIdleConns
	}
	if o.MaxIdleConnsPerHost <= 0 {
		o.MaxIdleConnsPerHost = defaultSafeMaxIdleConnsPerHost
	}
	if o.MaxRedirects <= 0 {
		o.MaxRedirects = defaultSafeMaxRedirects
	}
	return o
}

func safeDialControl(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: invalid address %q", ErrBlockedOutboundIP, address)
	}
	addr, err := netip.ParseAddr(NormalizeHost(host))
	if err != nil || IsBlockedOutboundIP(addr) {
		return fmt.Errorf("%w: %s (%s)", ErrBlockedOutboundIP, host, network)
	}
	return nil
}

// NewSafeDialContext returns a DialContext that applies a single shared DialTimeout across
// DNS lookup and all connection attempts, fails closed if any resolved IP is blocked or if DNS
// returns zero IPs, and dials validated IP literals directly (with Happy Eyeballs fallback when
// both IPv6 and IPv4 addresses are returned) to prevent DNS-rebinding TOCTOU and IPv6 blackholes.
func NewSafeDialContext(opts SafeClientOptions) func(ctx context.Context, network, addr string) (net.Conn, error) {
	cfg := opts.withDefaults()
	lookup := cfg.LookupNetIP
	if lookup == nil {
		lookup = net.DefaultResolver.LookupNetIP
	}
	baseDial := cfg.DialContext
	if baseDial == nil {
		d := &net.Dialer{
			Timeout:   cfg.DialTimeout,
			KeepAlive: 30 * time.Second,
			Control:   safeDialControl,
		}
		baseDial = d.DialContext
	}

	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		host = NormalizeHost(host)

		dialCtx, cancel := context.WithTimeout(ctx, cfg.DialTimeout)
		defer cancel()

		if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
			if IsBlockedOutboundIP(ip) {
				return nil, &net.OpError{
					Op:  "dial",
					Net: network,
					Err: fmt.Errorf("%w: %s", ErrBlockedOutboundIP, ip),
				}
			}
			return baseDial(dialCtx, network, net.JoinHostPort(ip.WithZone("").Unmap().String(), port))
		}

		ipNet := "ip"
		switch network {
		case "tcp4":
			ipNet = "ip4"
		case "tcp6":
			ipNet = "ip6"
		}
		ips, err := lookup(dialCtx, ipNet, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, &net.OpError{
				Op:  "dial",
				Net: network,
				Err: ErrNoResolvedIPs,
			}
		}

		var v6, v4 []netip.Addr
		for _, ip := range ips {
			if IsBlockedOutboundIP(ip) {
				return nil, &net.OpError{
					Op:  "dial",
					Net: network,
					Err: fmt.Errorf("%w: %s", ErrBlockedOutboundIP, ip),
				}
			}
			clean := ip.WithZone("").Unmap()
			if clean.Is4() {
				if len(v4) < maxDialAddrsPerFamily {
					v4 = append(v4, clean)
				}
			} else if len(v6) < maxDialAddrsPerFamily {
				v6 = append(v6, clean)
			}
		}

		if len(v6) == 0 {
			return dialSeq(dialCtx, baseDial, network, port, v4)
		}
		if len(v4) == 0 {
			return dialSeq(dialCtx, baseDial, network, port, v6)
		}
		primary, fallback := v6, v4
		if ips[0].WithZone("").Unmap().Is4() {
			primary, fallback = v4, v6
		}
		return dialHappyEyeballs(dialCtx, baseDial, network, port, primary, fallback)
	}
}

const (
	happyEyeballsFallbackDelay = 300 * time.Millisecond
	maxDialAddrsPerFamily      = 4
)

func dialSeq(ctx context.Context, baseDial func(context.Context, string, string) (net.Conn, error), network, port string, addrs []netip.Addr) (net.Conn, error) {
	var lastErr error
	for _, ip := range addrs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		conn, dialErr := baseDial(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

func dialHappyEyeballs(ctx context.Context, baseDial func(context.Context, string, string) (net.Conn, error), network, port string, primary, fallback []netip.Addr) (net.Conn, error) {
	type dialResult struct {
		conn    net.Conn
		err     error
		primary bool
	}
	raceCtx, raceCancel := context.WithCancel(ctx)
	defer raceCancel()

	done := make(chan struct{})
	defer close(done)

	results := make(chan dialResult)
	startRacer := func(addrs []netip.Addr, isPrimary bool) {
		go func() {
			conn, err := dialSeq(raceCtx, baseDial, network, port, addrs)
			select {
			case results <- dialResult{conn: conn, err: err, primary: isPrimary}:
			case <-done:
				if conn != nil {
					_ = conn.Close()
				}
			}
		}()
	}

	startRacer(primary, true)
	fallbackTimer := time.NewTimer(happyEyeballsFallbackDelay)
	defer fallbackTimer.Stop()

	fallbackStarted := false
	finished := 0
	var primaryErr, fallbackErr error

	for {
		select {
		case <-fallbackTimer.C:
			if !fallbackStarted {
				fallbackStarted = true
				startRacer(fallback, false)
			}
		case res := <-results:
			finished++
			if res.err == nil && res.conn != nil {
				return res.conn, nil
			}
			if res.primary {
				primaryErr = res.err
				if !fallbackStarted {
					fallbackTimer.Stop()
					fallbackStarted = true
					startRacer(fallback, false)
				}
			} else {
				fallbackErr = res.err
			}
			if fallbackStarted && finished == 2 {
				if primaryErr != nil {
					return nil, primaryErr
				}
				return nil, fallbackErr
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

const defaultSafeMaxResponseHeaderBytes = 1 << 20 // 1 MiB

// NewSafeTransport returns an *http.Transport wired with NewSafeDialContext, Proxy: nil
// (preventing environment proxy bypass), HTTP/2 enabled, bounded response headers, and bounded
// idle connection pools.
func NewSafeTransport(opts SafeClientOptions) *http.Transport {
	cfg := opts.withDefaults()
	return &http.Transport{
		Proxy:                  nil,
		DialContext:            NewSafeDialContext(cfg),
		ForceAttemptHTTP2:      true,
		MaxIdleConns:           cfg.MaxIdleConns,
		MaxIdleConnsPerHost:    cfg.MaxIdleConnsPerHost,
		IdleConnTimeout:        cfg.IdleConnTimeout,
		TLSHandshakeTimeout:    cfg.TLSHandshakeTimeout,
		ResponseHeaderTimeout:  cfg.ResponseHeaderTimeout,
		MaxResponseHeaderBytes: defaultSafeMaxResponseHeaderBytes,
		ExpectContinueTimeout:  1 * time.Second,
	}
}

// CanonicalHost normalizes a hostname or IP literal to match Go net/http's IDNA Lookup.ToASCII
// canonicalization so origin comparisons and redirect-authority caches agree with transport routing.
func CanonicalHost(host string) (string, error) {
	h := NormalizeHost(host)
	if h == "" {
		return "", fmt.Errorf("%w: missing hostname", ErrInvalidOutboundURL)
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		return ip.WithZone("").Unmap().String(), nil
	}
	ascii, err := idna.Lookup.ToASCII(h)
	if err != nil || ascii == "" {
		return "", fmt.Errorf("%w: invalid hostname", ErrInvalidOutboundURL)
	}
	return strings.ToLower(ascii), nil
}

func urlOrigin(u *url.URL) (string, bool) {
	if u == nil {
		return "", false
	}
	canonHost, err := CanonicalHost(u.Hostname())
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	return scheme + "://" + net.JoinHostPort(canonHost, port), true
}

func isSafeCrossOriginRedirectHeader(canonicalKey string) bool {
	switch canonicalKey {
	case "Accept", "Accept-Encoding", "Accept-Language", "Cache-Control",
		"If-Modified-Since", "If-None-Match", "Range", "User-Agent":
		return true
	default:
		return false
	}
}

// NewSafeCheckRedirect returns an http.Client CheckRedirect callback that enforces redirect caps,
// URL scheme/userinfo validation, HTTPS-to-HTTP downgrade protection, cross-origin sensitive header
// stripping (including Referer, Authorization, Cookie, and custom credential headers), and any
// optional caller hook. IP blocking itself is performed by NewSafeDialContext on every hop before
// any packet is sent.
func NewSafeCheckRedirect(opts SafeClientOptions) func(req *http.Request, via []*http.Request) error {
	cfg := opts.withDefaults()
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= cfg.MaxRedirects {
			return fmt.Errorf("%w: stopped after %d redirects", ErrBlockedRedirect, cfg.MaxRedirects)
		}
		if req == nil || req.URL == nil {
			return fmt.Errorf("%w: missing redirect URL", ErrBlockedRedirect)
		}
		nextURL, err := ValidateOutboundURL(req.URL.String(), cfg.RequireHTTPS)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrBlockedRedirect, err)
		}
		if !cfg.AllowHTTPSDowngrade && strings.EqualFold(nextURL.Scheme, "http") {
			for _, prev := range via {
				if prev != nil && prev.URL != nil && strings.EqualFold(prev.URL.Scheme, "https") {
					return fmt.Errorf("%w: HTTPS to HTTP downgrade refused", ErrBlockedRedirect)
				}
			}
		}
		nextOrigin, ok := urlOrigin(nextURL)
		if !ok {
			return fmt.Errorf("%w: invalid redirect host", ErrBlockedRedirect)
		}
		crossOrigin := false
		for _, prev := range via {
			if prev != nil && prev.URL != nil {
				prevOrigin, prevOK := urlOrigin(prev.URL)
				if !prevOK || prevOrigin != nextOrigin {
					crossOrigin = true
					break
				}
			}
		}
		if crossOrigin {
			if (req.Body != nil && req.Body != http.NoBody) || req.ContentLength > 0 {
				return fmt.Errorf("%w: cross-origin redirect with request body refused", ErrBlockedRedirect)
			}
			for k := range req.Header {
				if !isSafeCrossOriginRedirectHeader(http.CanonicalHeaderKey(k)) {
					delete(req.Header, k)
				}
			}
		}
		if cfg.CheckRedirect != nil {
			if err := cfg.CheckRedirect(req, via); err != nil {
				return err
			}
		}
		return nil
	}
}

// NewSafeHTTPClient builds an *http.Client backed by NewSafeTransport and NewSafeCheckRedirect.
func NewSafeHTTPClient(opts SafeClientOptions) *http.Client {
	cfg := opts.withDefaults()
	return &http.Client{
		Timeout:       cfg.Timeout,
		Transport:     NewSafeTransport(cfg),
		CheckRedirect: NewSafeCheckRedirect(cfg),
	}
}

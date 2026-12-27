package netguard

import (
	"context"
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

	"github.com/stretchr/testify/require"
)

func TestIsBlockedOutboundIP(t *testing.T) {
	t.Parallel()

	blocked := []string{
		// IPv4
		"0.0.0.0",
		"0.1.2.3",
		"127.0.0.1",
		"127.255.255.254",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.169.254",
		"100.64.0.1",
		"192.0.0.1",
		"192.0.2.1",
		"192.31.196.1",
		"192.52.193.1",
		"192.88.99.1",
		"192.175.48.1",
		"198.18.0.1",
		"198.51.100.1",
		"203.0.113.1",
		"224.0.0.1",
		"240.0.0.1",
		"255.255.255.255",
		// IPv6
		"::",
		"::1",
		"fc00::1",
		"fd12::1",
		"fe80::1",
		"fe80::1%eth0",
		"ff02::1",
		"::127.0.0.1",
		"::169.254.169.254",
		"::ffff:0:127.0.0.1",
		"::ffff:0:169.254.169.254",
		"::ffff:0:10.0.0.1",
		"64:ff9b::169.254.169.254",
		"64:ff9b:1::10.0.0.1",
		"100::1",
		"2001::1",
		"2001:1::1",
		"2001:1::2",
		"2001:2::1",
		"2001:3::1",
		"2001:4:112::1",
		"2001:10::1",
		"2001:20::1",
		"2001:db8::1",
		"2002:7f00:0001::1",
		"3fff::1",
		"5f00::1",
		"fec0::1",
		// IPv4-mapped IPv6
		"::ffff:127.0.0.1",
		"::ffff:10.0.0.1",
		"::ffff:169.254.169.254",
		"::ffff:100.64.0.1",
		"::ffff:0.0.0.0",
	}
	for _, s := range blocked {
		addr, err := netip.ParseAddr(s)
		require.NoError(t, err, "parse %s", s)
		require.True(t, IsBlockedOutboundIP(addr), "expected %s to be blocked", s)
		if !strings.Contains(s, "%") {
			require.True(t, IsBlockedOutboundNetIP(net.ParseIP(s)), "expected net.IP %s to be blocked", s)
		}
	}
	require.True(t, IsBlockedOutboundIP(netip.Addr{}), "invalid netip.Addr must be blocked")
	require.True(t, IsBlockedOutboundNetIP(nil), "nil net.IP must be blocked")

	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"93.184.216.34",
		"::ffff:1.1.1.1",
		"2606:4700:4700::1111",
		"2606:2800:220:1:248:1893:25c8:1946",
	}
	for _, s := range allowed {
		addr, err := netip.ParseAddr(s)
		require.NoError(t, err, "parse %s", s)
		require.False(t, IsBlockedOutboundIP(addr), "expected %s to be allowed", s)
		require.False(t, IsBlockedOutboundNetIP(net.ParseIP(s)), "expected net.IP %s to be allowed", s)
	}
}

func TestValidateOutboundURL(t *testing.T) {
	t.Parallel()

	u, err := ValidateOutboundURL("https://cdn.example.com/a.png", true)
	require.NoError(t, err)
	require.Equal(t, "cdn.example.com", u.Hostname())

	_, err = ValidateOutboundURL("http://cdn.example.com/a.png", false)
	require.NoError(t, err)

	_, err = ValidateOutboundURL("http://cdn.example.com/a.png", true)
	require.ErrorIs(t, err, ErrInvalidOutboundURL)

	for _, bad := range []string{
		"",
		"   ",
		"file:///etc/passwd",
		"ftp://example.com/file",
		"https://user:pass@example.com/path",
		"https:///missing-host",
	} {
		_, err = ValidateOutboundURL(bad, false)
		require.ErrorIs(t, err, ErrInvalidOutboundURL, "expected %q to fail", bad)
	}
}

func TestSafeDialContextResolverAndRebinding(t *testing.T) {
	t.Parallel()

	// 1. Zero-IP DNS response must fail closed with ErrNoResolvedIPs (never nil, nil).
	zeroDial := NewSafeDialContext(SafeClientOptions{
		LookupNetIP: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			return nil, nil
		},
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			t.Fatal("dial must not be called on empty DNS result")
			return nil, nil
		},
	})
	conn, err := zeroDial(context.Background(), "tcp", "empty.example:443")
	require.Nil(t, conn)
	require.ErrorIs(t, err, ErrNoResolvedIPs)

	// 2. Mixed DNS response containing any blocked IP fails closed with zero dial attempts.
	var mixedDials atomic.Int32
	mixedDial := NewSafeDialContext(SafeClientOptions{
		LookupNetIP: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			return []netip.Addr{
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("127.0.0.1"),
			}, nil
		},
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			mixedDials.Add(1)
			return nil, nil
		},
	})
	conn, err = mixedDial(context.Background(), "tcp", "mixed.example:443")
	require.Nil(t, conn)
	require.ErrorIs(t, err, ErrBlockedOutboundIP)
	require.Zero(t, mixedDials.Load())

	// 3. DNS rebinding simulation: call 1 resolves public and dials literal IP; call 2 resolves loopback and is blocked.
	var lookups atomic.Int32
	var dialedAddrs []string
	rebindDial := NewSafeDialContext(SafeClientOptions{
		LookupNetIP: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			if lookups.Add(1) == 1 {
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		},
		DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			dialedAddrs = append(dialedAddrs, addr)
			c1, c2 := net.Pipe()
			_ = c2.Close()
			return c1, nil
		},
	})
	c, err := rebindDial(context.Background(), "tcp", "rebind.example:443")
	require.NoError(t, err)
	_ = c.Close()
	require.Equal(t, []string{"93.184.216.34:443"}, dialedAddrs)
	require.Equal(t, int32(1), lookups.Load())

	c2, err := rebindDial(context.Background(), "tcp", "rebind.example:443")
	require.Nil(t, c2)
	require.ErrorIs(t, err, ErrBlockedOutboundIP)
	require.Len(t, dialedAddrs, 1)

	// 4. Direct blocked IP literal never invokes lookup or dial.
	var literalCalls atomic.Int32
	literalDial := NewSafeDialContext(SafeClientOptions{
		LookupNetIP: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			literalCalls.Add(1)
			return nil, nil
		},
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			literalCalls.Add(1)
			return nil, nil
		},
	})
	for _, target := range []string{"127.0.0.1:80", "169.254.169.254:80", "[::ffff:127.0.0.1]:80", "[::1]:80"} {
		lc, lErr := literalDial(context.Background(), "tcp", target)
		require.Nil(t, lc)
		require.ErrorIs(t, lErr, ErrBlockedOutboundIP, "target %s", target)
	}
	require.Zero(t, literalCalls.Load())
}

func TestNewSafeHTTPClientRedirectsAndTransportSettings(t *testing.T) {
	t.Parallel()

	// Verify transport settings.
	tr := NewSafeTransport(SafeClientOptions{})
	require.Nil(t, tr.Proxy)
	require.True(t, tr.ForceAttemptHTTP2)
	require.Equal(t, defaultSafeMaxIdleConns, tr.MaxIdleConns)
	require.Equal(t, defaultSafeIdleConnTimeout, tr.IdleConnTimeout)
	require.Equal(t, int64(defaultSafeMaxResponseHeaderBytes), tr.MaxResponseHeaderBytes)

	// Direct request to loopback httptest server is blocked before hitting the server.
	var targetHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		_, _ = w.Write([]byte("secret"))
	}))
	defer targetSrv.Close()

	realClient := NewSafeHTTPClient(SafeClientOptions{Timeout: 3 * time.Second})
	resp, err := realClient.Get(targetSrv.URL)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.ErrorIs(t, err, ErrBlockedOutboundIP)
	require.Zero(t, targetHits.Load())

	// Simulated public server redirecting to loopback, metadata IP, file://, and embedded userinfo.
	var redirectDest atomic.Value
	pubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dest, _ := redirectDest.Load().(string)
		http.Redirect(w, r, dest, http.StatusFound)
	}))
	defer pubSrv.Close()
	pubParsed, err := url.Parse(pubSrv.URL)
	require.NoError(t, err)

	nd := &net.Dialer{Timeout: 2 * time.Second}
	simClient := NewSafeHTTPClient(SafeClientOptions{
		Timeout:      3 * time.Second,
		MaxRedirects: 2,
		LookupNetIP: func(_ context.Context, _, host string) ([]netip.Addr, error) {
			if host == "public.example" {
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == "93.184.216.34:"+pubParsed.Port() {
				return nd.DialContext(ctx, network, pubParsed.Host)
			}
			return nil, ErrBlockedOutboundIP
		},
	})

	for _, tc := range []struct {
		name string
		dest string
		want error
	}{
		{name: "loopback", dest: targetSrv.URL + "/internal", want: ErrBlockedOutboundIP},
		{name: "metadata", dest: "http://169.254.169.254/latest/meta-data/", want: ErrBlockedOutboundIP},
		{name: "file scheme", dest: "file:///etc/passwd", want: ErrBlockedRedirect},
		{name: "embedded credentials", dest: "http://user:pass@public.example/next", want: ErrBlockedRedirect},
	} {
		redirectDest.Store(tc.dest)
		r, rErr := simClient.Get("http://public.example:" + pubParsed.Port() + "/start")
		if r != nil {
			_ = r.Body.Close()
		}
		require.ErrorIs(t, rErr, tc.want, tc.name)
	}
	require.Zero(t, targetHits.Load())

	// HTTPS -> HTTP downgrade redirect is refused.
	checkRedir := NewSafeCheckRedirect(SafeClientOptions{MaxRedirects: 2})
	httpsReq, err := http.NewRequest(http.MethodGet, "https://public.example/start", nil)
	require.NoError(t, err)
	httpNext, err := http.NewRequest(http.MethodGet, "http://public.example/next", nil)
	require.NoError(t, err)
	require.ErrorIs(t, checkRedir(httpNext, []*http.Request{httpsReq}), ErrBlockedRedirect)

	// Redirect hop cap enforced.
	httpsNext, err := http.NewRequest(http.MethodGet, "https://public.example/hop3", nil)
	require.NoError(t, err)
	require.ErrorIs(t, checkRedir(httpsNext, []*http.Request{httpsReq, httpsReq}), ErrBlockedRedirect)

	// Malformed URL parse errors must not echo raw credentials or query tokens.
	_, badParseErr := ValidateOutboundURL("https://user:pass@[::1]:bad/?token=secret", false)
	require.ErrorIs(t, badParseErr, ErrInvalidOutboundURL)
	require.NotContains(t, badParseErr.Error(), "pass")
	require.NotContains(t, badParseErr.Error(), "secret")

	// Cross-origin redirects strip Referer, Authorization, Cookie, and custom credential headers
	// while preserving safe request headers; same-origin redirects preserve all headers.
	srcReq, err := http.NewRequest(http.MethodGet, "https://public.example/start?token=srcsecret", nil)
	require.NoError(t, err)
	addHeaders := func(r *http.Request) {
		r.Header.Set("Referer", srcReq.URL.String())
		r.Header.Set("Authorization", "Bearer topsecret")
		r.Header.Set("Cookie", "sid=cookieval")
		r.Header.Set("X-Api-Key", "apikey123")
		r.Header.Set("Accept", "image/png")
		r.Header.Set("User-Agent", "TownCrier/1.0")
	}

	headerCheckRedir := NewSafeCheckRedirect(SafeClientOptions{MaxRedirects: 5})
	sameOriginNext, err := http.NewRequest(http.MethodGet, "https://public.example:443/next", nil)
	require.NoError(t, err)
	addHeaders(sameOriginNext)
	require.NoError(t, headerCheckRedir(sameOriginNext, []*http.Request{srcReq}))
	require.Equal(t, srcReq.URL.String(), sameOriginNext.Header.Get("Referer"))
	require.Equal(t, "Bearer topsecret", sameOriginNext.Header.Get("Authorization"))
	require.Equal(t, "apikey123", sameOriginNext.Header.Get("X-Api-Key"))

	for _, tc := range []struct {
		name string
		url  string
		via  []*http.Request
	}{
		{name: "different host", url: "https://other.example/next", via: []*http.Request{srcReq}},
		{name: "subdomain", url: "https://sub.public.example/next", via: []*http.Request{srcReq}},
		{name: "different port", url: "https://public.example:8443/next", via: []*http.Request{srcReq}},
		{name: "bounce back A->B->A", url: "https://public.example/back", via: []*http.Request{
			srcReq,
			func() *http.Request { r, _ := http.NewRequest(http.MethodGet, "https://other.example/mid", nil); return r }(),
		}},
	} {
		nextReq, nErr := http.NewRequest(http.MethodGet, tc.url, nil)
		require.NoError(t, nErr, tc.name)
		addHeaders(nextReq)
		require.NoError(t, headerCheckRedir(nextReq, tc.via), tc.name)
		require.Empty(t, nextReq.Header.Get("Referer"), tc.name)
		require.Empty(t, nextReq.Header.Get("Authorization"), tc.name)
		require.Empty(t, nextReq.Header.Get("Cookie"), tc.name)
		require.Empty(t, nextReq.Header.Get("X-Api-Key"), tc.name)
		require.Equal(t, "image/png", nextReq.Header.Get("Accept"), tc.name)
		require.Equal(t, "TownCrier/1.0", nextReq.Header.Get("User-Agent"), tc.name)
	}

	// Cross-origin redirects with non-empty request bodies (e.g., 307/308 POST) are refused;
	// same-origin redirects preserve the body.
	bodyReq, err := http.NewRequest(http.MethodPost, "https://public.example:8443/upload", strings.NewReader("secret=payload"))
	require.NoError(t, err)
	require.ErrorIs(t, headerCheckRedir(bodyReq, []*http.Request{srcReq}), ErrBlockedRedirect)

	sameBodyReq, err := http.NewRequest(http.MethodPost, "https://public.example:443/upload", strings.NewReader("secret=payload"))
	require.NoError(t, err)
	require.NoError(t, headerCheckRedir(sameBodyReq, []*http.Request{srcReq}))

	// IDNA canonicalization: Unicode and punycode equivalents share an origin; distinct hosts do not.
	canonUnicode, err := CanonicalHost("bücher.example")
	require.NoError(t, err)
	canonPuny, err := CanonicalHost("xn--bcher-kva.example")
	require.NoError(t, err)
	require.Equal(t, canonPuny, canonUnicode)
	idnaSrc, err := http.NewRequest(http.MethodGet, "https://bücher.example/start", nil)
	require.NoError(t, err)
	idnaSame, err := http.NewRequest(http.MethodGet, "https://xn--bcher-kva.example:443/next", nil)
	require.NoError(t, err)
	addHeaders(idnaSame)
	require.NoError(t, headerCheckRedir(idnaSame, []*http.Request{idnaSrc}))
	require.Equal(t, "Bearer topsecret", idnaSame.Header.Get("Authorization"))
	idnaDiff, err := http.NewRequest(http.MethodGet, "https://buecher.example/next", nil)
	require.NoError(t, err)
	addHeaders(idnaDiff)
	require.NoError(t, headerCheckRedir(idnaDiff, []*http.Request{idnaSrc}))
	require.Empty(t, idnaDiff.Header.Get("Authorization"))
	_, badIDNAErr := CanonicalHost("bad\u200dlabel.example")
	require.ErrorIs(t, badIDNAErr, ErrInvalidOutboundURL)

	// Direct safeDialControl check covering blocked, invalid, and allowed addresses.
	require.ErrorIs(t, safeDialControl("tcp4", "127.0.0.1:443", nil), ErrBlockedOutboundIP)
	require.ErrorIs(t, safeDialControl("tcp4", "10.0.0.1:443", nil), ErrBlockedOutboundIP)
	require.ErrorIs(t, safeDialControl("tcp4", "169.254.169.254:80", nil), ErrBlockedOutboundIP)
	require.ErrorIs(t, safeDialControl("tcp4", "not-an-addr", nil), ErrBlockedOutboundIP)
	require.NoError(t, safeDialControl("tcp4", "93.184.216.34:443", nil))
	require.NoError(t, safeDialControl("tcp6", "[2606:2800:220:1:248:1893:25c8:1946]:443", nil))

	// Per-family dial cap limits attempts while still fail-closing across ALL resolved IPs.
	var capAttempts atomic.Int32
	capDial := NewSafeDialContext(SafeClientOptions{
		DialTimeout: 2 * time.Second,
		LookupNetIP: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			out := make([]netip.Addr, 0, 12)
			for i := 1; i <= 12; i++ {
				out = append(out, netip.AddrFrom4([4]byte{93, 184, 216, byte(i)}))
			}
			return out, nil
		},
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			capAttempts.Add(1)
			return nil, errDialBoom
		},
	})
	_, capErr := capDial(context.Background(), "tcp", "many.example:443")
	require.Error(t, capErr)
	require.Equal(t, int32(maxDialAddrsPerFamily), capAttempts.Load())

	var mixedAttempts atomic.Int32
	mixedCapDial := NewSafeDialContext(SafeClientOptions{
		DialTimeout: 2 * time.Second,
		LookupNetIP: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			out := make([]netip.Addr, 0, 12)
			for i := 1; i <= 11; i++ {
				out = append(out, netip.AddrFrom4([4]byte{93, 184, 216, byte(i)}))
			}
			out = append(out, netip.MustParseAddr("127.0.0.1"))
			return out, nil
		},
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			mixedAttempts.Add(1)
			return nil, errDialBoom
		},
	})
	_, mixedCapErr := mixedCapDial(context.Background(), "tcp", "mixed-tail.example:443")
	require.ErrorIs(t, mixedCapErr, ErrBlockedOutboundIP)
	require.Zero(t, mixedAttempts.Load())

	// Zero-value SafeClientOptions still receives a finite overall HTTP client Timeout.
	defaultCli := NewSafeHTTPClient(SafeClientOptions{})
	require.Equal(t, defaultSafeClientTimeout, defaultCli.Timeout)
	require.Positive(t, defaultCli.Timeout)
}

var errDialBoom = net.UnknownNetworkError("dial boom")

func TestSafeDialContextSharedDeadlineAndHappyEyeballs(t *testing.T) {
	t.Parallel()

	// 1. Single shared DialTimeout covers DNS lookup + all address attempts.
	sharedDial := NewSafeDialContext(SafeClientOptions{
		DialTimeout: 90 * time.Millisecond,
		LookupNetIP: func(ctx context.Context, _, _ string) ([]netip.Addr, error) {
			select {
			case <-time.After(30 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []netip.Addr{
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("93.184.216.35"),
				netip.MustParseAddr("93.184.216.36"),
			}, nil
		},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	})
	start := time.Now()
	c, err := sharedDial(context.Background(), "tcp", "slow.example:443")
	elapsed := time.Since(start)
	require.Nil(t, c)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, elapsed, 250*time.Millisecond, "shared DialTimeout must bound lookup + all attempts")

	// 2. Happy Eyeballs falls back to IPv4 when IPv6 stalls.
	var dialedV4 atomic.Bool
	heDial := NewSafeDialContext(SafeClientOptions{
		DialTimeout: 2 * time.Second,
		LookupNetIP: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			return []netip.Addr{
				netip.MustParseAddr("2606:2800:220:1:248:1893:25c8:1946"),
				netip.MustParseAddr("93.184.216.34"),
			}, nil
		},
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			if strings.HasPrefix(addr, "93.184.216.34:") {
				dialedV4.Store(true)
				c1, c2 := net.Pipe()
				_ = c2.Close()
				return c1, nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		},
	})
	startHE := time.Now()
	heConn, heErr := heDial(context.Background(), "tcp", "dualstack.example:443")
	heElapsed := time.Since(startHE)
	require.NoError(t, heErr)
	require.NotNil(t, heConn)
	_ = heConn.Close()
	require.True(t, dialedV4.Load())
	require.Less(t, heElapsed, 1200*time.Millisecond, "Happy Eyeballs must fall back to IPv4 before DialTimeout expires")

	// 3. Failure-then-success and late losing connection after fallback starts must both exit cleanly
	// and close the losing connection.
	releaseLoser := make(chan struct{})
	loserClosed := make(chan struct{}, 1)
	var racerWG sync.WaitGroup
	var racerCount atomic.Int32
	racerWG.Add(2)
	failThenWinDial := NewSafeDialContext(SafeClientOptions{
		DialTimeout: 2 * time.Second,
		LookupNetIP: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			return []netip.Addr{
				netip.MustParseAddr("2606:2800:220:1:248:1893:25c8:1946"),
				netip.MustParseAddr("93.184.216.34"),
			}, nil
		},
		DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			racerCount.Add(1)
			defer racerWG.Done()
			if strings.HasPrefix(addr, "[2606:") {
				<-releaseLoser
				c1, c2 := net.Pipe()
				_ = c2.Close()
				return &closeNotifyConn{Conn: c1, onClose: func() {
					select {
					case loserClosed <- struct{}{}:
					default:
					}
				}}, nil
			}
			time.Sleep(50 * time.Millisecond)
			c1, c2 := net.Pipe()
			_ = c2.Close()
			return c1, nil
		},
	})
	winCh := make(chan net.Conn, 1)
	errCh := make(chan error, 1)
	go func() {
		wc, wErr := failThenWinDial(context.Background(), "tcp", "race.example:443")
		if wErr != nil {
			errCh <- wErr
			return
		}
		winCh <- wc
	}()
	select {
	case wc := <-winCh:
		_ = wc.Close()
	case wErr := <-errCh:
		t.Fatalf("expected Happy Eyeballs winner, got error: %v", wErr)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Happy Eyeballs winner")
	}
	close(releaseLoser)
	racersDone := make(chan struct{})
	go func() {
		racerWG.Wait()
		close(racersDone)
	}()
	select {
	case <-racersDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for both Happy Eyeballs racers to exit")
	}
	require.Equal(t, int32(2), racerCount.Load())
	select {
	case <-loserClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("losing late connection must be closed")
	}

	// 4. Cancellation racing with a late-returning connection must close that connection.
	lateConnClosed := make(chan struct{}, 1)
	allowLateReturn := make(chan struct{})
	cancelCtx, cancelFn := context.WithCancel(context.Background())
	cancelDial := NewSafeDialContext(SafeClientOptions{
		DialTimeout: 2 * time.Second,
		LookupNetIP: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			return []netip.Addr{
				netip.MustParseAddr("2606:2800:220:1:248:1893:25c8:1946"),
				netip.MustParseAddr("93.184.216.34"),
			}, nil
		},
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			<-allowLateReturn
			c1, c2 := net.Pipe()
			_ = c2.Close()
			return &closeNotifyConn{Conn: c1, onClose: func() {
				select {
				case lateConnClosed <- struct{}{}:
				default:
				}
			}}, nil
		},
	})
	dialDone := make(chan error, 1)
	go func() {
		_, dErr := cancelDial(cancelCtx, "tcp", "cancel.example:443")
		dialDone <- dErr
	}()
	time.Sleep(30 * time.Millisecond)
	cancelFn()
	require.ErrorIs(t, <-dialDone, context.Canceled)
	close(allowLateReturn)
	select {
	case <-lateConnClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("late connection established after cancellation must be closed")
	}
}

type closeNotifyConn struct {
	net.Conn
	onClose func()
}

func (c *closeNotifyConn) Close() error {
	if c.onClose != nil {
		c.onClose()
	}
	return c.Conn.Close()
}

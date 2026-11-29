package ws

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHostPredicatesAndJoinHostPort(t *testing.T) {
	require.Equal(t, "::1", NormalizeHost(" [::1] "))
	require.Equal(t, "192.168.1.42", NormalizeHost(" 192.168.1.42 "))

	require.True(t, IsLoopbackHost(""))
	require.True(t, IsLoopbackHost("localhost"))
	require.True(t, IsLoopbackHost("LOCALHOST"))
	require.True(t, IsLoopbackHost("127.0.0.1"))
	require.True(t, IsLoopbackHost("127.0.1.1"))
	require.True(t, IsLoopbackHost("::1"))
	require.True(t, IsLoopbackHost("[::1]"))
	require.False(t, IsLoopbackHost("192.168.1.42"))
	require.False(t, IsLoopbackHost("0.0.0.0"))

	require.True(t, IsWildcardHost("0.0.0.0"))
	require.True(t, IsWildcardHost("::"))
	require.True(t, IsWildcardHost("[::]"))
	require.True(t, IsWildcardHost("*"))
	require.False(t, IsWildcardHost("127.0.0.1"))
	require.False(t, IsWildcardHost("192.168.1.42"))

	require.Equal(t, "127.0.0.1:8765", JoinHostPort("127.0.0.1", 8765))
	require.Equal(t, "[::1]:8765", JoinHostPort("::1", 8765))
	require.Equal(t, "[::1]:8765", JoinHostPort("[::1]", 8765))

	require.True(t, isLoopbackRemoteAddr("127.0.0.1:54321"))
	require.True(t, isLoopbackRemoteAddr("[::1]:54321"))
	require.False(t, isLoopbackRemoteAddr("192.168.1.99:54321"))
	require.False(t, isLoopbackRemoteAddr(""))
}

func TestSortNetworkInterfaces(t *testing.T) {
	ifaces := []NetworkInterface{
		{Name: "vEthernet (WSL)", IP: "172.24.16.1", IsVirtual: true},
		{Name: "Tailscale", IP: "100.80.10.5"},
		{Name: "Wi-Fi", IP: "192.168.1.88"},
		{Name: "Public", IP: "203.0.113.10"},
		{Name: "Ethernet", IP: "192.168.1.42", IsPrimary: true},
	}
	SortNetworkInterfaces(ifaces)

	got := make([]string, len(ifaces))
	for i, iface := range ifaces {
		got[i] = iface.Name
	}
	require.Equal(t, []string{"Ethernet", "Wi-Fi", "Tailscale", "Public", "vEthernet (WSL)"}, got)
}

func TestReachableAndResolveOverlayHosts(t *testing.T) {
	ifaces := []NetworkInterface{
		{Name: "Ethernet", IP: "192.168.1.42", IsPrimary: true},
		{Name: "Wi-Fi", IP: "192.168.1.88"},
	}

	// Loopback bind: single option, ignores LAN preference.
	opts := ReachableOverlayHosts("127.0.0.1", true, ifaces)
	require.Len(t, opts, 1)
	require.Equal(t, "127.0.0.1", opts[0].Host)
	require.True(t, opts[0].IsLoopback)
	resolved := ResolveOverlayHost("127.0.0.1", "192.168.1.42", true, ifaces)
	require.Equal(t, "127.0.0.1", resolved.Host)

	// Specific LAN bind with loopback dual-bind: LAN first, Localhost second.
	opts = ReachableOverlayHosts("192.168.1.88", true, ifaces)
	require.Len(t, opts, 2)
	require.Equal(t, "192.168.1.88", opts[0].Host)
	require.Equal(t, "Wi-Fi", opts[0].Label)
	require.Equal(t, "127.0.0.1", opts[1].Host)
	require.True(t, opts[1].IsLoopback)

	// Specific LAN bind without loopback dual-bind: only LAN.
	optsNoLoop := ReachableOverlayHosts("192.168.1.88", false, ifaces)
	require.Len(t, optsNoLoop, 1)
	// Preferred 127.0.0.1 is ignored if loopback isn't bound.
	resolved = ResolveOverlayHost("192.168.1.88", "127.0.0.1", false, ifaces)
	require.Equal(t, "192.168.1.88", resolved.Host)

	// Bound to specific LAN IP: stale literal IP on another NIC falls back to bound IP,
	// whereas a custom DNS/mDNS hostname is still honored.
	resolved = ResolveOverlayHost("192.168.1.88", "192.168.1.42", true, ifaces)
	require.Equal(t, "192.168.1.88", resolved.Host)
	resolved = ResolveOverlayHost("192.168.1.88", "gaming-pc.local", true, ifaces)
	require.Equal(t, "gaming-pc.local", resolved.Host)
	require.True(t, resolved.IsCustom)

	// Wildcard 0.0.0.0 and :: list all LAN interfaces + 127.0.0.1.
	for _, wild := range []string{"0.0.0.0", "::"} {
		optsWild := ReachableOverlayHosts(wild, true, ifaces)
		require.Len(t, optsWild, 3)
		require.Equal(t, "192.168.1.42", optsWild[0].Host)
		require.Equal(t, "192.168.1.88", optsWild[1].Host)
		require.Equal(t, "127.0.0.1", optsWild[2].Host)

		// Auto picks primary LAN IP.
		require.Equal(t, "192.168.1.42", ResolveOverlayHost(wild, "", true, ifaces).Host)
		// Explicit preference selects Wi-Fi or Localhost.
		require.Equal(t, "192.168.1.88", ResolveOverlayHost(wild, "192.168.1.88", true, ifaces).Host)
		require.Equal(t, "127.0.0.1", ResolveOverlayHost(wild, "127.0.0.1", true, ifaces).Host)
		// Custom DNS/mDNS hostname is honored.
		custom := ResolveOverlayHost(wild, "gaming-pc.local", true, ifaces)
		require.Equal(t, "gaming-pc.local", custom.Host)
		require.True(t, custom.IsCustom)
	}

	// Wildcard when offline (no LAN interfaces) falls back cleanly to 127.0.0.1.
	optsOffline := ReachableOverlayHosts("0.0.0.0", true, nil)
	require.Len(t, optsOffline, 1)
	require.Equal(t, "127.0.0.1", optsOffline[0].Host)
	require.True(t, optsOffline[0].IsPrimary)
}

func TestFormatOptionLabelAndMaskedURL(t *testing.T) {
	lanOpt := OverlayHostOption{Host: "192.168.1.42", Label: "Ethernet"}
	loopOpt := OverlayHostOption{Host: "127.0.0.1", Label: "Localhost", IsLoopback: true}
	customOpt := OverlayHostOption{Host: "gaming-pc.local", Label: "Custom LAN", IsCustom: true}

	require.Equal(t, "Ethernet (LAN)", FormatOptionLabel(lanOpt, false))
	require.Equal(t, "Ethernet (192.168.1.42)", FormatOptionLabel(lanOpt, true))
	require.Equal(t, "Localhost (127.0.0.1)", FormatOptionLabel(loopOpt, false))
	require.Equal(t, "Custom LAN", FormatOptionLabel(customOpt, false))
	require.Equal(t, "Custom LAN (gaming-pc.local)", FormatOptionLabel(customOpt, true))

	// Masked LAN URL hides IP and redacts token.
	rawLAN := "http://192.168.1.42:8765/overlay/chat?preset=all&token=supersecret"
	masked := FormatMaskedURL(rawLAN, "Ethernet", false)
	require.Equal(t, "http://[Ethernet LAN]:8765/overlay/chat?preset=all&token=••••", masked)
	require.NotContains(t, masked, "192.168.1.42")
	require.NotContains(t, masked, "supersecret")

	// Revealed LAN URL shows IP, still redacts token.
	revealed := FormatMaskedURL(rawLAN, "Ethernet", true)
	require.Equal(t, "http://192.168.1.42:8765/overlay/chat?preset=all&token=••••", revealed)
	require.NotContains(t, revealed, "supersecret")

	// Empty alias falls back to "LAN IP hidden".
	maskedNoAlias := FormatMaskedURL("http://192.168.1.42:8765/overlay", "", false)
	require.Equal(t, "http://[LAN IP hidden]:8765/overlay", maskedNoAlias)

	// Loopback URL is never IP-masked, only token-redacted.
	loopURL := "http://127.0.0.1:8765/overlay?token=abc123"
	require.Equal(t, "http://127.0.0.1:8765/overlay?token=••••", FormatMaskedURL(loopURL, "Localhost", false))

	// IPv6 host keeps port cleanly when masked or revealed.
	ipv6URL := "http://[fe80::1]:8765/overlay"
	require.Equal(t, "http://[Ethernet LAN]:8765/overlay", FormatMaskedURL(ipv6URL, "Ethernet", false))
	require.Equal(t, "http://[fe80::1]:8765/overlay", FormatMaskedURL(ipv6URL, "Ethernet", true))

	// Avoid double "LAN LAN".
	require.False(t, strings.Contains(FormatMaskedURL("http://192.168.1.42:8765/overlay", "Custom LAN", false), "LAN LAN"))
}

func TestGenerateAuthToken(t *testing.T) {
	tok1, err := GenerateAuthToken()
	require.NoError(t, err)
	require.Len(t, tok1, DefaultAuthTokenLength)
	require.Equal(t, tok1, url.QueryEscape(tok1))
	for i := range len(tok1) {
		c := tok1[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		require.True(t, isAlphaNum, "unexpected non-alphanumeric byte %q in token %q", c, tok1)
	}

	tok2, err := GenerateAuthToken()
	require.NoError(t, err)
	require.NotEqual(t, tok1, tok2)

	shortTok, err := GenerateAuthToken(16)
	require.NoError(t, err)
	require.Len(t, shortTok, 16)
}

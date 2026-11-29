package ws

import (
	"crypto/rand"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// NetworkInterface describes an active local IPv4 network adapter suitable for LAN binding.
type NetworkInterface struct {
	Name      string
	IP        string
	IsVirtual bool
	IsPrimary bool
}

// OverlayHostOption represents a selectable host address for generated OBS overlay URLs.
type OverlayHostOption struct {
	Host       string // Actual host/IP for URLs (e.g. "127.0.0.1", "192.168.1.42", "gaming-pc.local")
	Label      string // Human-friendly label (e.g. "Localhost", "Ethernet", "Wi-Fi", "Custom LAN")
	IsLoopback bool
	IsPrimary  bool
	IsCustom   bool
}

// NormalizeHost trims whitespace and strips surrounding brackets on IPv6 literals.
func NormalizeHost(host string) string {
	h := strings.TrimSpace(host)
	if len(h) >= 2 && strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		inner := strings.TrimSpace(h[1 : len(h)-1])
		if ip := net.ParseIP(inner); ip != nil {
			return inner
		}
	}
	return h
}

// IsLoopbackHost reports whether host refers to the local loopback interface.
func IsLoopbackHost(host string) bool {
	h := NormalizeHost(host)
	if h == "" || strings.EqualFold(h, "localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// IsWildcardHost reports whether host is an unspecified/all-interfaces bind address.
func IsWildcardHost(host string) bool {
	h := NormalizeHost(host)
	if h == "0.0.0.0" || h == "::" || h == "*" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsUnspecified()
	}
	return false
}

// JoinHostPort formats host and port using net.JoinHostPort after normalizing brackets.
func JoinHostPort(host string, port int) string {
	return net.JoinHostPort(NormalizeHost(host), strconv.Itoa(port))
}

func isLoopbackRemoteAddr(remoteAddr string) bool {
	raw := strings.TrimSpace(remoteAddr)
	if raw == "" {
		return false
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		return IsLoopbackHost(host)
	}
	return IsLoopbackHost(raw)
}

var virtualAdapterKeywords = []string{
	"vethernet",
	"wsl",
	"hyper-v",
	"virtualbox",
	"vmware",
	"docker",
	"br-",
	"veth",
	"virbr",
	"loopback",
	"npcap",
}

func isVirtualAdapterName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, kw := range virtualAdapterKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func ipPriorityRank(ipStr string) int {
	ip := net.ParseIP(ipStr).To4()
	if ip == nil {
		return 3
	}
	// RFC1918 private networks: 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16
	if ip[0] == 10 ||
		(ip[0] == 172 && ip[1] >= 16 && ip[1] <= 31) ||
		(ip[0] == 192 && ip[1] == 168) {
		return 0
	}
	// CGNAT / Tailscale: 100.64.0.0/10
	if ip[0] == 100 && ip[1] >= 64 && ip[1] <= 127 {
		return 1
	}
	return 2
}

func defaultPrimaryLANIP() string {
	conn, err := net.Dial("udp4", "1.1.1.1:80")
	if err != nil {
		return ""
	}
	defer func() { _ = conn.Close() }()
	udpAddr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || udpAddr.IP == nil {
		return ""
	}
	ip4 := udpAddr.IP.To4()
	if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsUnspecified() {
		return ""
	}
	return ip4.String()
}

var listLANInterfacesFn = defaultListLANInterfaces

// ListLANInterfaces returns active non-loopback IPv4 network interfaces sorted with
// the primary outbound LAN adapter first and virtual adapters last.
func ListLANInterfaces() []NetworkInterface {
	return listLANInterfacesFn()
}

func defaultListLANInterfaces() []NetworkInterface {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	primaryIP := defaultPrimaryLANIP()
	seen := make(map[string]struct{})
	var out []NetworkInterface

	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, addrErr := iface.Addrs()
		if addrErr != nil {
			continue
		}
		name := strings.TrimSpace(iface.Name)
		if name == "" {
			name = "LAN"
		}
		isVirt := isVirtualAdapterName(name)
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			ip4 := ip.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsUnspecified() {
				continue
			}
			ipStr := ip4.String()
			if _, dup := seen[ipStr]; dup {
				continue
			}
			seen[ipStr] = struct{}{}
			out = append(out, NetworkInterface{
				Name:      name,
				IP:        ipStr,
				IsVirtual: isVirt,
				IsPrimary: primaryIP != "" && ipStr == primaryIP,
			})
		}
	}

	SortNetworkInterfaces(out)
	return out
}

// SortNetworkInterfaces sorts LAN interfaces deterministically:
// IsPrimary first, non-virtual before virtual, RFC1918 before CGNAT before other, then Name, then IP.
func SortNetworkInterfaces(ifaces []NetworkInterface) {
	sort.Slice(ifaces, func(i, j int) bool {
		a, b := ifaces[i], ifaces[j]
		if a.IsPrimary != b.IsPrimary {
			return a.IsPrimary
		}
		if a.IsVirtual != b.IsVirtual {
			return !a.IsVirtual
		}
		ra, rb := ipPriorityRank(a.IP), ipPriorityRank(b.IP)
		if ra != rb {
			return ra < rb
		}
		na, nb := strings.ToLower(a.Name), strings.ToLower(b.Name)
		if na != nb {
			return na < nb
		}
		return a.IP < b.IP
	})
}

// ReachableOverlayHosts returns the ordered list of reachable hosts for OBS overlay URLs
// given the server's bind host, whether loopback is bound alongside it, and active LAN interfaces.
func ReachableOverlayHosts(bindHost string, loopbackBound bool, ifaces []NetworkInterface) []OverlayHostOption {
	h := NormalizeHost(bindHost)
	if h == "" {
		h = "127.0.0.1"
	}

	if IsLoopbackHost(h) {
		return []OverlayHostOption{{
			Host:       h,
			Label:      "Localhost",
			IsLoopback: true,
			IsPrimary:  true,
		}}
	}

	if IsWildcardHost(h) {
		opts := make([]OverlayHostOption, 0, len(ifaces)+1)
		for _, iface := range ifaces {
			ip := NormalizeHost(iface.IP)
			if ip == "" {
				continue
			}
			label := strings.TrimSpace(iface.Name)
			if label == "" {
				label = "LAN"
			}
			opts = append(opts, OverlayHostOption{
				Host:      ip,
				Label:     label,
				IsPrimary: iface.IsPrimary,
			})
		}
		opts = append(opts, OverlayHostOption{
			Host:       "127.0.0.1",
			Label:      "Localhost",
			IsLoopback: true,
			IsPrimary:  len(opts) == 0,
		})
		return opts
	}

	label := "LAN"
	for _, iface := range ifaces {
		if strings.EqualFold(NormalizeHost(iface.IP), h) && strings.TrimSpace(iface.Name) != "" {
			label = strings.TrimSpace(iface.Name)
			break
		}
	}
	opts := []OverlayHostOption{{
		Host:      h,
		Label:     label,
		IsPrimary: true,
	}}
	if loopbackBound {
		opts = append(opts, OverlayHostOption{
			Host:       "127.0.0.1",
			Label:      "Localhost",
			IsLoopback: true,
		})
	}
	return opts
}

// ResolveOverlayHost picks the concrete host option for overlay URLs based on the server bind host,
// user preference, loopback status, and active LAN interfaces.
func ResolveOverlayHost(bindHost, preferredHost string, loopbackBound bool, ifaces []NetworkInterface) OverlayHostOption {
	opts := ReachableOverlayHosts(bindHost, loopbackBound, ifaces)
	if IsLoopbackHost(bindHost) {
		return opts[0]
	}

	if pref := NormalizeHost(preferredHost); pref != "" && !IsWildcardHost(pref) {
		for _, opt := range opts {
			if strings.EqualFold(opt.Host, pref) {
				return opt
			}
		}
		isPrefLoopback := IsLoopbackHost(pref)
		if !isPrefLoopback || loopbackBound {
			// When bound to a specific LAN IP, ignore a stale/unbound literal IP preference
			// so switching NICs never generates unreachable overlay links; still allow DNS/mDNS hostnames.
			if IsWildcardHost(bindHost) || isPrefLoopback || net.ParseIP(pref) == nil {
				label := "Custom LAN"
				if isPrefLoopback {
					label = "Localhost"
				}
				return OverlayHostOption{
					Host:       pref,
					Label:      label,
					IsLoopback: isPrefLoopback,
					IsCustom:   !isPrefLoopback,
				}
			}
		}
	}

	return opts[0]
}

// FormatOptionLabel formats an OverlayHostOption for UI dropdowns, hiding raw LAN IPs unless revealIP is true.
func FormatOptionLabel(opt OverlayHostOption, revealIP bool) string {
	if opt.IsLoopback {
		return fmt.Sprintf("Localhost (%s)", opt.Host)
	}
	label := strings.TrimSpace(opt.Label)
	if label == "" {
		label = "LAN"
	}
	if revealIP {
		return fmt.Sprintf("%s (%s)", label, opt.Host)
	}
	if strings.HasSuffix(strings.ToLower(label), " lan") || strings.EqualFold(label, "lan") {
		return label
	}
	return label + " (LAN)"
}

// FormatMaskedURL formats rawURL for on-screen display or status bar messages.
// Auth tokens (?token=...) are always redacted as token=••••, and non-loopback hosts are
// masked as [hostAlias LAN] unless revealIP is true.
func FormatMaskedURL(rawURL string, hostAlias string, revealIP bool) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return rawURL
	}

	// Preserve non-token query params while redacting token values without exposing raw secrets.
	var querySuffix string
	if u.RawQuery != "" {
		vals, qErr := url.ParseQuery(u.RawQuery)
		if qErr == nil {
			hasToken := false
			if _, ok := vals["token"]; ok && vals.Get("token") != "" {
				hasToken = true
				vals.Del("token")
			}
			encoded := vals.Encode()
			switch {
			case hasToken && encoded != "":
				querySuffix = "?" + encoded + "&token=••••"
			case hasToken:
				querySuffix = "?token=••••"
			case encoded != "":
				querySuffix = "?" + encoded
			}
		} else {
			querySuffix = "?" + u.RawQuery
		}
	}

	hostname := u.Hostname()
	if !revealIP && !IsLoopbackHost(hostname) {
		alias := strings.TrimSpace(hostAlias)
		switch {
		case alias == "":
			alias = "LAN IP hidden"
		case strings.EqualFold(alias, "lan"):
			alias = "LAN IP"
		case !strings.HasSuffix(strings.ToLower(alias), " lan"):
			alias += " LAN"
		}
		portSuffix := ""
		if p := u.Port(); p != "" {
			portSuffix = ":" + p
		}
		return u.Scheme + "://[" + alias + "]" + portSuffix + u.EscapedPath() + querySuffix
	}

	return u.Scheme + "://" + u.Host + u.EscapedPath() + querySuffix
}

// DefaultAuthTokenLength is the default character length for generated OBS-style alphanumeric API tokens.
const DefaultAuthTokenLength = 32

const authTokenAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// GenerateAuthToken generates a cryptographically random, URL-safe alphanumeric token
// (pure [A-Za-z0-9], matching OBS WebSocket style so it never needs URL encoding).
func GenerateAuthToken(length ...int) (string, error) {
	n := DefaultAuthTokenLength
	if len(length) > 0 && length[0] > 0 {
		n = length[0]
	}
	const maxUniformByte = 248 // 62 * 4: reject >= 248 to eliminate modulo bias.
	out := make([]byte, 0, n)
	buf := make([]byte, n*2)
	for len(out) < n {
		if _, err := rand.Read(buf); err != nil {
			return "", fmt.Errorf("generate auth token: %w", err)
		}
		for _, b := range buf {
			if b >= maxUniformByte {
				continue
			}
			out = append(out, authTokenAlphabet[int(b)%len(authTokenAlphabet)])
			if len(out) == n {
				break
			}
		}
	}
	return string(out), nil
}

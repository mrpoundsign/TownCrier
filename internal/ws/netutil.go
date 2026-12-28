package ws

import (
	"crypto/rand"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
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
	return netguard.NormalizeHost(host)
}

// IsLoopbackHost reports whether host refers to the local loopback interface.
func IsLoopbackHost(host string) bool {
	return netguard.IsLoopbackHost(host)
}

// IsWildcardHost reports whether host is an unspecified/all-interfaces bind address.
func IsWildcardHost(host string) bool {
	return netguard.IsWildcardHost(host)
}

// JoinHostPort formats host and port using net.JoinHostPort after normalizing brackets.
func JoinHostPort(host string, port int) string {
	return net.JoinHostPort(NormalizeHost(host), strconv.Itoa(port))
}

func isLoopbackRemoteAddr(remoteAddr string) bool {
	return netguard.IsLoopbackAddr(remoteAddr)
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

	// Preserve non-token query params while redacting all token/plugin_token values without exposing raw secrets.
	var querySuffix string
	if u.RawQuery != "" {
		vals, qErr := url.ParseQuery(u.RawQuery)
		if qErr == nil {
			var redacted []string
			for _, key := range []string{"token", "plugin_token"} {
				if vals.Has(key) {
					vals.Del(key)
					redacted = append(redacted, key+"=••••")
				}
			}
			encoded := vals.Encode()
			switch {
			case len(redacted) > 0 && encoded != "":
				querySuffix = "?" + encoded + "&" + strings.Join(redacted, "&")
			case len(redacted) > 0:
				querySuffix = "?" + strings.Join(redacted, "&")
			case encoded != "":
				querySuffix = "?" + encoded
			}
		} else {
			querySuffix = "?••••"
		}
	}

	maskedPath := u.EscapedPath()
	segs := strings.Split(maskedPath, "/")
	if len(segs) >= 5 && segs[0] == "" && segs[1] == "plugins" && segs[3] == "t" && segs[4] != "" {
		segs[4] = "••••"
		maskedPath = strings.Join(segs, "/")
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
		return u.Scheme + "://[" + alias + "]" + portSuffix + maskedPath + querySuffix
	}

	return u.Scheme + "://" + u.Host + maskedPath + querySuffix
}

// BuildOverlayURL constructs an HTTP overlay URL with route-specific least-privilege token selection:
// - /overlay/designer* receives masterToken only when host is loopback
// - /plugins/<uuid>/overlay* receives only the per-plugin token embedded in /t/<tok>/overlay*
// - other /plugins/<uuid>/* routes receive ?plugin_token=<tok>
// - all other overlay routes receive the derived read-only overlay token (?token=<tok>)
func BuildOverlayURL(host string, port int, masterToken, routePath string, query map[string]string) string {
	outPath := routePath
	if !strings.HasPrefix(outPath, "/") {
		outPath = "/" + outPath
	}
	vals := url.Values{}
	for k, v := range query {
		if k == "token" || k == "plugin_token" {
			continue
		}
		if strings.TrimSpace(v) != "" {
			vals.Set(k, v)
		}
	}
	if trimmedMaster := strings.TrimSpace(masterToken); trimmedMaster != "" {
		switch {
		case outPath == "/overlay/designer" || strings.HasPrefix(outPath, "/overlay/designer/"):
			if IsLoopbackHost(host) {
				vals.Set("token", trimmedMaster)
			}
		case strings.HasPrefix(outPath, "/plugins/"):
			rest := strings.TrimPrefix(outPath, "/plugins/")
			if slash := strings.IndexByte(rest, '/'); slash > 0 {
				rawUUID := rest[:slash]
				pluginUUID, err := url.PathUnescape(rawUUID)
				if err != nil {
					pluginUUID = rawUUID
				}
				sub := rest[slash+1:]
				pluginTok := DerivePluginOverlayToken(trimmedMaster, pluginUUID)
				if sub == "overlay" || strings.HasPrefix(sub, "overlay/") {
					asset := strings.TrimPrefix(strings.TrimPrefix(sub, "overlay"), "/")
					if asset != "" {
						segs := strings.Split(asset, "/")
						for i, seg := range segs {
							if unesc, err := url.PathUnescape(seg); err == nil {
								segs[i] = unesc
							}
						}
						asset = strings.Join(segs, "/")
					}
					outPath = BuildPluginOverlayPath(pluginUUID, asset, pluginTok)
				} else if pluginTok != "" {
					vals.Set("plugin_token", pluginTok)
				}
			}
		default:
			vals.Set("token", DeriveOverlayToken(trimmedMaster))
		}
	}
	rawURL := "http://" + JoinHostPort(host, port) + outPath
	if encoded := vals.Encode(); encoded != "" {
		rawURL += "?" + encoded
	}
	return rawURL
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

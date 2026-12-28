package netguard

import (
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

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
// An empty host is treated as loopback (matching local default host resolution).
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

// IsLoopbackAddr reports whether a host or host:port network address refers to loopback.
// Unlike IsLoopbackHost, an empty address returns false.
func IsLoopbackAddr(addr string) bool {
	raw := strings.TrimSpace(addr)
	if raw == "" {
		return false
	}
	host := raw
	if h, _, err := net.SplitHostPort(raw); err == nil {
		host = h
	}
	host = NormalizeHost(host)
	if host == "" {
		return false
	}
	return IsLoopbackHost(host)
}

// IsAllowedLocalOrigin reports whether an HTTP/WebSocket Origin header is permitted when
// no authentication token/password is configured (empty, loopback http/https, or matching
// a non-wildcard serverHost over http/https). Opaque "null" and "file://" origins are rejected.
func IsAllowedLocalOrigin(origin, serverHost string) bool {
	trimmed := strings.TrimSpace(origin)
	if trimmed == "" {
		return true
	}
	if strings.EqualFold(trimmed, "null") {
		return false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	h := NormalizeHost(parsed.Hostname())
	if h == "" {
		return false
	}
	if IsLoopbackHost(h) {
		return true
	}
	cleanServerHost := NormalizeHost(serverHost)
	if cleanServerHost != "" && !IsWildcardHost(cleanServerHost) && strings.EqualFold(h, cleanServerHost) {
		return true
	}
	return false
}

// IsSubpath reports whether target resolves strictly inside baseDir (excluding baseDir itself).
func IsSubpath(baseDir, target string) bool {
	cleanBase := filepath.Clean(baseDir)
	cleanTarget := filepath.Clean(target)
	rel, err := filepath.Rel(cleanBase, cleanTarget)
	if err != nil || rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// NewDownloadHTTPClient returns an HTTP client configured with dial, TLS handshake,
// and response-header timeouts while avoiding an overall request timeout that would
// abort large model or plugin archive streams.
func NewDownloadHTTPClient() *http.Client {
	dialer := (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	if tr, ok := http.DefaultTransport.(*http.Transport); ok {
		cloned := tr.Clone()
		cloned.DialContext = dialer
		cloned.TLSHandshakeTimeout = 15 * time.Second
		cloned.ResponseHeaderTimeout = 30 * time.Second
		return &http.Client{Transport: cloned}
	}
	return &http.Client{
		Transport: &http.Transport{
			DialContext:           dialer,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
		},
	}
}

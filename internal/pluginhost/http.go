package pluginhost

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

const (
	defaultHTTPTimeout   = 10 * time.Second
	maxHTTPTimeout       = 15 * time.Second
	minHTTPTimeout       = 100 * time.Millisecond
	maxHTTPResponseBytes = 512 * 1024
	maxHTTPRedirects     = 10
)

var (
	errHTTPRedirectBlocked  = errors.New("HTTP redirect blocked by plugin permissions.allowed_hosts sandbox")
	defaultPluginHTTPClient = newSafePluginHTTPClient()
)

func newSafePluginHTTPClient() *http.Client {
	return &http.Client{
		Timeout: maxHTTPTimeout,
		Transport: netguard.NewSafeTransport(netguard.SafeClientOptions{
			DialTimeout:           5 * time.Second,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: maxHTTPTimeout,
		}),
		// CheckRedirect is intentionally nil here because ExecuteHTTP always wraps
		// netguard.NewSafeCheckRedirect once per request, preserving the concrete *http.Transport.
	}
}

func sanitizeURLForError(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u == nil || u.Hostname() == "" {
		return "<invalid URL>"
	}
	return strings.ToLower(u.Scheme) + "://" + u.Hostname()
}

func sanitizeHTTPDoError(rawURL string, err error) string {
	target := sanitizeURLForError(rawURL)
	var unknownAuth x509.UnknownAuthorityError
	var certInvalid x509.CertificateInvalidError
	var hostErr x509.HostnameError
	var dnsErr *net.DNSError
	var opErr *net.OpError
	switch {
	case errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err):
		return "HTTP request to " + target + " timed out"
	case errors.Is(err, context.Canceled):
		return "HTTP request to " + target + " canceled"
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return "HTTP request to " + target + " received unexpected EOF"
	case errors.As(err, &unknownAuth) || errors.As(err, &certInvalid) || errors.As(err, &hostErr):
		return "HTTP request to " + target + " failed TLS verification"
	case errors.As(err, &dnsErr):
		return "HTTP request to " + target + " failed DNS lookup"
	case errors.As(err, &opErr):
		return "HTTP request to " + target + " failed network connection"
	default:
		return "HTTP request to " + target + " failed"
	}
}

// IsHostAllowed verifies rawURL uses http/https and matches at least one explicit entry in allowedHosts.
// Patterns accept exact hostnames ("api.example.com"), host:port ("127.0.0.1:8080"), wildcard ports ("127.0.0.1:*"),
// or wildcard subdomains ("*.example.com").
// Note: Default outbound plugin HTTP requests also enforce netguard's public-IP SSRF dial guard,
// which blocks loopback, private, link-local/metadata, and special-use IPs even if listed in allowed_hosts.
func IsHostAllowed(rawURL string, allowedHosts []string) bool {
	return isHostAllowedForSchemes(rawURL, allowedHosts, "http", "https")
}

// IsWSAllowed verifies rawURL uses ws/wss and matches at least one explicit entry in allowedHosts.
// Patterns accept the same formats as IsHostAllowed.
// Note: Default outbound plugin WebSocket dials also enforce netguard's public-IP SSRF dial guard,
// blocking loopback, private, link-local/metadata, and special-use IPs even if listed in allowed_hosts.
func IsWSAllowed(rawURL string, allowedHosts []string) bool {
	return isHostAllowedForSchemes(rawURL, allowedHosts, "ws", "wss")
}

func isHostAllowedForSchemes(rawURL string, allowedHosts []string, schemes ...string) bool {
	if len(allowedHosts) == 0 || len(schemes) == 0 {
		return false
	}
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if !slices.Contains(schemes, scheme) {
		return false
	}
	parsedHost, err := netguard.CanonicalHost(parsed.Hostname())
	if err != nil || parsed.User != nil {
		return false
	}
	parsedPort := parsed.Port()

	for _, rawPattern := range allowedHosts {
		pat := strings.ToLower(strings.TrimSpace(rawPattern))
		if pat == "" {
			continue
		}
		hostPat := pat
		portPat := ""
		switch {
		case strings.HasSuffix(pat, ":*"):
			hostPat = strings.TrimSuffix(pat, ":*")
			portPat = "*"
		default:
			if host, port, splitErr := net.SplitHostPort(pat); splitErr == nil {
				hostPat = host
				portPat = port
			}
		}
		if portPat != "" && portPat != "*" && parsedPort != portPat {
			continue
		}
		if strings.HasPrefix(hostPat, "*.") {
			base, cErr := netguard.CanonicalHost(hostPat[2:])
			if cErr == nil && len(parsedHost) > len(base)+1 && strings.HasSuffix(parsedHost, "."+base) {
				return true
			}
			continue
		}
		wantHost, cErr := netguard.CanonicalHost(hostPat)
		if cErr == nil && parsedHost == wantHost {
			return true
		}
	}
	return false
}

// ExecuteHTTP performs an outbound HTTP request enforcing allowlist rules, bounded timeouts, and response caps.
// When client is nil, the shared netguard SSRF-safe HTTP client is used. A non-nil caller-supplied
// client uses its own Transport (intended strictly as an explicit test seam outside the SSRF dial boundary).
func ExecuteHTTP(
	ctx context.Context,
	client *http.Client,
	allowedHosts []string,
	enforceAllowlist bool,
	req *pluginv1.HTTPRequest,
) (*pluginv1.HTTPResponse, *pluginv1.APIError) {
	if req == nil || strings.TrimSpace(req.GetUrl()) == "" {
		return nil, &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "HTTPRequest requires a non-empty URL",
		}
	}
	if enforceAllowlist && !IsHostAllowed(req.GetUrl(), allowedHosts) {
		return &pluginv1.HTTPResponse{
				Status:  http.StatusForbidden,
				Error:   "URL blocked by plugin permissions.allowed_hosts sandbox",
				AsyncId: req.GetAsyncId(),
			}, &pluginv1.APIError{
				Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
				Message: fmt.Sprintf("HTTP request to %s blocked by plugin allowed_hosts sandbox", sanitizeURLForError(req.GetUrl())),
				Detail:  "Declare matching hosts in manifest.permissions.allowed_hosts",
			}
	}
	validatedURL, err := netguard.ValidateOutboundURL(req.GetUrl(), false)
	if err != nil {
		return &pluginv1.HTTPResponse{
				Status:  http.StatusForbidden,
				Error:   "URL blocked by SSRF network guard",
				AsyncId: req.GetAsyncId(),
			}, &pluginv1.APIError{
				Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
				Message: fmt.Sprintf("HTTP request to %s blocked by SSRF network guard: disallowed scheme or credentials", sanitizeURLForError(req.GetUrl())),
				Detail:  "Only public http:// and https:// URLs without embedded credentials are permitted",
			}
	}

	var execClient http.Client
	var origCheckRedirect func(req *http.Request, via []*http.Request) error
	if client != nil {
		execClient = *client
		origCheckRedirect = execClient.CheckRedirect
	} else {
		execClient = *defaultPluginHTTPClient
	}
	execClient.CheckRedirect = netguard.NewSafeCheckRedirect(netguard.SafeClientOptions{
		MaxRedirects: maxHTTPRedirects,
		CheckRedirect: func(nextReq *http.Request, via []*http.Request) error {
			if origCheckRedirect != nil {
				if err := origCheckRedirect(nextReq, via); err != nil {
					return err
				}
			}
			if enforceAllowlist && !IsHostAllowed(nextReq.URL.String(), allowedHosts) {
				return errHTTPRedirectBlocked
			}
			return nil
		},
	})
	method := strings.ToUpper(strings.TrimSpace(req.GetMethod()))
	if method == "" {
		method = http.MethodGet
	}

	timeout := defaultHTTPTimeout
	if req.GetTimeoutMs() > 0 {
		timeout = min(max(time.Duration(req.GetTimeoutMs())*time.Millisecond, minHTTPTimeout), maxHTTPTimeout)
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var bodyReader io.Reader
	if len(req.GetBody()) > 0 {
		bodyReader = bytes.NewReader(req.GetBody())
	}
	httpReq, err := http.NewRequestWithContext(reqCtx, method, validatedURL.String(), bodyReader)
	if err != nil {
		return &pluginv1.HTTPResponse{
			Status:  0,
			Error:   sanitizeHTTPDoError(req.GetUrl(), err),
			AsyncId: req.GetAsyncId(),
		}, nil
	}
	for k, v := range req.GetHeaders() {
		httpReq.Header.Set(k, v)
	}

	resp, err := execClient.Do(httpReq)
	if err != nil {
		if errors.Is(err, errHTTPRedirectBlocked) {
			return &pluginv1.HTTPResponse{
					Status:  http.StatusForbidden,
					Error:   "URL redirect blocked by plugin permissions.allowed_hosts sandbox",
					AsyncId: req.GetAsyncId(),
				}, &pluginv1.APIError{
					Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
					Message: "HTTP redirect target blocked by plugin allowed_hosts sandbox",
					Detail:  "Declare redirect target hosts in manifest.permissions.allowed_hosts",
				}
		}
		if errors.Is(err, netguard.ErrBlockedOutboundIP) {
			return &pluginv1.HTTPResponse{
					Status:  http.StatusForbidden,
					Error:   "URL blocked by SSRF network guard",
					AsyncId: req.GetAsyncId(),
				}, &pluginv1.APIError{
					Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
					Message: "HTTP request blocked by SSRF network guard: target IP address is not allowed",
					Detail:  "Outbound plugin HTTP requests may only reach public http:// or https:// endpoints",
				}
		}
		if errors.Is(err, netguard.ErrBlockedRedirect) {
			return &pluginv1.HTTPResponse{
					Status:  http.StatusForbidden,
					Error:   "URL redirect blocked by SSRF network guard",
					AsyncId: req.GetAsyncId(),
				}, &pluginv1.APIError{
					Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
					Message: "HTTP request blocked by SSRF network guard: redirect target is not allowed",
					Detail:  "Outbound plugin HTTP redirects may only follow public http:// or https:// endpoints",
				}
		}
		return &pluginv1.HTTPResponse{
			Status:  0,
			Error:   sanitizeHTTPDoError(req.GetUrl(), err),
			AsyncId: req.GetAsyncId(),
		}, nil
	}
	defer func() { _ = resp.Body.Close() }()

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPResponseBytes))
	if err != nil {
		return &pluginv1.HTTPResponse{
			Status:  int32(resp.StatusCode),
			Error:   sanitizeHTTPDoError(req.GetUrl(), err),
			AsyncId: req.GetAsyncId(),
		}, nil
	}

	headers := make(map[string]string, len(resp.Header))
	for k, vals := range resp.Header {
		if len(vals) > 0 {
			headers[k] = vals[0]
		}
	}

	return &pluginv1.HTTPResponse{
		Status:  int32(resp.StatusCode),
		Headers: headers,
		Body:    bodyBytes,
		AsyncId: req.GetAsyncId(),
	}, nil
}

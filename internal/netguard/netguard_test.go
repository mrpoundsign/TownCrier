package netguard

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNormalizeAndHostHelpers(t *testing.T) {
	t.Parallel()
	require.Equal(t, "::1", NormalizeHost(" [::1] "))
	require.Equal(t, "example.com", NormalizeHost(" example.com "))
	require.Equal(t, "[not-an-ip]", NormalizeHost("[not-an-ip]"))

	require.True(t, IsLoopbackHost(""))
	require.True(t, IsLoopbackHost("localhost"))
	require.True(t, IsLoopbackHost("127.0.0.1"))
	require.True(t, IsLoopbackHost("[::1]"))
	require.False(t, IsLoopbackHost("192.168.1.10"))

	require.True(t, IsWildcardHost("0.0.0.0"))
	require.True(t, IsWildcardHost("[::]"))
	require.True(t, IsWildcardHost("*"))
	require.False(t, IsWildcardHost("127.0.0.1"))

	require.False(t, IsLoopbackAddr(""))
	require.False(t, IsLoopbackAddr(":8765"))
	require.True(t, IsLoopbackAddr("127.0.0.1:8765"))
	require.True(t, IsLoopbackAddr("[::1]:8765"))
	require.True(t, IsLoopbackAddr("localhost"))
	require.False(t, IsLoopbackAddr("192.168.1.50:8765"))
}

func TestIsAllowedLocalOrigin(t *testing.T) {
	t.Parallel()
	require.True(t, IsAllowedLocalOrigin("", "127.0.0.1"))
	require.True(t, IsAllowedLocalOrigin("http://localhost:3000", "127.0.0.1"))
	require.True(t, IsAllowedLocalOrigin("https://127.0.0.1:8765", "127.0.0.1"))
	require.True(t, IsAllowedLocalOrigin("http://[::1]:8765", "127.0.0.1"))
	require.True(t, IsAllowedLocalOrigin("http://192.168.1.42:8765", "192.168.1.42"))

	require.False(t, IsAllowedLocalOrigin("null", "127.0.0.1"))
	require.False(t, IsAllowedLocalOrigin("NULL", "127.0.0.1"))
	require.False(t, IsAllowedLocalOrigin("file:///C:/overlay.html", "127.0.0.1"))
	require.False(t, IsAllowedLocalOrigin("file://localhost/overlay.html", "127.0.0.1"))
	require.False(t, IsAllowedLocalOrigin("https://evil.example.com", "127.0.0.1"))
	require.False(t, IsAllowedLocalOrigin("https://0.0.0.0:8765", "0.0.0.0"))
	require.False(t, IsAllowedLocalOrigin("javascript:alert(1)", "127.0.0.1"))
}

func TestIsSubpath(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	require.True(t, IsSubpath(base, filepath.Join(base, "sub", "file.txt")))
	require.False(t, IsSubpath(base, base))
	require.False(t, IsSubpath(base, filepath.Dir(base)))
	require.False(t, IsSubpath(base, filepath.Join(base, "..", "escape.txt")))
}

func TestNewDownloadHTTPClient(t *testing.T) {
	t.Parallel()
	cli := NewDownloadHTTPClient()
	require.NotNil(t, cli)
	require.Zero(t, cli.Timeout)
	tr, ok := cli.Transport.(*http.Transport)
	require.True(t, ok)
	require.Equal(t, 15*time.Second, tr.TLSHandshakeTimeout)
	require.Equal(t, 30*time.Second, tr.ResponseHeaderTimeout)
}

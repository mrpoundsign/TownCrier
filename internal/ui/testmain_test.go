package ui

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/testguard"
)

func init() {
	testguard.Enable()
	app.SetDefaultSessionOptions(
		app.WithAutoNetworkProbes(false),
		app.WithEphemeralDefaultPorts(true),
		app.WithSyncVoiceSubtitles(true),
	)

	uiBusHeadlessTestMode = true
	defaultLiveRenderCoalesce = 0
	mainWindowEnableQuitWatchdog = false
	mainWindowStartupSchemaCheckEnabled = false
	mainWindowStartupUpdateCheckEnabled = false
	mainWindowPersistGeometryOnResize = false
	settingsReloadTTSEngineOnBackupApply = false
	settingsSyncAutoBlendsEngine = false
	sttModelUpdateCheckFn = nil
	manualUpdateCheckEnabled = false
}

type loopbackOnlyTransport struct {
	base http.RoundTripper
}

func (t loopbackOnlyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	host := strings.TrimSpace(req.URL.Hostname())
	if !isLoopbackHost(host) {
		return nil, fmt.Errorf("outbound non-loopback HTTP request blocked in tests: %s %s", req.Method, req.URL.String())
	}
	return t.base.RoundTrip(req)
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func TestMain(m *testing.M) {
	orig := http.DefaultTransport
	http.DefaultTransport = loopbackOnlyTransport{base: orig}
	code := m.Run()
	http.DefaultTransport = orig
	os.Exit(code)
}

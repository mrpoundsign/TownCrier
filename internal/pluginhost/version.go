package pluginhost

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

const (
	// HostAPIMajor is the plugin protocol major version supported by this TownCrier build.
	HostAPIMajor uint32 = 1
	// HostAPIMinor is the plugin protocol minor version supported by this TownCrier build.
	HostAPIMinor uint32 = 7
	// HostAPIPatch is the plugin protocol patch version supported by this TownCrier build.
	HostAPIPatch uint32 = 0

	// StreamerBotCompatUUID is the canonical plugin UUID of the Streamer.bot C# sidecar.
	StreamerBotCompatUUID = "com.mrpoundsign.towncrier.sbcompat"
	// StreamerBotCompatCapability is the capability identifier declared by the Streamer.bot C# sidecar.
	StreamerBotCompatCapability = "compat.streamerbot.v1"
)

// NormalizePlatformActionOp trims and lowercases an ASCII platform action operation name.
// Returns ("", false) when the trimmed value contains any non-ASCII byte so authorization
// and dispatch share identical canonicalization rules.
func NormalizePlatformActionOp(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	for i := range len(s) {
		if s[i] >= 0x80 {
			return "", false
		}
	}
	return strings.ToLower(s), true
}

// SupportedCapabilities lists the capability identifiers provided by this TownCrier build (v1.7.0).
var SupportedCapabilities = []string{
	"core.v1",
	"events.v1",
	"eventlog.v1",
	"exports.v1",
	"exports.custom_path.v1",
	"stt.v1",
	"kv.v1",
	"http.v1",
	"ws.v1",
	"tts.v1",
	"overlay.v1",
	"overlay.theme.v1",
	"ui.v1",
	"overlay.routes.v1",
	"overlay.widgets.v1",
	"overlay.widgets.v2",
	"capabilities.optional.v1",
	"bot.events.v1",
	"bot.before_tts.v1",
	"bot.chat.v1",
	"bot.moderate.v1",
	"bot.variables.v1",
	"bot.actions.v1",
	"compat.streamerbot.v1",
	"bot.obs.v1",
	"bot.groups.v1",
	"bot.sound.v1",
	"bot.platform.v1",
	"bot.control.v1",
	"llm.chat.v1",
}

// HostVersionString returns the formatted host plugin API version (e.g. "1.0.0").
func HostVersionString() string {
	return fmt.Sprintf("%d.%d.%d", HostAPIMajor, HostAPIMinor, HostAPIPatch)
}

// FormatVersion formats a ProtocolVersion for UI display.
func FormatVersion(v *pluginv1.ProtocolVersion) string {
	if v == nil || v.GetMajor() == 0 {
		return "unspecified"
	}
	return fmt.Sprintf("v%d.%d.%d", v.GetMajor(), v.GetMinor(), v.GetPatch())
}

// CheckVersion validates a plugin's (major, minHostMinor) against the host's supported ABI.
func CheckVersion(pluginMajor, minHostMinor uint32) *pluginv1.APIError {
	if pluginMajor == 0 {
		return &pluginv1.APIError{
			Code:          pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_API_VERSION,
			Message:       fmt.Sprintf("Plugin reported invalid API major version 0; TownCrier requires API v%d.x", HostAPIMajor),
			RequiredMajor: HostAPIMajor,
			RequiredMinor: HostAPIMinor,
		}
	}
	if pluginMajor < HostAPIMajor {
		return &pluginv1.APIError{
			Code:          pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_API_VERSION,
			Message:       fmt.Sprintf("Plugin targets legacy API v%d (current host is v%s) — please update the plugin", pluginMajor, HostVersionString()),
			RequiredMajor: HostAPIMajor,
			RequiredMinor: HostAPIMinor,
		}
	}
	if pluginMajor > HostAPIMajor {
		return &pluginv1.APIError{
			Code:          pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_API_VERSION,
			Message:       fmt.Sprintf("Plugin requires newer TownCrier API v%d (current host is v%s) — please update TownCrier", pluginMajor, HostVersionString()),
			RequiredMajor: pluginMajor,
			RequiredMinor: minHostMinor,
		}
	}
	if minHostMinor > HostAPIMinor {
		return &pluginv1.APIError{
			Code:          pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_API_VERSION,
			Message:       fmt.Sprintf("Plugin requires TownCrier API v%d.%d+ (current host is v%s) — please update TownCrier", pluginMajor, minHostMinor, HostVersionString()),
			RequiredMajor: pluginMajor,
			RequiredMinor: minHostMinor,
		}
	}
	return nil
}

type parsedSemVer struct {
	major int
	minor int
	patch int
	pre   []string
}

func parseSemVer(raw string) (parsedSemVer, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if s == "" {
		return parsedSemVer{}, false
	}
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var prePart string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		prePart = s[idx+1:]
		s = s[:idx]
		if prePart == "" {
			return parsedSemVer{}, false
		}
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return parsedSemVer{}, false
	}
	maj, err := strconv.Atoi(parts[0])
	if err != nil || maj < 0 {
		return parsedSemVer{}, false
	}
	minV, err := strconv.Atoi(parts[1])
	if err != nil || minV < 0 {
		return parsedSemVer{}, false
	}
	pat := 0
	if len(parts) == 3 {
		pat, err = strconv.Atoi(parts[2])
		if err != nil || pat < 0 {
			return parsedSemVer{}, false
		}
	}
	var pre []string
	if prePart != "" {
		pre = strings.Split(prePart, ".")
		if slices.Contains(pre, "") {
			return parsedSemVer{}, false
		}
	}
	return parsedSemVer{major: maj, minor: minV, patch: pat, pre: pre}, true
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func compareSemVer(a, b parsedSemVer) int {
	if c := cmp.Compare(a.major, b.major); c != 0 {
		return c
	}
	if c := cmp.Compare(a.minor, b.minor); c != 0 {
		return c
	}
	if c := cmp.Compare(a.patch, b.patch); c != 0 {
		return c
	}
	if len(a.pre) == 0 && len(b.pre) == 0 {
		return 0
	}
	if len(a.pre) == 0 {
		return 1
	}
	if len(b.pre) == 0 {
		return -1
	}
	for i := range min(len(a.pre), len(b.pre)) {
		ai, bi := a.pre[i], b.pre[i]
		aNum, bNum := isAllDigits(ai), isAllDigits(bi)
		switch {
		case aNum && bNum:
			av, _ := strconv.Atoi(ai)
			bv, _ := strconv.Atoi(bi)
			if c := cmp.Compare(av, bv); c != 0 {
				return c
			}
		case aNum != bNum:
			if aNum {
				return -1
			}
			return 1
		default:
			if c := cmp.Compare(ai, bi); c != 0 {
				return c
			}
		}
	}
	return cmp.Compare(len(a.pre), len(b.pre))
}

// CheckMinTownCrierVersion validates an optional minimum TownCrier app version (SemVer) against the running host version.
func CheckMinTownCrierVersion(minRequired, hostAppVersion string) *pluginv1.APIError {
	reqTrimmed := strings.TrimSpace(minRequired)
	if reqTrimmed == "" {
		return nil
	}
	reqVer, ok := parseSemVer(reqTrimmed)
	if !ok {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: fmt.Sprintf("Plugin declared invalid min_towncrier_version %q", reqTrimmed),
		}
	}
	hostTrimmed := strings.TrimSpace(hostAppVersion)
	if hostTrimmed == "" || strings.EqualFold(hostTrimmed, "dev") {
		return nil
	}
	hostVer, ok := parseSemVer(hostTrimmed)
	if !ok {
		return nil
	}
	if compareSemVer(hostVer, reqVer) < 0 {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_API_VERSION,
			Message: fmt.Sprintf("Plugin requires TownCrier %s or newer (installed: %s) — please update TownCrier", reqTrimmed, hostTrimmed),
		}
	}
	return nil
}

// ResolveGrantedCapabilities returns the deduplicated list of trimmed capabilities
// from required and optional that are supported by this host.
func ResolveGrantedCapabilities(required, optional []string) []string {
	var out []string
	seen := make(map[string]struct{}, len(required)+len(optional))
	for _, list := range [][]string{required, optional} {
		for _, raw := range list {
			capName := strings.TrimSpace(raw)
			if capName == "" {
				continue
			}
			if _, ok := seen[capName]; ok {
				continue
			}
			if slices.Contains(SupportedCapabilities, capName) {
				seen[capName] = struct{}{}
				out = append(out, capName)
			}
		}
	}
	return out
}

// CheckCapabilities verifies all capabilities requested by a plugin manifest are supported by this host.
func CheckCapabilities(required []string) *pluginv1.APIError {
	for _, rawCap := range required {
		capName := strings.TrimSpace(rawCap)
		if capName == "" {
			continue
		}
		if !slices.Contains(SupportedCapabilities, capName) {
			return &pluginv1.APIError{
				Code:              pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_CAPABILITY,
				Message:           fmt.Sprintf("Plugin requires capability %q which is not supported by TownCrier API v%s", capName, HostVersionString()),
				Detail:            "Supported capabilities: " + strings.Join(SupportedCapabilities, ", "),
				RequiredMajor:     HostAPIMajor,
				RequiredMinor:     HostAPIMinor,
				MissingCapability: capName,
			}
		}
	}
	return nil
}

// isValidOverlayWidgetID reports whether id uses only ASCII letters, digits, hyphens, or underscores.
func isValidOverlayWidgetID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		ch := id[i]
		isLetter := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
		isDigit := ch >= '0' && ch <= '9'
		if !isLetter && !isDigit && ch != '-' && ch != '_' {
			return false
		}
	}
	return true
}

// ValidateManifest checks manifest invariants and declared permission consistency.
func ValidateManifest(manifest *pluginv1.Manifest) *pluginv1.APIError {
	if manifest == nil {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "Plugin returned nil manifest",
		}
	}
	if len(manifest.GetViews()) > 0 && !manifest.GetPermissions().GetUiViews() {
		return &pluginv1.APIError{
			Code:              pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message:           "Plugin declares declarative UI views without permissions.ui_views",
			MissingCapability: "ui.v1",
		}
	}
	if widgets := manifest.GetOverlayWidgets(); len(widgets) > 0 {
		hasPerm := manifest.GetPermissions().GetOverlayBroadcast() ||
			slices.Contains(manifest.GetRequiredCapabilities(), "overlay.routes.v1") ||
			slices.Contains(manifest.GetRequiredCapabilities(), "overlay.widgets.v1")
		if !hasPerm {
			return &pluginv1.APIError{
				Code:              pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
				Message:           "Plugin declares overlay_widgets without overlay_broadcast permission or overlay.widgets.v1/overlay.routes.v1 capability",
				MissingCapability: "overlay.widgets.v1",
			}
		}
		seen := make(map[string]bool, len(widgets))
		for _, w := range widgets {
			id := strings.TrimSpace(w.GetId())
			if !isValidOverlayWidgetID(id) || id != w.GetId() {
				return &pluginv1.APIError{
					Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
					Message: fmt.Sprintf("Plugin declares invalid overlay widget id %q (must match [A-Za-z0-9_-]+)", w.GetId()),
				}
			}
			if seen[id] {
				return &pluginv1.APIError{
					Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
					Message: fmt.Sprintf("Plugin declares duplicate overlay widget id %q", id),
				}
			}
			seen[id] = true
		}
	}
	return nil
}

// NewHandshakeResponse builds a HandshakeResponse after validating the TCRP preamble.
func NewHandshakeResponse(apiErr *pluginv1.APIError) *pluginv1.HandshakeResponse {
	if apiErr != nil {
		return &pluginv1.HandshakeResponse{
			Ok:                    false,
			Error:                 apiErr,
			HostMajor:             HostAPIMajor,
			HostMinor:             HostAPIMinor,
			HostPatch:             HostAPIPatch,
			SupportedCapabilities: slices.Clone(SupportedCapabilities),
		}
	}
	return &pluginv1.HandshakeResponse{
		Ok:                    true,
		HostMajor:             HostAPIMajor,
		HostMinor:             HostAPIMinor,
		HostPatch:             HostAPIPatch,
		SupportedCapabilities: slices.Clone(SupportedCapabilities),
	}
}

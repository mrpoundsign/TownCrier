package worker

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

// AppID is the canonical application identifier used for worker data/config directories.
const AppID = "com.github.mrpoundsign.towncrier-worker"

// Config holds persisted and CLI-overridable configuration for the remote processing worker.
type Config struct {
	Listen                string `json:"listen"`
	DiscoveryPort         int    `json:"discovery_port"`
	Name                  string `json:"name"`
	ModelDir              string   `json:"model_dir"`
	TTSModels             []string `json:"tts_models,omitempty"`
	STTModelDir           string   `json:"stt_model_dir"`
	STTModel              string `json:"stt_model,omitempty"`
	UseGPU                bool   `json:"use_gpu"`
	TTSUseGPU             *bool  `json:"tts_gpu,omitempty"`
	Threads               int    `json:"threads"`
	MaxClauseWords        int    `json:"max_clause_words"`
	IdleUnloadMin         int    `json:"idle_unload_minutes"`
	OllamaURL             string   `json:"ollama_url"`
	OllamaURLs            []string `json:"ollama_urls,omitempty"`
	LLMOllamaURLs         []string `json:"llm_ollama_urls,omitempty"`
	TranslateModel        string   `json:"translate_model"`
	TranslatePromptFile   string `json:"translate_prompt_file,omitempty"`
	WhisperURL            string `json:"whisper_url"`
	UpdateCheckInterval   string `json:"update_check_interval"`
	UpdateIdleDuration    string `json:"update_idle_duration"`
	BlendIdleDuration     string `json:"blend_idle_duration"`
	MaxCustomBlends       int    `json:"max_custom_blends"`
	Token                 string   `json:"token"`
	PeerOnly              bool     `json:"peer_only,omitempty"`
	TTSPeerURLs           []string `json:"tts_peer_urls,omitempty"`
	TTSPeerToken          string   `json:"tts_peer_token,omitempty"`
	DiscoverTTSPeers      bool     `json:"discover_tts_peers,omitempty"`
	DisableSTT            bool     `json:"disable_stt,omitempty"`
	DisableTranslate      bool     `json:"disable_translate,omitempty"`
	AutoStartServer       bool     `json:"auto_start_server"`
	MinimizeToTrayOnClose bool   `json:"minimize_to_tray_on_close"`
	AutoStartOllama       bool   `json:"auto_start_ollama"`
	StartAtLogin          bool   `json:"start_at_login"`
	StartMinimized        bool   `json:"start_minimized"`
}

// BoundAddress describes a network interface and HTTP URL exposed by the worker.
type BoundAddress struct {
	Interface string `json:"interface"`
	URL       string `json:"url"`
	Virtual   bool   `json:"virtual,omitempty"`
}

// EffectiveTTSUseGPU returns whether TTS should use GPU acceleration,
// honoring the explicit TTSUseGPU override when set and falling back to UseGPU.
func (c Config) EffectiveTTSUseGPU() bool {
	if c.TTSUseGPU != nil {
		return *c.TTSUseGPU
	}
	return c.UseGPU
}

// DefaultConfig returns the default worker configuration.
func DefaultConfig() Config {
	host, _ := os.Hostname()
	if strings.TrimSpace(host) == "" {
		host = "towncrier-worker"
	}
	threads := min(max(runtime.NumCPU()/2, 4), 8)
	sttModel := stt.DefaultModelFamily
	if envModel := strings.TrimSpace(os.Getenv("TOWNCRIER_STT_MODEL")); envModel != "" {
		sttModel = stt.NormalizeModelFamily(envModel)
	}
	translateModel := translate.DefaultOllamaModel
	if envTrModel := strings.TrimSpace(os.Getenv("TOWNCRIER_TRANSLATE_MODEL")); envTrModel != "" {
		translateModel = envTrModel
	}
	var ttsUseGPU *bool
	if rawTTSGPU := strings.TrimSpace(os.Getenv("TOWNCRIER_TTS_GPU")); rawTTSGPU != "" {
		if parsed, err := strconv.ParseBool(rawTTSGPU); err == nil {
			ttsUseGPU = &parsed
		}
	}
	ollamaURL := translate.DefaultOllamaURL
	var ollamaURLs []string
	if envURLs := ParseOllamaURLList(os.Getenv("TOWNCRIER_OLLAMA_URLS")); len(envURLs) > 0 {
		ollamaURLs = envURLs
		ollamaURL = envURLs[0]
	}
	llmOllamaURLs := ParseOllamaURLList(os.Getenv("TOWNCRIER_LLM_OLLAMA_URLS"), os.Getenv("TOWNCRIER_LLM_OLLAMA_URL"))
	ttsModels := parseTTSModels(os.Getenv("TOWNCRIER_TTS_MODELS"))
	ttsPeerURLs := ParseOllamaURLList(os.Getenv("TOWNCRIER_TTS_PEER_URLS"), os.Getenv("TOWNCRIER_TTS_PEER_URL"))
	peerOnly, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("TOWNCRIER_PEER_ONLY")))
	discoverPeers, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("TOWNCRIER_DISCOVER_TTS_PEERS")))
	disableSTT, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("TOWNCRIER_DISABLE_STT")))
	disableTranslate, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("TOWNCRIER_DISABLE_TRANSLATE")))
	return Config{
		Listen:                FormatListenAddr(remote.DefaultPort),
		DiscoveryPort:         remote.DefaultDiscoveryPort,
		Name:                  host,
		ModelDir:              tts.DefaultModelDir(),
		TTSModels:             ttsModels,
		STTModelDir:           stt.DefaultSTTModelDir(),
		STTModel:              sttModel,
		UseGPU:                true,
		TTSUseGPU:             ttsUseGPU,
		Threads:               threads,
		MaxClauseWords:        tts.DefaultMaxClauseWords,
		IdleUnloadMin:         0,
		OllamaURL:             ollamaURL,
		OllamaURLs:            ollamaURLs,
		LLMOllamaURLs:         llmOllamaURLs,
		TranslateModel:        translateModel,
		TranslatePromptFile:   os.Getenv("TOWNCRIER_TRANSLATE_PROMPT_FILE"),
		WhisperURL:            os.Getenv("TOWNCRIER_WHISPER_URL"),
		UpdateCheckInterval:   "30m",
		UpdateIdleDuration:    "1h",
		BlendIdleDuration:     "24h",
		MaxCustomBlends:       remote.DefaultMaxCustomBlends,
		Token:                 os.Getenv("TOWNCRIER_REMOTE_TOKEN"),
		PeerOnly:              peerOnly,
		TTSPeerURLs:           ttsPeerURLs,
		TTSPeerToken:          os.Getenv("TOWNCRIER_TTS_PEER_TOKEN"),
		DiscoverTTSPeers:      discoverPeers,
		DisableSTT:            disableSTT,
		DisableTranslate:      disableTranslate,
		AutoStartServer:       true,
		MinimizeToTrayOnClose: true,
		AutoStartOllama:       false,
		StartAtLogin:          false,
		StartMinimized:        false,
	}
}

// DefaultConfigPath returns the default per-user JSON configuration path for the worker GUI.
func DefaultConfigPath() string {
	if cfgDir, err := os.UserConfigDir(); err == nil && strings.TrimSpace(cfgDir) != "" {
		return filepath.Join(cfgDir, AppID, "worker.json")
	}
	return filepath.Join(".", AppID, "worker.json")
}

// LoadConfig reads a JSON worker config file merged on top of DefaultConfig.
// If the file does not exist, DefaultConfig and a nil error are returned.
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	if strings.TrimSpace(path) == "" {
		return cfg, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return cfg, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return cfg, nil
	}
	var rawKeys map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawKeys); err == nil {
		if _, hasLegacy := rawKeys["ollama_url"]; hasLegacy {
			if _, hasMulti := rawKeys["ollama_urls"]; !hasMulti {
				cfg.OllamaURLs = nil
			}
		}
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	if strings.TrimSpace(cfg.STTModel) == "" {
		cfg.STTModel = stt.DefaultModelFamily
	} else {
		cfg.STTModel = stt.NormalizeModelFamily(cfg.STTModel)
	}
	if strings.TrimSpace(cfg.TranslateModel) == "" {
		cfg.TranslateModel = translate.DefaultOllamaModel
	}
	return cfg, nil
}

// ParseOllamaURLList splits raw endpoint strings on commas, semicolons, or newlines,
// trims whitespace and trailing slashes, and deduplicates URLs while preserving order.
func ParseOllamaURLList(raw ...string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, item := range raw {
		for part := range strings.FieldsFuncSeq(item, func(r rune) bool {
			return r == ',' || r == ';' || r == '\n' || r == '\r'
		}) {
			u := strings.TrimRight(strings.TrimSpace(part), "/")
			if u == "" {
				continue
			}
			if _, dup := seen[u]; dup {
				continue
			}
			seen[u] = struct{}{}
			out = append(out, u)
		}
	}
	return out
}

// EffectiveOllamaURLs returns the normalized list of Ollama endpoint URLs for translation
// (and general LLM chat unless LLMOllamaURLs is set), falling back to DefaultOllamaURL.
func (c Config) EffectiveOllamaURLs() []string {
	if urls := ParseOllamaURLList(c.OllamaURLs...); len(urls) > 0 {
		return urls
	}
	if urls := ParseOllamaURLList(c.OllamaURL); len(urls) > 0 {
		return urls
	}
	return []string{translate.DefaultOllamaURL}
}

// EffectiveLLMOllamaURLs returns the normalized list of dedicated Ollama endpoint URLs for /v1/llm/chat,
// or nil when /v1/llm/chat should share the main Ollama pool.
func (c Config) EffectiveLLMOllamaURLs() []string {
	return ParseOllamaURLList(c.LLMOllamaURLs...)
}

// EffectiveTTSPeerURLs returns the normalized list of remote peer worker URLs to route
// non-local TTS requests to.
func (c Config) EffectiveTTSPeerURLs() []string {
	return ParseOllamaURLList(c.TTSPeerURLs...)
}

// EffectiveTTSPeerToken returns the bearer token used when connecting to peer TTS workers,
// falling back to Token when TTSPeerToken is empty.
func (c Config) EffectiveTTSPeerToken() string {
	if tok := strings.TrimSpace(c.TTSPeerToken); tok != "" {
		return tok
	}
	return strings.TrimSpace(c.Token)
}

func parseTTSModels(raw ...string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, item := range raw {
		for part := range strings.FieldsFuncSeq(item, func(r rune) bool {
			return r == ',' || r == ';' || r == '\n' || r == '\r'
		}) {
			fam := strings.ToLower(strings.TrimSpace(part))
			if fam == "kokoro_intl" {
				fam = "kokoro"
			}
			if fam == "" {
				continue
			}
			if _, dup := seen[fam]; dup {
				continue
			}
			seen[fam] = struct{}{}
			out = append(out, fam)
		}
	}
	return out
}

// EffectiveTTSModels returns the normalized list of server-allowed TTS model families,
// or nil when all installed/requested TTS families are permitted.
func (c Config) EffectiveTTSModels() []string {
	return parseTTSModels(c.TTSModels...)
}

// SaveConfig atomically writes cfg as indented JSON to path.
func SaveConfig(path string, cfg Config) error {
	clean := filepath.Clean(path)
	dir := filepath.Dir(clean)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	tmpFile, err := os.CreateTemp(dir, "worker-config-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(payload); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, clean); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// ParsePort extracts the TCP port from a listen address such as ":8770" or "0.0.0.0:8770".
func ParsePort(listen string) int {
	trimmed := strings.TrimSpace(listen)
	if trimmed == "" {
		return remote.DefaultPort
	}
	if p, err := strconv.Atoi(trimmed); err == nil && p > 0 && p <= 65535 {
		return p
	}
	_, portStr, err := net.SplitHostPort(trimmed)
	if err != nil {
		return remote.DefaultPort
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p <= 0 || p > 65535 {
		return remote.DefaultPort
	}
	return p
}

// FormatListenAddr returns ":<port>", falling back to remote.DefaultPort if port is invalid.
func FormatListenAddr(port int) string {
	if port <= 0 || port > 65535 {
		port = remote.DefaultPort
	}
	return ":" + strconv.Itoa(port)
}

var virtualAdapterHints = []string{
	"vethernet", "wsl", "hyper-v", "docker", "tailscale",
	"zerotier", "vmware", "virtualbox", "vbox", "wireguard",
	"nordlynx", "tun", "tap", "utun", "br-", "veth",
}

func isVirtualOrVPNInterface(ifaceName string, ipv4 net.IP) bool {
	lower := strings.ToLower(strings.TrimSpace(ifaceName))
	for _, hint := range virtualAdapterHints {
		if strings.Contains(lower, hint) {
			return true
		}
	}
	// CGNAT 100.64.0.0/10 (used by Tailscale and similar overlays).
	if len(ipv4) == 4 && ipv4[0] == 100 && ipv4[1] >= 64 && ipv4[1] <= 127 {
		return true
	}
	return false
}

type boundCandidate struct {
	addr BoundAddress
	tier int
}

func sortBoundCandidates(cands []boundCandidate) []BoundAddress {
	slices.SortFunc(cands, func(a, b boundCandidate) int {
		if a.tier != b.tier {
			return a.tier - b.tier
		}
		if c := strings.Compare(strings.ToLower(a.addr.Interface), strings.ToLower(b.addr.Interface)); c != 0 {
			return c
		}
		return strings.Compare(a.addr.URL, b.addr.URL)
	})
	out := make([]BoundAddress, len(cands))
	for i, c := range cands {
		out[i] = c.addr
	}
	return out
}

func classifyBoundAddress(ifaceName string, ipv4 net.IP, portStr string) (boundCandidate, bool) {
	if ipv4 == nil {
		return boundCandidate{}, false
	}
	v4 := ipv4.To4()
	if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() || v4.IsUnspecified() {
		return boundCandidate{}, false
	}
	virtual := isVirtualOrVPNInterface(ifaceName, v4)
	tier := 2
	switch {
	case !virtual && v4.IsPrivate():
		tier = 0
	case !virtual:
		tier = 1
	}
	name := strings.TrimSpace(ifaceName)
	if name == "" {
		name = "Interface"
	}
	return boundCandidate{
		addr: BoundAddress{
			Interface: name,
			URL:       "http://" + net.JoinHostPort(v4.String(), portStr),
			Virtual:   virtual,
		},
		tier: tier,
	}, true
}

// LocalBoundAddresses returns all active non-loopback IPv4 http://<ip>:<port> URLs,
// sorted with physical RFC1918 LAN adapters first and virtual/VPN adapters after.
func LocalBoundAddresses(port int) []BoundAddress {
	if port <= 0 || port > 65535 {
		port = remote.DefaultPort
	}
	portStr := strconv.Itoa(port)
	var cands []boundCandidate
	seen := make(map[string]struct{})

	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, aErr := iface.Addrs()
			if aErr != nil {
				continue
			}
			for _, addr := range addrs {
				var ip net.IP
				switch v := addr.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}
				cand, ok := classifyBoundAddress(iface.Name, ip, portStr)
				if !ok {
					continue
				}
				if _, dup := seen[cand.addr.URL]; dup {
					continue
				}
				seen[cand.addr.URL] = struct{}{}
				cands = append(cands, cand)
			}
		}
	}

	if len(cands) == 0 {
		return []BoundAddress{{
			Interface: "Localhost",
			URL:       "http://127.0.0.1:" + portStr,
		}}
	}
	return sortBoundCandidates(cands)
}

// LocalLANURLs returns candidate http://<ip>:<port> URLs on active non-loopback IPv4 interfaces,
// prioritizing physical RFC1918 LAN addresses over virtual/VPN interfaces.
func LocalLANURLs(port int) []string {
	bound := LocalBoundAddresses(port)
	out := make([]string, len(bound))
	for i, b := range bound {
		out[i] = b.URL
	}
	return out
}

// PrimaryLANURL returns the best LAN URL for connecting clients to this worker.
func PrimaryLANURL(port int) string {
	urls := LocalLANURLs(port)
	if len(urls) > 0 {
		return urls[0]
	}
	return "http://127.0.0.1:" + strconv.Itoa(max(port, 1))
}

// GenerateToken returns a cryptographically random 32-character hex bearer token.
func GenerateToken() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(buf[:])
}

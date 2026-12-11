package bots

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

//go:embed known_bots.json
var defaultKnownBotsJSON []byte

type knownBotsFile struct {
	Version   int                 `json:"version"`
	Global    []string            `json:"global,omitempty"`
	Platforms map[string][]string `json:"platforms,omitempty"`
}

// Matcher identifies stream bots and checks ignore/allow rules for chat messages.
type Matcher struct {
	mu              sync.RWMutex
	persistMu       sync.Mutex
	version         int
	cachedVersion   int
	globalKnown     map[string]struct{}
	knownByPlatform map[string]map[string]struct{}
}

var (
	defaultMatcherOnce sync.Once
	defaultMatcherInst *Matcher
)

func getDefaultMatcher() *Matcher {
	defaultMatcherOnce.Do(func() {
		m, err := NewMatcher()
		if err == nil {
			defaultMatcherInst = m
		}
	})
	return defaultMatcherInst
}

func normalizeBotName(name string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(name), "@"))
}

func normalizePlatform(platform string) string {
	p := strings.ToLower(strings.TrimSpace(platform))
	switch p {
	case "", "*", "all", "all platforms":
		return "all"
	default:
		return p
	}
}

func isRecognizedBotPlatform(p string) bool {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "all", "all platforms", "*", "twitch", "youtube", "kick", "tiktok":
		return true
	default:
		return false
	}
}

// ParseCustomBotEntry parses a custom bot entry in either "platform:username" or "username" format.
// Plain usernames without a recognized platform prefix default to "all".
func ParseCustomBotEntry(raw string) (platform, username string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "all", ""
	}
	if plat, name, ok := strings.Cut(trimmed, ":"); ok && isRecognizedBotPlatform(plat) {
		return normalizePlatform(plat), normalizeBotName(name)
	}
	return "all", normalizeBotName(trimmed)
}

// FormatCustomBotEntry formats a platform and username into a canonical custom bot config entry.
// Entries for "all" platforms omit the prefix for backwards compatibility.
func FormatCustomBotEntry(platform, username string) string {
	plat := normalizePlatform(platform)
	name := normalizeBotName(username)
	if name == "" {
		return ""
	}
	if plat == "all" {
		return name
	}
	return plat + ":" + name
}

func parseKnownBotsJSON(data []byte) (int, map[string]struct{}, map[string]map[string]struct{}, error) {
	global := make(map[string]struct{})
	byPlatform := make(map[string]map[string]struct{})

	var structured knownBotsFile
	if err := json.Unmarshal(data, &structured); err == nil &&
		(structured.Version > 0 || len(structured.Platforms) > 0 || len(structured.Global) > 0) {
		if len(structured.Platforms) == 0 && len(structured.Global) == 0 {
			return 0, nil, nil, fmt.Errorf("known bots version %d has no platforms or global entries", structured.Version)
		}
		for _, b := range structured.Global {
			if n := normalizeBotName(b); n != "" {
				global[n] = struct{}{}
			}
		}
		for plat, list := range structured.Platforms {
			p := normalizePlatform(plat)
			if p == "all" {
				for _, b := range list {
					if n := normalizeBotName(b); n != "" {
						global[n] = struct{}{}
					}
				}
				continue
			}
			set := byPlatform[p]
			if set == nil {
				set = make(map[string]struct{}, len(list))
				byPlatform[p] = set
			}
			for _, b := range list {
				if n := normalizeBotName(b); n != "" {
					set[n] = struct{}{}
				}
			}
		}
		return structured.Version, global, byPlatform, nil
	}

	var legacy []string
	if err := json.Unmarshal(data, &legacy); err != nil {
		return 0, nil, nil, fmt.Errorf("unmarshal known bots: %w", err)
	}
	for _, b := range legacy {
		if n := normalizeBotName(b); n != "" {
			global[n] = struct{}{}
		}
	}
	return 0, global, byPlatform, nil
}

// NewMatcher creates a new bot matcher initialized with embedded known bots.
func NewMatcher() (*Matcher, error) {
	ver, global, byPlatform, err := parseKnownBotsJSON(defaultKnownBotsJSON)
	if err != nil {
		return nil, err
	}
	return &Matcher{
		version:         ver,
		globalKnown:     global,
		knownByPlatform: byPlatform,
	}, nil
}

// Version returns the active known bots list version.
func (m *Matcher) Version() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.version
}

// LoadCache loads a cached known_bots.json file from disk if it exists and is newer than the current list.
func (m *Matcher) LoadCache(cachePath string) error {
	if strings.TrimSpace(cachePath) == "" {
		return nil
	}
	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	data, err := os.ReadFile(cachePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	ver, global, byPlatform, err := parseKnownBotsJSON(data)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if ver > m.cachedVersion {
		m.cachedVersion = ver
	}
	if ver > m.version {
		m.version = ver
		m.globalKnown = global
		m.knownByPlatform = byPlatform
	}
	return nil
}

// ShouldIgnore determines whether a chat message should be discarded due to bot or broadcaster filtering.
func (m *Matcher) ShouldIgnore(event *chat.Event, cfg *config.Config) bool {
	if event == nil || cfg == nil {
		return false
	}

	userNameLower := strings.ToLower(strings.TrimSpace(event.UserName))
	uNameClean := normalizeBotName(event.UserName)
	uIDLower := normalizeBotName(event.UserID)
	eventPlat := strings.ToLower(strings.TrimSpace(event.Platform))

	// 1. Viewer Table Overrides (Allowed vs Ignored)
	// Case-insensitive lookup by platform, userID, and username
	if len(cfg.Viewers) > 0 {
		if v, ok := config.LookupViewer(cfg.Viewers, event.Platform, event.UserID, event.UserName); ok {
			if v.Allowed {
				return false
			}
			if v.Ignored {
				return true
			}
		}
	}

	// 2. Platform Bot Signal
	if event.IsBotSignal {
		return true
	}

	// 3. User-Configured Custom Bots List (supports "platform:username" or plain "username" -> "all")
	for _, cb := range cfg.Bots.CustomBots {
		cbPlat, cbName := ParseCustomBotEntry(cb)
		if cbName == "" {
			continue
		}
		if cbPlat != "all" && eventPlat != "" && cbPlat != eventPlat {
			continue
		}
		if cbPlat != "all" && eventPlat == "" {
			continue
		}
		if cbName == uNameClean || cbName == userNameLower || (uIDLower != "" && cbName == uIDLower) {
			return true
		}
	}

	// 4. Known Bots List (per-platform + global)
	if cfg.Bots.IgnoreKnownBots {
		if m.isKnownBotLocked(eventPlat, uNameClean, userNameLower) {
			return true
		}
	}

	return false
}

func (m *Matcher) isKnownBotLocked(platform, uNameClean, userNameLower string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if _, ok := m.globalKnown[uNameClean]; ok {
		return true
	}
	if userNameLower != uNameClean {
		if _, ok := m.globalKnown[userNameLower]; ok {
			return true
		}
	}

	if platform != "" {
		if set := m.knownByPlatform[platform]; set != nil {
			if _, ok := set[uNameClean]; ok {
				return true
			}
			if userNameLower != uNameClean {
				if _, ok := set[userNameLower]; ok {
					return true
				}
			}
		}
		return false
	}

	// When no platform is specified on the event, check across all platform lists.
	for _, set := range m.knownByPlatform {
		if _, ok := set[uNameClean]; ok {
			return true
		}
		if userNameLower != uNameClean {
			if _, ok := set[userNameLower]; ok {
				return true
			}
		}
	}
	return false
}

// ExcludedUserNames returns the deduplicated list of lowercased bot and ignored entries
// from the active configuration (known bots if enabled, custom bots, and ignored viewers,
// minus any explicitly allowed viewer accounts). Platform-scoped entries use "platform:username"
// format, while global entries use plain "username".
func ExcludedUserNames(cfg *config.Config) []string {
	if m := getDefaultMatcher(); m != nil {
		return m.ExcludedUserNames(cfg)
	}
	return nil
}

// ExcludedUserNames returns the deduplicated list of lowercased bot and ignored entries
// using this matcher's active known bots list.
func (m *Matcher) ExcludedUserNames(cfg *config.Config) []string {
	allowedGlobal := make(map[string]struct{})
	allowedByPlat := make(map[string]struct{})
	seen := make(map[string]struct{})
	var result []string

	addEntry := func(plat, name string) {
		n := normalizeBotName(name)
		if n == "" {
			return
		}
		p := normalizePlatform(plat)
		if _, isAllowed := allowedGlobal[n]; isAllowed {
			return
		}
		if p != "all" {
			if _, isAllowed := allowedByPlat[p+":"+n]; isAllowed {
				return
			}
		}
		key := n
		if p != "all" {
			key = p + ":" + n
		}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		result = append(result, key)
	}

	if cfg != nil {
		for _, v := range cfg.Viewers {
			if v.Allowed {
				for _, acc := range v.EffectiveAccounts() {
					n := normalizeBotName(acc.UserID)
					if n == "" {
						continue
					}
					p := normalizePlatform(acc.Platform)
					if p == "all" {
						allowedGlobal[n] = struct{}{}
					} else {
						allowedByPlat[p+":"+n] = struct{}{}
					}
				}
			}
		}
		for _, v := range cfg.Viewers {
			if v.Ignored && !v.Allowed {
				for _, acc := range v.EffectiveAccounts() {
					addEntry(acc.Platform, acc.UserID)
				}
			}
		}
		for _, cb := range cfg.Bots.CustomBots {
			plat, name := ParseCustomBotEntry(cb)
			addEntry(plat, name)
		}
	}

	if cfg == nil || cfg.Bots.IgnoreKnownBots {
		m.mu.RLock()
		for kb := range m.globalKnown {
			addEntry("all", kb)
		}
		for plat, set := range m.knownByPlatform {
			for kb := range set {
				addEntry(plat, kb)
			}
		}
		m.mu.RUnlock()
	}

	slices.Sort(result)
	return result
}

// IsKnownBot reports whether the given name is in the known bots set on any platform.
func (m *Matcher) IsKnownBot(name string) bool {
	n := normalizeBotName(name)
	if n == "" {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.globalKnown[n]; ok {
		return true
	}
	for _, set := range m.knownByPlatform {
		if _, ok := set[n]; ok {
			return true
		}
	}
	return false
}

// IsKnownBotForPlatform reports whether the given name is a known bot on the specified platform.
func (m *Matcher) IsKnownBotForPlatform(platform, name string) bool {
	n := normalizeBotName(name)
	if n == "" {
		return false
	}
	p := normalizePlatform(platform)
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.globalKnown[n]; ok {
		return true
	}
	if p == "all" {
		for _, set := range m.knownByPlatform {
			if _, ok := set[n]; ok {
				return true
			}
		}
		return false
	}
	if set := m.knownByPlatform[p]; set != nil {
		_, ok := set[n]
		return ok
	}
	return false
}

// AddBot adds a bot username to the global known bots set.
func (m *Matcher) AddBot(name string) {
	m.AddBotForPlatform("all", name)
}

// AddBotForPlatform adds a bot username to the specified platform (or global if "all").
func (m *Matcher) AddBotForPlatform(platform, name string) {
	n := normalizeBotName(name)
	if n == "" {
		return
	}
	p := normalizePlatform(platform)
	m.mu.Lock()
	defer m.mu.Unlock()
	if p == "all" {
		m.globalKnown[n] = struct{}{}
		return
	}
	set := m.knownByPlatform[p]
	if set == nil {
		set = make(map[string]struct{})
		m.knownByPlatform[p] = set
	}
	set[n] = struct{}{}
}

// RemoveBot removes a bot username from the global and all platform-specific known bots sets.
func (m *Matcher) RemoveBot(name string) {
	n := normalizeBotName(name)
	if n == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.globalKnown, n)
	for _, set := range m.knownByPlatform {
		delete(set, n)
	}
}

// RemoveBotForPlatform removes a bot username from the specified platform (or global if "all").
func (m *Matcher) RemoveBotForPlatform(platform, name string) {
	n := normalizeBotName(name)
	if n == "" {
		return
	}
	p := normalizePlatform(platform)
	m.mu.Lock()
	defer m.mu.Unlock()
	if p == "all" {
		delete(m.globalKnown, n)
		return
	}
	if set := m.knownByPlatform[p]; set != nil {
		delete(set, n)
	}
}

// IsBroadcaster reports whether the given chat event was authored by the channel's broadcaster,
// based on event roles, configured platform AccountName, or event.Channel.
func IsBroadcaster(event *chat.Event, cfg *config.Config) bool {
	if event == nil {
		return false
	}

	for _, r := range event.Roles {
		switch strings.ToLower(strings.TrimSpace(r)) {
		case "broadcaster", "owner", "streamer", "host":
			return true
		}
	}

	uNameClean := normalizeBotName(event.UserName)
	uIDClean := normalizeBotName(event.UserID)
	if uNameClean == "" && uIDClean == "" {
		return false
	}

	if cfg != nil && len(cfg.Platforms) > 0 {
		platKey := strings.ToLower(strings.TrimSpace(event.Platform))
		pCfg, ok := cfg.Platforms[platKey]
		if !ok {
			pCfg, ok = cfg.Platforms[event.Platform]
		}
		if ok {
			accClean := normalizeBotName(pCfg.AccountName)
			if accClean != "" && ((uNameClean != "" && uNameClean == accClean) || (uIDClean != "" && uIDClean == accClean)) {
				return true
			}
		}
	}

	chClean := normalizeBotName(event.Channel)
	if chClean != "" && uNameClean != "" && uNameClean == chClean {
		return true
	}

	return false
}

// ShouldIgnoreBroadcaster determines whether a chat message should be skipped from TTS
// because IgnoreBroadcaster is enabled and the author is the broadcaster (unless explicitly Allowed).
func ShouldIgnoreBroadcaster(event *chat.Event, cfg *config.Config) bool {
	if event == nil || cfg == nil || !cfg.Bots.IgnoreBroadcaster {
		return false
	}
	if event.Kind != "" && event.Kind != chat.EventKindMessage {
		return false
	}
	if len(cfg.Viewers) > 0 {
		if v, ok := config.LookupViewer(cfg.Viewers, event.Platform, event.UserID, event.UserName); ok && v.Allowed {
			return false
		}
	}
	return IsBroadcaster(event, cfg)
}

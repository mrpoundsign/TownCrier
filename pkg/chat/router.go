package chat

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

// ResolvedSpeech contains the fully resolved voice, speed, pitch, spatial seat, and formatted text ready for TTS.
type ResolvedSpeech struct {
	Text        string
	VoiceID     string
	Speed       float32
	Pitch       float32
	SpeakEmotes bool
	Coalesced   bool
	SpatialSeat *AudienceSeat
	Event       *Event
}

// Router coordinates voice resolution, text formatting, and consecutive-speaker coalescing across global and platform rules.
type Router struct {
	mu             sync.Mutex
	nowFn          func() time.Time
	pronouns       *PronounCache
	voiceTracker   *ChatterVoiceTracker
	spatialTracker *ChatterSpatialTracker
	voicePoolFn    func(cfg *config.Config) []string
	lastSpeakerKey string
	lastSpokenName string
	lastSpeakerAt  time.Time
}

// NewRouter creates a new speech router.
func NewRouter() *Router {
	return &Router{
		nowFn:          time.Now,
		pronouns:       NewPronounCache(),
		voiceTracker:   NewChatterVoiceTracker(),
		spatialTracker: NewChatterSpatialTracker(),
	}
}

func (r *Router) chatterVoiceTracker() *ChatterVoiceTracker {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.voiceTracker == nil {
		r.voiceTracker = NewChatterVoiceTracker()
	}
	return r.voiceTracker
}

func (r *Router) chatterSpatialTracker() *ChatterSpatialTracker {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.spatialTracker == nil {
		r.spatialTracker = NewChatterSpatialTracker()
	}
	return r.spatialTracker
}

// ResetChatterVoices clears active session chatter-to-voice collision-avoidance assignments.
func (r *Router) ResetChatterVoices() {
	r.chatterVoiceTracker().Reset()
}

// ResetChatterPositions clears active session chatter spatial seat assignments.
func (r *Router) ResetChatterPositions() {
	r.chatterSpatialTracker().Reset()
}

// RecordChatterVoice commits the chosen voice for a message chatter into the session collision tracker.
func (r *Router) RecordChatterVoice(event *Event, voiceID string) {
	if event == nil || event.Kind != EventKindMessage || strings.TrimSpace(voiceID) == "" {
		return
	}
	handle := strings.TrimSpace(event.UserName)
	if handle == "" {
		handle = strings.TrimSpace(event.DisplayName)
	}
	if handle == "" {
		handle = strings.TrimSpace(event.UserID)
	}
	if handle == "" {
		return
	}
	r.chatterVoiceTracker().Commit(event.Platform, handle, voiceID)
}

func spatialHandleForEvent(event *Event) string {
	if event == nil {
		return ""
	}
	if handle := strings.TrimSpace(event.UserName); handle != "" {
		return handle
	}
	if handle := strings.TrimSpace(event.UserID); handle != "" {
		return handle
	}
	return strings.TrimSpace(event.DisplayName)
}

func (r *Router) selectSpatialSeat(event *Event, cfg *config.Config, commit bool) *AudienceSeat {
	if event == nil || cfg == nil || !cfg.Audio.SpatialAudio.Enabled {
		return nil
	}
	if event.Kind != EventKindMessage && !cfg.Audio.SpatialAudio.SpatializeAlerts {
		return nil
	}
	spatialHandle := spatialHandleForEvent(event)
	if spatialHandle == "" {
		return nil
	}
	seat := r.chatterSpatialTracker().Select(ChatterSpatialSelectOptions{
		Platform:    event.Platform,
		UserName:    spatialHandle,
		DisplayName: event.DisplayName,
		Commit:      commit,
	})
	return &seat
}

// AssignChatterPosition atomically selects and commits a deterministic front-audience spatial seat
// for the event when spatial audio is enabled and applicable to the event kind.
func (r *Router) AssignChatterPosition(event *Event, cfg *config.Config) *AudienceSeat {
	return r.selectSpatialSeat(event, cfg, true)
}

// RecordChatterPosition commits the chosen spatial seat index for an event's chatter into the session tracker.
func (r *Router) RecordChatterPosition(event *Event, seatIndex int) {
	handle := spatialHandleForEvent(event)
	if handle == "" {
		return
	}
	r.chatterSpatialTracker().Commit(event.Platform, handle, seatIndex)
}

// PronounCache returns the router's two-tier pronoun cache.
func (r *Router) PronounCache() *PronounCache {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pronouns == nil {
		r.pronouns = NewPronounCache()
	}
	return r.pronouns
}

// SetVoicePoolProvider registers a callback returning the active pool of TTS voice IDs for chatter hashing.
func (r *Router) SetVoicePoolProvider(fn func(cfg *config.Config) []string) {
	r.mu.Lock()
	r.voicePoolFn = fn
	r.mu.Unlock()
}

func (r *Router) availableVoices(cfg *config.Config) []string {
	r.mu.Lock()
	fn := r.voicePoolFn
	r.mu.Unlock()
	if fn != nil {
		if pool := fn(cfg); len(pool) > 0 {
			return pool
		}
	}
	if cfg != nil {
		models := cfg.TTS.EffectiveEnabledModels()
		pool := tts.VoiceIDsForModels(models)
		if cfg.GlobalChatRules.AutoBlendCount > 0 {
			pool = append(pool, tts.AutoVoiceIDsForModels(models)...)
		}
		return pool
	}
	return tts.VoiceIDsForModels([]string{"supertonic"})
}

// SetClock overrides the time source used for consecutive-speaker coalescing windows (useful for unit tests).
func (r *Router) SetClock(fn func() time.Time) {
	if fn == nil {
		fn = time.Now
	}
	r.mu.Lock()
	r.nowFn = fn
	r.mu.Unlock()
}

func (r *Router) now() time.Time {
	r.mu.Lock()
	fn := r.nowFn
	r.mu.Unlock()
	if fn == nil {
		return time.Now()
	}
	return fn()
}

// ResetSpeaker clears any active consecutive-speaker continuation state (e.g. on Panic Mute, mode toggle, or session reset).
func (r *Router) ResetSpeaker() {
	r.mu.Lock()
	r.lastSpeakerKey = ""
	r.lastSpokenName = ""
	r.lastSpeakerAt = time.Time{}
	r.mu.Unlock()
}

// SpeakerKey returns the canonical lowercased "platform:userid" (or username fallback) speaker key for an event.
func SpeakerKey(event *Event) string {
	if event == nil {
		return ""
	}
	idOrName := strings.TrimSpace(event.UserID)
	if idOrName == "" {
		idOrName = strings.TrimSpace(event.UserName)
	}
	if idOrName == "" {
		idOrName = strings.TrimSpace(event.DisplayName)
	}
	idOrName = strings.TrimLeft(idOrName, "@")
	if idOrName == "" {
		return ""
	}
	return config.ViewerKey(event.Platform, idOrName)
}

func resolveSpokenName(event *Event, cfg *config.Config) string {
	if event == nil {
		return ""
	}
	var viewerNickname string
	if cfg != nil && len(cfg.Viewers) > 0 {
		if v, ok := config.LookupViewer(cfg.Viewers, event.Platform, event.UserID, event.UserName); ok {
			viewerNickname = strings.TrimSpace(v.Nickname)
		}
	}
	if viewerNickname != "" {
		return strings.TrimLeft(viewerNickname, "@")
	}
	spokenName := event.DisplayName
	if !HasVisibleText(spokenName) {
		spokenName = event.UserName
	}
	spokenName = strings.TrimLeft(strings.TrimSpace(spokenName), "@")
	if spokenName != "" && cfg != nil && cfg.EffectiveNaturalizeNames(event.Platform) {
		spokenName = NaturalizeUsername(spokenName)
	}
	return spokenName
}

func (r *Router) recordSpokenLocked(event *Event, speakNames bool, spokenName string, now time.Time) {
	if event != nil && event.Kind == EventKindMessage && speakNames && spokenName != "" && strings.TrimSpace(event.Text) != "" {
		if spKey := SpeakerKey(event); spKey != "" {
			r.lastSpeakerKey = spKey
			r.lastSpokenName = spokenName
			r.lastSpeakerAt = now
			return
		}
	}
	r.lastSpeakerKey = ""
	r.lastSpokenName = ""
	r.lastSpeakerAt = time.Time{}
}

// RecordSpoken updates the consecutive-speaker continuation state after an event has passed all filters and been accepted for speech.
func (r *Router) RecordSpoken(event *Event, cfg *config.Config) {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	var speakNames bool
	var spokenName string
	if event != nil {
		speakNames, _, _, _, _, _, _ = cfg.EffectiveChatRules(event.Platform)
		spokenName = resolveSpokenName(event, cfg)
	}
	now := r.now()
	r.mu.Lock()
	r.recordSpokenLocked(event, speakNames, spokenName, now)
	r.mu.Unlock()
}

// TouchSpeaker refreshes the continuation timestamp when an enqueued message from the active consecutive speaker finishes playing.
func (r *Router) TouchSpeaker(event *Event) {
	if event == nil || event.Kind != EventKindMessage {
		return
	}
	spKey := SpeakerKey(event)
	if spKey == "" {
		return
	}
	now := r.now()
	r.mu.Lock()
	if r.lastSpeakerKey == spKey {
		r.lastSpeakerAt = now
	}
	r.mu.Unlock()
}

// Resolve applies the 4-tier voice resolution hierarchy, consecutive-speaker coalescing, and formatting rules to an event.
func (r *Router) Resolve(event *Event, cfg *config.Config) ResolvedSpeech {
	return r.ResolveWithOptions(event, cfg, true)
}

// ResolveEffectiveSpeed computes the final TTS synthesis speed by multiplying the
// effective default/platform base speed (defaulting to 1.0 when <= 0) by a per-user
// speed multiplier (defaulting to 1.0 when <= 0), clamped to [0.25, 3.0].
func ResolveEffectiveSpeed(baseSpeed, viewerMultiplier float32) float32 {
	if baseSpeed <= 0 {
		baseSpeed = 1.0
	}
	if viewerMultiplier <= 0 {
		viewerMultiplier = 1.0
	}
	speed := baseSpeed * viewerMultiplier
	if speed < 0.25 {
		speed = 0.25
	} else if speed > 3.0 {
		speed = 3.0
	}
	return speed
}

// ResolveEffectivePitch computes the final TTS pitch offset in semitones by adding a per-user
// pitch offset to the effective default/platform base pitch, clamped to [-12.0, +12.0].
func ResolveEffectivePitch(basePitch, viewerOffset float32) float32 {
	return config.ClampPitchSemitones(config.ClampPitchSemitones(basePitch) + config.ClampPitchSemitones(viewerOffset))
}

// ResolveWithOptions resolves voice, speed, and formatted speech text for an event.
// When commitState is true, the router immediately updates its consecutive-speaker tracking state.
// When commitState is false, the caller is responsible for calling RecordSpoken once the event is actually enqueued for speech.
func (r *Router) ResolveWithOptions(event *Event, cfg *config.Config, commitState bool) ResolvedSpeech {
	if event == nil {
		return ResolvedSpeech{
			VoiceID: "af_bella",
			Speed:   1.0,
		}
	}

	if cfg == nil {
		cfg = config.DefaultConfig()
	}

	// 1. Determine effective rules (Per-Setting Platform Overrides vs Global Rules)
	speakNames, speakEmotes, _, _, speakPlatformName, effectiveDefaultVoice, effectiveDefaultSpeed := cfg.EffectiveChatRules(event.Platform)
	effectiveDefaultPitch := cfg.EffectiveChatPitch(event.Platform)
	coalesceSec := cfg.EffectiveCoalesceSeconds(event.Platform)
	pCfg := cfg.Platforms[event.Platform]

	// 2. Lookup Viewer Overrides (case-insensitive)
	var viewerVoice string
	var viewerSpeed float32
	var viewerPitch float32

	if len(cfg.Viewers) > 0 {
		if v, ok := config.LookupViewer(cfg.Viewers, event.Platform, event.UserID, event.UserName); ok {
			viewerVoice = v.Voice
			viewerSpeed = v.Speed
			viewerPitch = v.Pitch
		}
	}

	// 3. Resolve Voice (Viewer -> Event -> Smart Chatter Hash -> Platform -> Global)
	voiceID := viewerVoice
	if voiceID == "" {
		voiceID = event.VoiceOverride
	}
	hashVoices, smartGender := cfg.EffectiveChatterVoiceRules(event.Platform)
	if voiceID == "" && event.Kind == EventKindMessage && hashVoices {
		handle := strings.TrimSpace(event.UserName)
		if handle == "" {
			handle = strings.TrimSpace(event.UserID)
		}
		permittedPool := FilterPermittedVoices(r.availableVoices(cfg), cfg.GlobalChatRules.DisabledChatterVoices)
		var reserved []string
		if cfg.GlobalChatRules.AvoidReservedChatterVoices {
			reserved = collectReservedChatterVoices(cfg, effectiveDefaultVoice)
		}
		voiceID = r.chatterVoiceTracker().Select(ChatterVoiceSelectOptions{
			Platform:        event.Platform,
			UserName:        handle,
			DisplayName:     event.DisplayName,
			AvailableVoices: permittedPool,
			DefaultVoice:    effectiveDefaultVoice,
			SmartGender:     smartGender,
			UnknownPolicy:   cfg.GlobalChatRules.UnknownGenderPolicy,
			Pronouns:        r.PronounCache(),
			ReservedVoices:  reserved,
			Commit:          commitState,
		})
	}
	if voiceID == "" {
		voiceID = effectiveDefaultVoice
	}
	if voiceID == "" {
		voiceID = "af_bella"
	}

	// 4. Resolve Speed (Platform/Global Base Speed * Per-Viewer Multiplier) & Pitch
	speed := ResolveEffectiveSpeed(effectiveDefaultSpeed, viewerSpeed)
	pitch := ResolveEffectivePitch(effectiveDefaultPitch, viewerPitch)
	if event.Kind != EventKindMessage && config.ClampPitchSemitones(event.PitchOverride) != 0 {
		pitch = config.ClampPitchSemitones(event.PitchOverride)
	}

	// 5. Determine Spoken Display Name (strip leading '@' so TTS never speaks "at")
	spokenName := resolveSpokenName(event, cfg)

	// 6. Check Consecutive Speaker Coalescing
	spKey := SpeakerKey(event)
	coalesced := false
	now := r.now()

	r.mu.Lock()
	if event.Kind == EventKindMessage && speakNames && spokenName != "" && coalesceSec > 0 && spKey != "" {
		if r.lastSpeakerKey == spKey && r.lastSpokenName == spokenName && !r.lastSpeakerAt.IsZero() {
			if now.Sub(r.lastSpeakerAt) <= time.Duration(coalesceSec)*time.Second {
				coalesced = true
			}
		}
	}
	if commitState {
		r.recordSpokenLocked(event, speakNames, spokenName, now)
	}
	r.mu.Unlock()

	// 7. Format Spoken Text
	var text string
	if event.Kind != EventKindMessage {
		text = r.formatEventText(event, spokenName, pCfg)
	} else {
		if speakNames && spokenName != "" && !coalesced {
			text = fmt.Sprintf("%s says: %s", spokenName, event.Text)
		} else {
			text = event.Text
		}
	}

	if speakPlatformName && event.Platform != "" && !coalesced {
		text = fmt.Sprintf("%s, %s", event.Platform, text)
	}

	// 8. Resolve Front-Audience Spatial Seat (opt-in)
	spatialSeat := r.selectSpatialSeat(event, cfg, commitState)

	return ResolvedSpeech{
		Text:        strings.TrimSpace(text),
		VoiceID:     voiceID,
		Speed:       speed,
		Pitch:       pitch,
		SpeakEmotes: speakEmotes,
		Coalesced:   coalesced,
		SpatialSeat: spatialSeat,
		Event:       event,
	}
}

// formatEventText formats notification messages based on platform templates or sensible defaults.
func (r *Router) formatEventText(event *Event, spokenName string, pCfg config.PlatformConfig) string {
	template := ""
	if pCfg.Notifications != nil {
		if n, ok := pCfg.Notifications[string(event.Kind)]; ok && n.Template != "" {
			template = n.Template
		}
	}

	countVal := event.Count
	if countVal <= 0 {
		countVal = 1
	}

	if template == "" {
		switch event.Kind {
		case EventKindSub:
			template = "{user} just subscribed!"
		case EventKindResub:
			template = "{user} resubscribed for {months} months!"
		case EventKindGiftSub:
			if countVal == 1 {
				if strings.TrimSpace(event.Recipient) != "" {
					template = "{user} gifted a subscription to {recipient}!"
				} else {
					template = "{user} gifted a subscription!"
				}
			} else {
				template = "{user} gifted {count} subscriptions!"
			}
		case EventKindGiftRedemption:
			if strings.TrimSpace(event.Recipient) != "" {
				if strings.EqualFold(event.Platform, "twitch") {
					template = "{user} received a gift subscription from {recipient}!"
				} else {
					template = "{user} received a gift membership from {recipient}!"
				}
			} else {
				if strings.EqualFold(event.Platform, "twitch") {
					template = "{user} received a gift subscription!"
				} else {
					template = "{user} received a gift membership!"
				}
			}
		case EventKindSubUpgrade:
			if event.Text != "" {
				template = "{user} upgraded their subscription! {message}"
			} else {
				template = "{user} upgraded their subscription!"
			}
		case EventKindCheer:
			if event.Text != "" {
				template = "{user} cheered {amount} bits! {message}"
			} else {
				template = "{user} cheered {amount} bits!"
			}
		case EventKindBitsBadgeTier:
			if event.Text != "" {
				template = "{user} unlocked the {amount} bits badge! {message}"
			} else {
				template = "{user} unlocked the {amount} bits badge!"
			}
		case EventKindRaid:
			template = "{user} is raiding with {count} viewers!"
		case EventKindOutgoingRaid:
			template = "Raiding {user} with {count} viewers!"
		case EventKindFollow:
			template = "{user} is now following!"
		case EventKindWatchStreak:
			if event.Text != "" {
				template = "{user} is on a {count} stream watch streak! {message}"
			} else {
				template = "{user} is on a {count} stream watch streak!"
			}
		case EventKindRedemption:
			switch {
			case event.RewardTitle != "" && event.Text != "":
				template = "{user} redeemed {reward}: {message}"
			case event.RewardTitle != "":
				template = "{user} redeemed {reward}!"
			case event.Text != "":
				template = "{user} redeemed: {message}"
			default:
				template = "{user} redeemed a reward!"
			}
		case EventKindSuperChat:
			if event.Text != "" {
				template = "{user} sent {amount} {currency}! {message}"
			} else {
				template = "{user} sent {amount} {currency}!"
			}
		case EventKindSuperSticker:
			template = "{user} sent a super sticker!"
		case EventKindGift:
			template = "{user} sent {count} {gift}!"
		case EventKindCharityDonation:
			if event.Text != "" {
				template = "{user} donated {amount} {currency}! {message}"
			} else {
				template = "{user} donated {amount} {currency}!"
			}
		case EventKindAnnouncement:
			if event.Text != "" {
				template = "Announcement from {user}: {message}"
			} else {
				template = "Announcement from {user}!"
			}
		case EventKindShare:
			template = "{user} shared the stream!"
		default:
			if event.Text != "" {
				template = "{user}: {message}"
			} else {
				template = "{user}"
			}
		}
	} else if event.Kind == EventKindGiftSub && countVal == 1 {
		switch template {
		case "{user} gifted {count} subscriptions!":
			if strings.TrimSpace(event.Recipient) != "" {
				template = "{user} gifted a subscription to {recipient}!"
			} else {
				template = "{user} gifted a subscription!"
			}
		case "{user} gifted {count} memberships!":
			template = "{user} gifted a membership!"
		case "{user} gifted {count} Super Fan memberships!":
			template = "{user} gifted a Super Fan membership!"
		}
	}

	rewardName := strings.TrimSpace(event.RewardTitle)
	if rewardName == "" {
		rewardName = "a reward"
	}

	giftName := strings.TrimSpace(event.ItemName)
	if giftName == "" {
		giftName = strings.TrimSpace(event.RewardTitle)
	}
	if giftName == "" {
		giftName = strings.TrimSpace(event.Text)
	}
	if giftName == "" {
		giftName = "gifts"
	}

	recipientName := strings.TrimSpace(event.Recipient)
	if recipientName == "" {
		recipientName = "someone"
	}

	replacer := strings.NewReplacer(
		"{user}", spokenName,
		"{amount}", formatAmount(event.Amount),
		"{bits}", formatAmount(event.Amount),
		"{diamonds}", formatAmount(event.Amount),
		"{currency}", event.Currency,
		"{months}", strconv.Itoa(max(1, event.Months)),
		"{count}", strconv.Itoa(countVal),
		"{streak}", strconv.Itoa(countVal),
		"{viewers}", strconv.Itoa(countVal),
		"{reward}", rewardName,
		"{gift}", giftName,
		"{recipient}", recipientName,
		"{message}", strings.TrimSpace(event.Text),
	)

	out := strings.TrimSpace(replacer.Replace(template))
	out = strings.TrimRight(out, ":- ")
	return strings.TrimSpace(out)
}

func collectReservedChatterVoices(cfg *config.Config, effectiveDefaultVoice string) []string {
	var reserved []string
	if v := strings.TrimSpace(effectiveDefaultVoice); v != "" {
		reserved = append(reserved, v)
	}
	if cfg == nil {
		return reserved
	}
	if v := strings.TrimSpace(cfg.GlobalChatRules.DefaultVoice); v != "" {
		reserved = append(reserved, v)
	}
	for _, viewer := range cfg.Viewers {
		if viewer.Ignored {
			continue
		}
		if v := strings.TrimSpace(viewer.Voice); v != "" {
			reserved = append(reserved, v)
		}
	}
	return reserved
}

func formatAmount(amount float64) string {
	if amount == float64(int64(amount)) {
		return strconv.FormatInt(int64(amount), 10)
	}
	return strconv.FormatFloat(amount, 'f', 2, 64)
}

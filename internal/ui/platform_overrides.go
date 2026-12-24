package ui

import (
	"fmt"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const (
	boolOnSpeakNames       = "On (Speak Names)"
	boolOffSpeakNames      = "Off (Don't Speak Names)"
	boolOnNaturalizeNames  = "On (Naturalize Handles)"
	boolOffNaturalizeNames = "Off (Raw Handles)"
	boolOnSpeakEmotes      = "On (Speak Emotes)"
	boolOffSpeakEmotes     = "Off (Strip Emotes)"
	boolOnDedupeEmotes         = "On (Once per Sentence)"
	boolOffDedupeEmotes        = "Off (Allow Repeats)"
	boolOnStripEmotePrefixes   = "On (Strip Prefixes)"
	boolOffStripEmotePrefixes  = "Off (Keep Full Name)"
	boolOnPlatformPrefix   = "On (Speak Platform)"
	boolOffPlatformPrefix  = "Off (Don't Speak Platform)"
	boolOnAllowBcaster     = "On (Read Broadcaster @)"
	boolOffAllowBcaster    = "Off (Ignore Broadcaster @)"
	boolOnAlertMention     = "On (Play Alert Sound)"
	boolOffAlertMention    = "Off (No Alert Sound)"
	boolOnTranslateChat    = "On (Translate Foreign Chat)"
	boolOffTranslateChat   = "Off (Don't Translate)"
	boolOnHashVoices       = "On (Auto-Assign Voices)"
	boolOffHashVoices      = "Off (Use Default Voice)"
	boolOnSmartGender      = "On (Smart Gender)"
	boolOffSmartGender     = "Off (Any Gender)"
	boolOnStripZalgo       = "On (Strip Zalgo Marks)"
	boolOffStripZalgo      = "Off (Allow Zalgo Marks)"
	boolOnStripASCIIArt    = "On (Strip Braille/ASCII Art)"
	boolOffStripASCIIArt   = "Off (Allow Braille/ASCII Art)"
)

// PlatformOverridesControl manages the per-setting global/override pulldowns for a streaming platform tab.
type PlatformOverridesControl struct {
	PlatformKey   string
	PlatformTitle string
	Card          *SectionCard

	NamesSelect                   *widget.Select
	NaturalizeSelect              *widget.Select
	CoalesceSelect                *widget.Select
	EmotesSelect                  *widget.Select
	DedupeSelect                  *widget.Select
	StripEmotePrefixesSelect      *widget.Select
	DupWordsSelect                *widget.Select
	StripZalgoSelect              *widget.Select
	StripASCIIArtSelect           *widget.Select
	CopypastaSelect               *widget.Select
	PlatformNameSelect            *widget.Select
	TranslateSelect               *widget.Select
	HashVoicesSelect              *widget.Select
	SmartGenderSelect             *widget.Select
	MentionsModeSelect            *widget.Select
	AllowBroadcasterSelect        *widget.Select
	PlayAlertIgnoredMentionSelect *widget.Select
	VoiceSelect                   *widget.Select
	VoiceEditBtn                  *widget.Button

	window       fyne.Window
	session      *app.Session
	updateConfig func(fn func(c *config.Config))
	onStatus     func(msg string)
	syncing      bool
}

// NewPlatformOverridesControl builds the Platform Overrides card with per-setting Global/Override pulldowns.
func NewPlatformOverridesControl(
	w fyne.Window,
	session *app.Session,
	platformKey string,
	platformTitle string,
	updateConfig func(fn func(c *config.Config)),
	onStatus func(msg string),
) *PlatformOverridesControl {
	ctrl := &PlatformOverridesControl{
		PlatformKey:   platformKey,
		PlatformTitle: platformTitle,
		window:        w,
		session:       session,
		updateConfig:  updateConfig,
		onStatus:      onStatus,
	}
	ctrl.build()
	return ctrl
}

func (c *PlatformOverridesControl) currentConfig() *config.Config {
	if c.session != nil {
		return c.session.Config()
	}
	return config.DefaultConfig()
}

func formatBoolGlobalOption(globalVal bool, onLabel, offLabel string) string {
	if globalVal {
		return "Global (" + onLabel + ")"
	}
	return "Global (" + offLabel + ")"
}

func boolOptionsForGlobal(globalVal bool, onLabel, offLabel string) []string {
	return []string{
		formatBoolGlobalOption(globalVal, onLabel, offLabel),
		onLabel,
		offLabel,
	}
}

func selectedBoolOption(mode string, legacyOverride bool, legacyVal bool, globalVal bool, onLabel, offLabel string) string {
	switch config.NormalizeBoolOverrideMode(mode) {
	case config.OverrideModeOn:
		return onLabel
	case config.OverrideModeOff:
		return offLabel
	default:
		if legacyOverride {
			if legacyVal {
				return onLabel
			}
			return offLabel
		}
		return formatBoolGlobalOption(globalVal, onLabel, offLabel)
	}
}

func parseSelectedBoolMode(selected, onLabel string) (string, bool) {
	if strings.HasPrefix(selected, "Global (") {
		return config.OverrideModeGlobal, false
	}
	if selected == onLabel {
		return config.OverrideModeOn, true
	}
	return config.OverrideModeOff, false
}

func (c *PlatformOverridesControl) build() {
	c.NamesSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		mode, bVal := parseSelectedBoolMode(selected, boolOnSpeakNames)
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.SpeakNamesMode = mode
			if mode != config.OverrideModeGlobal {
				p.Overrides.SpeakNames = bVal
			}
			cfg.Platforms[c.PlatformKey] = p
		})
		c.syncCoalesceSubControl()
	})

	c.NaturalizeSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		mode, bVal := parseSelectedBoolMode(selected, boolOnNaturalizeNames)
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.NaturalizeNamesMode = mode
			if mode != config.OverrideModeGlobal {
				p.Overrides.NaturalizeNames = bVal
			}
			cfg.Platforms[c.PlatformKey] = p
		})
	})

	c.CoalesceSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		if strings.HasPrefix(selected, "Global (") {
			c.updateConfig(func(cfg *config.Config) {
				p := cfg.Platforms[c.PlatformKey]
				p.Overrides.CoalesceConsecutiveMode = config.OverrideModeGlobal
				cfg.Platforms[c.PlatformKey] = p
			})
			return
		}
		val := OptionToCoalesceSeconds(selected)
		mode := config.CoalesceSecondsToOverrideMode(val)
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.CoalesceConsecutiveMode = mode
			p.Overrides.CoalesceConsecutiveSeconds = val
			cfg.Platforms[c.PlatformKey] = p
		})
	})

	c.EmotesSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		mode, bVal := parseSelectedBoolMode(selected, boolOnSpeakEmotes)
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.SpeakEmotesMode = mode
			if mode != config.OverrideModeGlobal {
				p.Overrides.SpeakEmotes = bVal
			}
			cfg.Platforms[c.PlatformKey] = p
		})
		c.syncEmoteSubControls()
	})

	c.DedupeSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		mode, bVal := parseSelectedBoolMode(selected, boolOnDedupeEmotes)
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.DeduplicateEmotesMode = mode
			if mode != config.OverrideModeGlobal {
				p.Overrides.DeduplicateEmotes = bVal
			}
			cfg.Platforms[c.PlatformKey] = p
		})
	})

	if c.PlatformKey == "twitch" {
		c.StripEmotePrefixesSelect = widget.NewSelect(nil, func(selected string) {
			if c.syncing {
				return
			}
			mode, bVal := parseSelectedBoolMode(selected, boolOnStripEmotePrefixes)
			c.updateConfig(func(cfg *config.Config) {
				p := cfg.Platforms[c.PlatformKey]
				p.Overrides.StripEmotePrefixesMode = mode
				if mode != config.OverrideModeGlobal {
					p.Overrides.StripEmotePrefixes = bVal
				}
				cfg.Platforms[c.PlatformKey] = p
			})
		})
	}

	c.DupWordsSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		if strings.HasPrefix(selected, "Global (") {
			c.updateConfig(func(cfg *config.Config) {
				p := cfg.Platforms[c.PlatformKey]
				p.Overrides.MaxDuplicateWordsMode = config.OverrideModeGlobal
				cfg.Platforms[c.PlatformKey] = p
			})
			return
		}
		val := OptionToDuplicateWords(selected)
		mode := config.DuplicateWordsToOverrideMode(val)
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.MaxDuplicateWordsMode = mode
			p.Overrides.MaxDuplicateWords = val
			cfg.Platforms[c.PlatformKey] = p
		})
	})

	c.StripZalgoSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		mode, _ := parseSelectedBoolMode(selected, boolOnStripZalgo)
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.StripZalgoMode = mode
			cfg.Platforms[c.PlatformKey] = p
		})
	})

	c.StripASCIIArtSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		mode, _ := parseSelectedBoolMode(selected, boolOnStripASCIIArt)
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.StripASCIIArtMode = mode
			cfg.Platforms[c.PlatformKey] = p
		})
	})

	c.CopypastaSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		if strings.HasPrefix(selected, "Global (") {
			c.updateConfig(func(cfg *config.Config) {
				p := cfg.Platforms[c.PlatformKey]
				p.Overrides.DeduplicateCopypastaMode = config.OverrideModeGlobal
				cfg.Platforms[c.PlatformKey] = p
			})
			return
		}
		val := OptionToCopypastaSeconds(selected)
		mode := config.OverrideModeOff
		if val > 0 {
			mode = strconv.Itoa(val)
		}
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.DeduplicateCopypastaMode = mode
			cfg.Platforms[c.PlatformKey] = p
		})
	})

	c.PlatformNameSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		mode, bVal := parseSelectedBoolMode(selected, boolOnPlatformPrefix)
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.SpeakPlatformNameMode = mode
			if mode != config.OverrideModeGlobal {
				p.Overrides.SpeakPlatformName = bVal
			}
			cfg.Platforms[c.PlatformKey] = p
		})
	})

	c.TranslateSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		mode, _ := parseSelectedBoolMode(selected, boolOnTranslateChat)
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.TranslateMode = mode
			cfg.Platforms[c.PlatformKey] = p
		})
	})

	c.HashVoicesSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		mode, bVal := parseSelectedBoolMode(selected, boolOnHashVoices)
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.HashChatterVoicesMode = mode
			if mode != config.OverrideModeGlobal {
				p.Overrides.HashChatterVoices = bVal
			}
			cfg.Platforms[c.PlatformKey] = p
		})
		c.syncChatterVoiceSubControls()
	})

	c.SmartGenderSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		mode, bVal := parseSelectedBoolMode(selected, boolOnSmartGender)
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.SmartGenderVoicesMode = mode
			if mode != config.OverrideModeGlobal {
				p.Overrides.SmartGenderVoices = bVal
			}
			cfg.Platforms[c.PlatformKey] = p
		})
	})

	c.AllowBroadcasterSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		mode, bVal := parseSelectedBoolMode(selected, boolOnAllowBcaster)
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.AllowBroadcasterMentionsMode = mode
			if mode != config.OverrideModeGlobal {
				p.Overrides.AllowBroadcasterMentions = bVal
			}
			cfg.Platforms[c.PlatformKey] = p
		})
	})

	c.PlayAlertIgnoredMentionSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		mode, bVal := parseSelectedBoolMode(selected, boolOnAlertMention)
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.PlayAlertOnIgnoredMentionMode = mode
			if mode != config.OverrideModeGlobal {
				p.Overrides.PlayAlertOnIgnoredMention = bVal
			}
			cfg.Platforms[c.PlatformKey] = p
		})
	})

	c.MentionsModeSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		var ovMode string
		if strings.HasPrefix(selected, "Global (") {
			ovMode = config.OverrideModeGlobal
		} else {
			ovMode = OptionToIgnoreMentionsMode(selected)
		}
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			p.Overrides.IgnoreMentionsOverride = ovMode
			if ovMode != config.OverrideModeGlobal {
				p.Overrides.IgnoreMentionsMode = ovMode
			}
			cfg.Platforms[c.PlatformKey] = p
		})
		c.syncMentionSubControls()
	})

	c.VoiceSelect = widget.NewSelect(nil, func(selected string) {
		if c.syncing {
			return
		}
		if strings.HasPrefix(selected, "Global (") {
			c.updateConfig(func(cfg *config.Config) {
				p := cfg.Platforms[c.PlatformKey]
				p.Overrides.VoiceOverrideMode = config.OverrideModeGlobal
				cfg.Platforms[c.PlatformKey] = p
			})
			return
		}
		c.updateConfig(func(cfg *config.Config) {
			p := cfg.Platforms[c.PlatformKey]
			wasCustom := config.NormalizeVoiceOverrideMode(p.Overrides.VoiceOverrideMode) == config.OverrideModeCustom
			p.Overrides.VoiceOverrideMode = config.OverrideModeCustom
			if strings.TrimSpace(p.Overrides.DefaultVoice) == "" {
				p.Overrides.DefaultVoice = resolveInitialVoiceID(c.session, cfg.GlobalChatRules.DefaultVoice)
			}
			if p.Overrides.DefaultSpeed <= 0 {
				sp := cfg.GlobalChatRules.DefaultSpeed
				if sp <= 0 {
					sp = 1.0
				}
				p.Overrides.DefaultSpeed = sp
			}
			if !wasCustom && p.Overrides.DefaultPitch == 0 {
				p.Overrides.DefaultPitch = config.ClampPitchSemitones(cfg.GlobalChatRules.DefaultPitch)
			}
			cfg.Platforms[c.PlatformKey] = p
		})
	})

	c.VoiceEditBtn = widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
		cfg := c.currentConfig()
		ov := cfg.Platforms[c.PlatformKey].Overrides
		initVoice := ov.DefaultVoice
		if strings.TrimSpace(initVoice) == "" {
			initVoice = resolveInitialVoiceID(c.session, cfg.GlobalChatRules.DefaultVoice)
		}
		initSpeed := ov.DefaultSpeed
		if initSpeed <= 0 {
			initSpeed = cfg.GlobalChatRules.DefaultSpeed
			if initSpeed <= 0 {
				initSpeed = 1.0
			}
		}
		initPitch := ov.DefaultPitch
		if config.NormalizeVoiceOverrideMode(ov.VoiceOverrideMode) != config.OverrideModeCustom && initPitch == 0 {
			initPitch = cfg.GlobalChatRules.DefaultPitch
		}
		ShowVoiceSpeedPitchDialog(
			c.window,
			c.session,
			"Edit "+c.PlatformTitle+" Default Voice, Speed & Pitch",
			initVoice,
			initSpeed,
			initPitch,
			func(newVoiceID string, newSpeed, newPitch float32) {
				c.updateConfig(func(cfg *config.Config) {
					p := cfg.Platforms[c.PlatformKey]
					p.Overrides.VoiceOverrideMode = config.OverrideModeCustom
					p.Overrides.DefaultVoice = newVoiceID
					p.Overrides.DefaultSpeed = newSpeed
					p.Overrides.DefaultPitch = config.ClampPitchSemitones(newPitch)
					cfg.Platforms[c.PlatformKey] = p
				})
				c.Refresh()
			},
			c.onStatus,
		)
	})

	makeRow := func(label string, control fyne.CanvasObject) *fyne.Container {
		lbl := widget.NewLabel(label)
		return container.NewBorder(nil, nil, container.NewGridWrap(fyne.NewSize(260, 36), lbl), nil, control)
	}

	voiceControl := container.NewBorder(nil, nil, nil, c.VoiceEditBtn, c.VoiceSelect)

	c.Refresh()

	cardRows := []fyne.CanvasObject{
		makeRow("Speak Chatter Names:", c.NamesSelect),
		makeRow("Naturalize Usernames:", c.NaturalizeSelect),
		makeRow("Coalesce Consecutive Speaker:", c.CoalesceSelect),
		makeRow("Speak Emotes & Emojis:", c.EmotesSelect),
		makeRow("Deduplicate Emotes & Emojis:", c.DedupeSelect),
	}
	if c.StripEmotePrefixesSelect != nil {
		cardRows = append(cardRows, makeRow("Strip Twitch Emote Prefixes:", c.StripEmotePrefixesSelect))
	}
	cardRows = append(cardRows,
		makeRow("Max Consecutive Duplicate Words:", c.DupWordsSelect),
		makeRow("Strip Zalgo Combining Marks:", c.StripZalgoSelect),
		makeRow("Strip Braille & ASCII Art:", c.StripASCIIArtSelect),
		makeRow("Suppress Copypasta Waves:", c.CopypastaSelect),
		makeRow("Speak Platform Name Prefix:", c.PlatformNameSelect),
		makeRow("Translate Foreign Chat:", c.TranslateSelect),
		widget.NewSeparator(),
		makeRow("Auto-Assign Chatter Voices:", c.HashVoicesSelect),
		makeRow("Smart Gender Detection:", c.SmartGenderSelect),
		widget.NewSeparator(),
		makeRow("@ Mentions & Replies:", c.MentionsModeSelect),
		makeRow("Allow Broadcaster @ Mentions:", c.AllowBroadcasterSelect),
		makeRow("Alert Sound on Ignored Mention:", c.PlayAlertIgnoredMentionSelect),
		widget.NewSeparator(),
		makeRow(c.PlatformTitle+" Default Voice & Speed:", voiceControl),
	)
	cardContent := container.NewVBox(cardRows...)

	c.Card = NewSectionCard(
		"Chat Rules & Voice Overrides",
		"Choose Global to inherit global settings or set an explicit override for "+c.PlatformTitle,
		cardContent,
	)
}

func (c *PlatformOverridesControl) syncChatterVoiceSubControls() {
	if c.SmartGenderSelect == nil {
		return
	}
	cfg := c.currentConfig()
	effHash, _ := cfg.EffectiveChatterVoiceRules(c.PlatformKey)
	if effHash {
		c.SmartGenderSelect.Enable()
	} else {
		c.SmartGenderSelect.Disable()
	}
}

func (c *PlatformOverridesControl) syncCoalesceSubControl() {
	if c.CoalesceSelect == nil {
		return
	}
	cfg := c.currentConfig()
	speakNames, _, _, _, _, _, _ := cfg.EffectiveChatRules(c.PlatformKey)
	if speakNames {
		c.CoalesceSelect.Enable()
	} else {
		c.CoalesceSelect.Disable()
	}
}

func (c *PlatformOverridesControl) syncEmoteSubControls() {
	cfg := c.currentConfig()
	_, speakEmotes, _, _, _, _, _ := cfg.EffectiveChatRules(c.PlatformKey)
	if c.DedupeSelect != nil {
		if speakEmotes {
			c.DedupeSelect.Enable()
		} else {
			c.DedupeSelect.Disable()
		}
	}
	if c.StripEmotePrefixesSelect != nil {
		if speakEmotes {
			c.StripEmotePrefixesSelect.Enable()
		} else {
			c.StripEmotePrefixesSelect.Disable()
		}
	}
}

func (c *PlatformOverridesControl) syncMentionSubControls() {
	cfg := c.currentConfig()
	effMode, _, _ := cfg.EffectiveMentionRules(c.PlatformKey)
	if effMode != config.IgnoreMentionsOff {
		c.AllowBroadcasterSelect.Enable()
		c.PlayAlertIgnoredMentionSelect.Enable()
	} else {
		c.AllowBroadcasterSelect.Disable()
		c.PlayAlertIgnoredMentionSelect.Disable()
	}
}

// Refresh synchronizes all pulldown options and selected states with the current global and platform config.
func (c *PlatformOverridesControl) Refresh() {
	cfg := c.currentConfig()
	g := cfg.GlobalChatRules
	p, ok := cfg.Platforms[c.PlatformKey]
	if !ok {
		p = config.DefaultConfig().Platforms[c.PlatformKey]
	}
	ov := p.Overrides

	c.syncing = true
	defer func() { c.syncing = false }()

	// 1. Speak Names
	c.NamesSelect.Options = boolOptionsForGlobal(g.SpeakNames, boolOnSpeakNames, boolOffSpeakNames)
	c.NamesSelect.SetSelected(selectedBoolOption(ov.SpeakNamesMode, ov.OverrideRules, ov.SpeakNames, g.SpeakNames, boolOnSpeakNames, boolOffSpeakNames))
	c.NamesSelect.Refresh()

	// 1a. Naturalize Usernames
	c.NaturalizeSelect.Options = boolOptionsForGlobal(g.NaturalizeNames, boolOnNaturalizeNames, boolOffNaturalizeNames)
	c.NaturalizeSelect.SetSelected(selectedBoolOption(ov.NaturalizeNamesMode, ov.OverrideRules, ov.NaturalizeNames, g.NaturalizeNames, boolOnNaturalizeNames, boolOffNaturalizeNames))
	c.NaturalizeSelect.Refresh()

	// 1b. Coalesce Consecutive Speaker
	globalCoalesceOpt := fmt.Sprintf("Global (%s)", CoalesceSecondsToOption(g.CoalesceConsecutiveSeconds))
	coalesceOpts := make([]string, 0, 1+len(CoalesceSpeakerOptions))
	coalesceOpts = append(coalesceOpts, globalCoalesceOpt)
	coalesceOpts = append(coalesceOpts, CoalesceSpeakerOptions...)
	c.CoalesceSelect.Options = coalesceOpts

	coalMode := config.NormalizeCoalesceOverrideMode(ov.CoalesceConsecutiveMode)
	switch coalMode {
	case config.OverrideModeOff:
		c.CoalesceSelect.SetSelected("Off (Always Speak Name)")
	case config.OverrideModeGlobal:
		if ov.OverrideRules && ov.CoalesceConsecutiveSeconds != 0 {
			c.CoalesceSelect.SetSelected(CoalesceSecondsToOption(ov.CoalesceConsecutiveSeconds))
		} else {
			c.CoalesceSelect.SetSelected(globalCoalesceOpt)
		}
	default:
		c.CoalesceSelect.SetSelected(CoalesceSecondsToOption(OptionToCoalesceSeconds(coalMode)))
	}
	c.CoalesceSelect.Refresh()
	c.syncCoalesceSubControl()

	// 2. Speak Emotes
	c.EmotesSelect.Options = boolOptionsForGlobal(g.SpeakEmotes, boolOnSpeakEmotes, boolOffSpeakEmotes)
	c.EmotesSelect.SetSelected(selectedBoolOption(ov.SpeakEmotesMode, ov.OverrideRules, ov.SpeakEmotes, g.SpeakEmotes, boolOnSpeakEmotes, boolOffSpeakEmotes))
	c.EmotesSelect.Refresh()

	// 3. Deduplicate Emotes
	c.DedupeSelect.Options = boolOptionsForGlobal(g.DeduplicateEmotes, boolOnDedupeEmotes, boolOffDedupeEmotes)
	c.DedupeSelect.SetSelected(selectedBoolOption(ov.DeduplicateEmotesMode, ov.OverrideRules, ov.DeduplicateEmotes, g.DeduplicateEmotes, boolOnDedupeEmotes, boolOffDedupeEmotes))
	c.DedupeSelect.Refresh()

	// 3b. Strip Twitch Emote Prefixes
	if c.StripEmotePrefixesSelect != nil {
		c.StripEmotePrefixesSelect.Options = boolOptionsForGlobal(g.StripEmotePrefixes, boolOnStripEmotePrefixes, boolOffStripEmotePrefixes)
		c.StripEmotePrefixesSelect.SetSelected(selectedBoolOption(ov.StripEmotePrefixesMode, false, false, g.StripEmotePrefixes, boolOnStripEmotePrefixes, boolOffStripEmotePrefixes))
		c.StripEmotePrefixesSelect.Refresh()
	}
	c.syncEmoteSubControls()

	// 4. Max Consecutive Duplicate Words
	globalDupOpt := fmt.Sprintf("Global (%s)", DuplicateWordsToOption(g.MaxDuplicateWords))
	dupOpts := make([]string, 0, 1+len(DuplicateWordsOptions))
	dupOpts = append(dupOpts, globalDupOpt)
	dupOpts = append(dupOpts, DuplicateWordsOptions...)
	c.DupWordsSelect.Options = dupOpts

	dupMode := config.NormalizeDuplicateWordsOverrideMode(ov.MaxDuplicateWordsMode)
	switch dupMode {
	case config.OverrideModeOff:
		c.DupWordsSelect.SetSelected("Off (Unlimited)")
	case config.OverrideModeGlobal:
		if ov.OverrideRules {
			c.DupWordsSelect.SetSelected(DuplicateWordsToOption(ov.MaxDuplicateWords))
		} else {
			c.DupWordsSelect.SetSelected(globalDupOpt)
		}
	default:
		c.DupWordsSelect.SetSelected(DuplicateWordsToOption(OptionToDuplicateWords(dupMode)))
	}
	c.DupWordsSelect.Refresh()

	// 4a. Strip Zalgo Combining Marks
	c.StripZalgoSelect.Options = boolOptionsForGlobal(g.StripZalgo, boolOnStripZalgo, boolOffStripZalgo)
	c.StripZalgoSelect.SetSelected(selectedBoolOption(ov.StripZalgoMode, false, false, g.StripZalgo, boolOnStripZalgo, boolOffStripZalgo))
	c.StripZalgoSelect.Refresh()

	// 4b. Strip Braille & ASCII Art
	c.StripASCIIArtSelect.Options = boolOptionsForGlobal(g.StripASCIIArt, boolOnStripASCIIArt, boolOffStripASCIIArt)
	c.StripASCIIArtSelect.SetSelected(selectedBoolOption(ov.StripASCIIArtMode, false, false, g.StripASCIIArt, boolOnStripASCIIArt, boolOffStripASCIIArt))
	c.StripASCIIArtSelect.Refresh()

	// 4c. Suppress Copypasta Waves
	globalCopypastaOpt := fmt.Sprintf("Global (%s)", CopypastaSecondsToOption(g.DeduplicateCopypastaWindowSeconds))
	copypastaOpts := make([]string, 0, 1+len(CopypastaWindowOptions))
	copypastaOpts = append(copypastaOpts, globalCopypastaOpt)
	copypastaOpts = append(copypastaOpts, CopypastaWindowOptions...)
	c.CopypastaSelect.Options = copypastaOpts

	cpMode := config.NormalizeCoalesceOverrideMode(ov.DeduplicateCopypastaMode)
	switch cpMode {
	case config.OverrideModeOff:
		c.CopypastaSelect.SetSelected("Off (Allow All)")
	case config.OverrideModeGlobal:
		c.CopypastaSelect.SetSelected(globalCopypastaOpt)
	default:
		c.CopypastaSelect.SetSelected(CopypastaSecondsToOption(OptionToCopypastaSeconds(cpMode)))
	}
	c.CopypastaSelect.Refresh()

	// 5. Speak Platform Name Prefix
	c.PlatformNameSelect.Options = boolOptionsForGlobal(g.SpeakPlatformName, boolOnPlatformPrefix, boolOffPlatformPrefix)
	c.PlatformNameSelect.SetSelected(selectedBoolOption(ov.SpeakPlatformNameMode, ov.OverrideRules, ov.SpeakPlatformName, g.SpeakPlatformName, boolOnPlatformPrefix, boolOffPlatformPrefix))
	c.PlatformNameSelect.Refresh()

	// 5b. Translate Foreign Chat
	c.TranslateSelect.Options = boolOptionsForGlobal(cfg.Translation.Enabled, boolOnTranslateChat, boolOffTranslateChat)
	c.TranslateSelect.SetSelected(selectedBoolOption(ov.TranslateMode, false, false, cfg.Translation.Enabled, boolOnTranslateChat, boolOffTranslateChat))
	c.TranslateSelect.Refresh()

	// 5c. Auto-Assign Chatter Voices & Smart Gender Detection
	c.HashVoicesSelect.Options = boolOptionsForGlobal(g.HashChatterVoices, boolOnHashVoices, boolOffHashVoices)
	c.HashVoicesSelect.SetSelected(selectedBoolOption(ov.HashChatterVoicesMode, ov.OverrideRules, ov.HashChatterVoices, g.HashChatterVoices, boolOnHashVoices, boolOffHashVoices))
	c.HashVoicesSelect.Refresh()

	c.SmartGenderSelect.Options = boolOptionsForGlobal(g.SmartGenderVoices, boolOnSmartGender, boolOffSmartGender)
	c.SmartGenderSelect.SetSelected(selectedBoolOption(ov.SmartGenderVoicesMode, ov.OverrideRules, ov.SmartGenderVoices, g.SmartGenderVoices, boolOnSmartGender, boolOffSmartGender))
	c.SmartGenderSelect.Refresh()
	c.syncChatterVoiceSubControls()

	// 6. @ Mentions & Replies
	globalMentionsOpt := fmt.Sprintf("Global (%s)", IgnoreMentionsModeToOption(g.IgnoreMentionsMode))
	mentionOpts := make([]string, 0, 1+len(IgnoreMentionsOptions))
	mentionOpts = append(mentionOpts, globalMentionsOpt)
	mentionOpts = append(mentionOpts, IgnoreMentionsOptions...)
	c.MentionsModeSelect.Options = mentionOpts

	mMode := config.NormalizeIgnoreMentionsOverrideMode(ov.IgnoreMentionsOverride)
	switch mMode {
	case config.IgnoreMentionsOff, config.IgnoreMentionsRepliesAndLeading, config.IgnoreMentionsAll:
		c.MentionsModeSelect.SetSelected(IgnoreMentionsModeToOption(mMode))
	default:
		if ov.OverrideRules {
			c.MentionsModeSelect.SetSelected(IgnoreMentionsModeToOption(ov.IgnoreMentionsMode))
		} else {
			c.MentionsModeSelect.SetSelected(globalMentionsOpt)
		}
	}
	c.MentionsModeSelect.Refresh()

	// 7. Allow Broadcaster Mentions
	c.AllowBroadcasterSelect.Options = boolOptionsForGlobal(g.AllowBroadcasterMentions, boolOnAllowBcaster, boolOffAllowBcaster)
	c.AllowBroadcasterSelect.SetSelected(selectedBoolOption(ov.AllowBroadcasterMentionsMode, ov.OverrideRules, ov.AllowBroadcasterMentions, g.AllowBroadcasterMentions, boolOnAllowBcaster, boolOffAllowBcaster))
	c.AllowBroadcasterSelect.Refresh()

	// 8. Play Alert Sound on Ignored Mention
	c.PlayAlertIgnoredMentionSelect.Options = boolOptionsForGlobal(g.PlayAlertOnIgnoredMention, boolOnAlertMention, boolOffAlertMention)
	c.PlayAlertIgnoredMentionSelect.SetSelected(selectedBoolOption(ov.PlayAlertOnIgnoredMentionMode, ov.OverrideRules, ov.PlayAlertOnIgnoredMention, g.PlayAlertOnIgnoredMention, boolOnAlertMention, boolOffAlertMention))
	c.PlayAlertIgnoredMentionSelect.Refresh()

	c.syncMentionSubControls()

	// 9. Default Voice, Speed & Pitch
	globalVoice := resolveInitialVoiceID(c.session, g.DefaultVoice)
	globalSpeed := g.DefaultSpeed
	if globalSpeed <= 0 {
		globalSpeed = 1.0
	}
	globalPitch := config.ClampPitchSemitones(g.DefaultPitch)
	globalVoiceOpt := fmt.Sprintf("Global (%s)", FormatVoiceSpeedPitchSummary(globalVoice, globalSpeed, globalPitch))

	customVoice := strings.TrimSpace(ov.DefaultVoice)
	if customVoice == "" {
		customVoice = globalVoice
	} else {
		customVoice = resolveInitialVoiceID(c.session, customVoice)
	}
	customSpeed := ov.DefaultSpeed
	if customSpeed <= 0 {
		customSpeed = globalSpeed
	}
	customPitch := config.ClampPitchSemitones(ov.DefaultPitch)
	if config.NormalizeVoiceOverrideMode(ov.VoiceOverrideMode) != config.OverrideModeCustom && customPitch == 0 {
		customPitch = globalPitch
	}
	customVoiceOpt := fmt.Sprintf("Custom (%s)", FormatVoiceSpeedPitchSummary(customVoice, customSpeed, customPitch))

	c.VoiceSelect.Options = []string{globalVoiceOpt, customVoiceOpt}
	if config.NormalizeVoiceOverrideMode(ov.VoiceOverrideMode) == config.OverrideModeCustom || (ov.OverrideRules && strings.TrimSpace(ov.DefaultVoice) != "") {
		c.VoiceSelect.SetSelected(customVoiceOpt)
	} else {
		c.VoiceSelect.SetSelected(globalVoiceOpt)
	}
	c.VoiceSelect.Refresh()
}

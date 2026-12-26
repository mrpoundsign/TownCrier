package ui

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/bots"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

var (
	settingsSyncAutoBlendsEngine = true
	DuplicateWordsOptions        = []string{"Off (Unlimited)", "1", "2 (Default)", "3"}
)

func DuplicateWordsToOption(val int) string {
	switch val {
	case -1:
		return "Off (Unlimited)"
	case 1:
		return "1"
	case 2, 0:
		return "2 (Default)"
	case 3:
		return "3"
	default:
		if val < 0 {
			return "Off (Unlimited)"
		}
		return strconv.Itoa(val)
	}
}

func OptionToDuplicateWords(opt string) int {
	switch opt {
	case "Off (Unlimited)":
		return -1
	case "1":
		return 1
	case "2 (Default)":
		return 2
	case "3":
		return 3
	default:
		var n int
		if _, err := fmt.Sscanf(opt, "%d", &n); err == nil && n >= 0 {
			return n
		}
		return 2
	}
}

var CoalesceSpeakerOptions = []string{
	"Off (Always Speak Name)",
	"10 seconds",
	"15 seconds",
	"20 seconds (Default)",
	"30 seconds",
	"60 seconds",
}

func CoalesceSecondsToOption(val int) string {
	switch val {
	case -1:
		return "Off (Always Speak Name)"
	case 10:
		return "10 seconds"
	case 15:
		return "15 seconds"
	case 20, 0:
		return "20 seconds (Default)"
	case 30:
		return "30 seconds"
	case 60:
		return "60 seconds"
	default:
		if val < 0 {
			return "Off (Always Speak Name)"
		}
		return fmt.Sprintf("%d seconds", val)
	}
}

func OptionToCoalesceSeconds(opt string) int {
	switch opt {
	case "Off (Always Speak Name)", "off", "-1":
		return -1
	case "10 seconds", "10":
		return 10
	case "15 seconds", "15":
		return 15
	case "20 seconds (Default)", "20":
		return 20
	case "30 seconds", "30":
		return 30
	case "60 seconds", "60":
		return 60
	default:
		var n int
		if _, err := fmt.Sscanf(opt, "%d", &n); err == nil && n > 0 {
			return n
		}
		return config.DefaultCoalesceConsecutiveSeconds
	}
}

var CopypastaWindowOptions = []string{
	"Off (Allow All)",
	"15 seconds",
	"30 seconds (Default)",
	"60 seconds",
}

func CopypastaSecondsToOption(val int) string {
	switch val {
	case -1:
		return "Off (Allow All)"
	case 15:
		return "15 seconds"
	case 30, 0:
		return "30 seconds (Default)"
	case 60:
		return "60 seconds"
	default:
		if val < 0 {
			return "Off (Allow All)"
		}
		return fmt.Sprintf("%d seconds", val)
	}
}

func OptionToCopypastaSeconds(opt string) int {
	switch opt {
	case "Off (Allow All)", "off", "-1":
		return -1
	case "15 seconds", "15":
		return 15
	case "30 seconds (Default)", "30":
		return 30
	case "60 seconds", "60":
		return 60
	default:
		var n int
		if _, err := fmt.Sscanf(opt, "%d", &n); err == nil && n > 0 {
			return n
		}
		return config.DefaultCopypastaWindowSeconds
	}
}

const (
	IgnoreMentionsOptionOff               = "Read All Mentions & Replies"
	IgnoreMentionsOptionRepliesAndLeading = "Ignore Replies & Starting @ Mentions"
	IgnoreMentionsOptionAll               = "Ignore All @ Mentions & Replies"
)

func formatAutoBlendSummary(enabledModels, disabledVoices []string, hashEnabled bool, count int) string {
	if !tts.HasBlendCapableModel(enabledModels) {
		return "Unavailable (enable Kokoro or Supertonic)"
	}
	cnt := config.NormalizeAutoBlendCount(count)
	if cnt <= 0 {
		return "0 (Off)"
	}
	actual, ramMB, diskMB := tts.EstimateAutoBlendFootprint(enabledModels, disabledVoices, cnt)
	if actual <= 0 {
		return "0 (no blendable pairs available)"
	}
	suffix := ""
	if !hashEnabled {
		suffix = " [inactive]"
	}
	return fmt.Sprintf("%d voices (~%.1f MB RAM, ~%.1f MB disk)%s", actual, ramMB, diskMB, suffix)
}

func (v *SettingsView) syncAutoBlendUIState(cfg *config.Config) {
	if cfg == nil {
		return
	}
	models := cfg.TTS.EffectiveEnabledModels()
	hasBlendable := tts.HasBlendCapableModel(models)
	if v.rulesAutoBlendValueLabel != nil {
		v.rulesAutoBlendValueLabel.SetText(formatAutoBlendSummary(
			models,
			cfg.GlobalChatRules.DisabledChatterVoices,
			cfg.GlobalChatRules.HashChatterVoices,
			cfg.GlobalChatRules.AutoBlendCount,
		))
	}
	if v.rulesAutoBlendSlider != nil {
		if cfg.GlobalChatRules.HashChatterVoices && hasBlendable {
			v.rulesAutoBlendSlider.Enable()
		} else {
			v.rulesAutoBlendSlider.Disable()
		}
	}
	if v.rulesViewAutoBlendsBtn != nil {
		if cfg.GlobalChatRules.HashChatterVoices && hasBlendable && config.NormalizeAutoBlendCount(cfg.GlobalChatRules.AutoBlendCount) > 0 {
			v.rulesViewAutoBlendsBtn.Enable()
		} else {
			v.rulesViewAutoBlendsBtn.Disable()
		}
	}
}

func (v *SettingsView) syncAutoBlendsAsync() {
	cfg := v.currentConfig()
	autoBlends := tts.EffectiveAutoBlends(
		cfg.TTS.EffectiveEnabledModels(),
		cfg.GlobalChatRules.DisabledChatterVoices,
		cfg.GlobalChatRules.HashChatterVoices,
		cfg.GlobalChatRules.AutoBlendCount,
	)
	tts.SetAutoVoiceBlends(autoBlends)

	if v.session == nil {
		v.setStatus("Updated pre-compiled blended voice pool.")
		return
	}
	eng := v.session.Engine()
	me, ok := eng.(*tts.MultiEngine)
	if !ok || me == nil {
		v.setStatus("Updated pre-compiled blended voice pool.")
		return
	}
	if !settingsSyncAutoBlendsEngine {
		return
	}

	v.setStatus("Compiling pre-compiled blended voice pool...")
	v.ensureTasks().RunLatest("sync_auto_blends", func(context.Context) UIEvent {
		syncErr := me.SyncAutoBlends(autoBlends)
		return uiPostEvent{fn: func() {
			if v.closed.Load() {
				return
			}
			if syncErr != nil {
				v.setStatus(fmt.Sprintf("Warning: Auto-blend pool saved, but engine reload failed: %v", syncErr))
				return
			}
			if len(autoBlends) == 0 {
				v.setStatus("Disabled pre-compiled blended voice pool.")
			} else {
				v.setStatus(fmt.Sprintf("Ready: %d pre-compiled blended voices active.", len(autoBlends)))
			}
		}}
	})
}

var IgnoreMentionsOptions = []string{
	IgnoreMentionsOptionOff,
	IgnoreMentionsOptionRepliesAndLeading,
	IgnoreMentionsOptionAll,
}

func IgnoreMentionsModeToOption(mode string) string {
	switch config.NormalizeIgnoreMentionsMode(mode) {
	case config.IgnoreMentionsRepliesAndLeading:
		return IgnoreMentionsOptionRepliesAndLeading
	case config.IgnoreMentionsAll:
		return IgnoreMentionsOptionAll
	default:
		return IgnoreMentionsOptionOff
	}
}

func OptionToIgnoreMentionsMode(opt string) string {
	switch opt {
	case IgnoreMentionsOptionRepliesAndLeading:
		return config.IgnoreMentionsRepliesAndLeading
	case IgnoreMentionsOptionAll:
		return config.IgnoreMentionsAll
	default:
		return config.IgnoreMentionsOff
	}
}

const (
	UnknownGenderOptionBalanced        = "Balanced 50/50 (Feminine & Masculine)"
	UnknownGenderOptionPreferFeminine  = "Prefer Feminine Voices"
	UnknownGenderOptionPreferMasculine = "Prefer Masculine Voices"
	UnknownGenderOptionPreferNeutral   = "Prefer Neutral / Blended Voices"
	UnknownGenderOptionDefaultVoice    = "Use Global Default Voice"
)

var UnknownGenderPolicyOptions = []string{
	UnknownGenderOptionBalanced,
	UnknownGenderOptionPreferFeminine,
	UnknownGenderOptionPreferMasculine,
	UnknownGenderOptionPreferNeutral,
	UnknownGenderOptionDefaultVoice,
}

func UnknownGenderPolicyToOption(policy string) string {
	switch config.NormalizeUnknownGenderPolicy(policy) {
	case config.UnknownGenderPreferFeminine:
		return UnknownGenderOptionPreferFeminine
	case config.UnknownGenderPreferMasculine:
		return UnknownGenderOptionPreferMasculine
	case config.UnknownGenderPreferNeutral:
		return UnknownGenderOptionPreferNeutral
	case config.UnknownGenderDefaultVoice:
		return UnknownGenderOptionDefaultVoice
	default:
		return UnknownGenderOptionBalanced
	}
}

func OptionToUnknownGenderPolicy(opt string) string {
	switch opt {
	case UnknownGenderOptionPreferFeminine:
		return config.UnknownGenderPreferFeminine
	case UnknownGenderOptionPreferMasculine:
		return config.UnknownGenderPreferMasculine
	case UnknownGenderOptionPreferNeutral:
		return config.UnknownGenderPreferNeutral
	case UnknownGenderOptionDefaultVoice:
		return config.UnknownGenderDefaultVoice
	default:
		return config.UnknownGenderBalanced
	}
}

func wrapCompactSelect(sel *widget.Select, width float32) fyne.CanvasObject {
	return container.NewBorder(nil, nil, container.New(&fixedWidthLayout{width: width}, sel), nil, nil)
}

func (v *SettingsView) buildRulesCards() (*SectionCard, *SectionCard) {
	coalesceSelect := widget.NewSelect(CoalesceSpeakerOptions, func(s string) {
		val := OptionToCoalesceSeconds(s)
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.CoalesceConsecutiveSeconds = val
		})
		v.refreshPlatformOverrides()
	})
	coalesceSelect.SetSelected(CoalesceSecondsToOption(v.cfg.GlobalChatRules.CoalesceConsecutiveSeconds))
	if !v.cfg.GlobalChatRules.SpeakNames {
		coalesceSelect.Disable()
	}
	v.rulesCoalesceSelect = coalesceSelect
	coalesceRow := NewFormRow(250, "Coalesce Same-Speaker Delay:", wrapCompactSelect(coalesceSelect, 290))

	checkNames := widget.NewCheck("Speak Chatter Names (e.g. 'User says...')", func(b bool) {
		if b {
			coalesceSelect.Enable()
		} else {
			coalesceSelect.Disable()
		}
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.SpeakNames = b
		})
		v.refreshPlatformOverrides()
	})
	checkNames.SetChecked(v.cfg.GlobalChatRules.SpeakNames)
	v.rulesNamesCheck = checkNames

	checkNaturalize := widget.NewCheck("Naturalize Usernames (CamelCase / snake_case)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.NaturalizeNames = b
		})
		v.refreshPlatformOverrides()
	})
	checkNaturalize.SetChecked(v.cfg.GlobalChatRules.NaturalizeNames)
	v.rulesNaturalizeCheck = checkNaturalize

	dedupeLabel := func(speakOn bool) string {
		if speakOn {
			return "Deduplicate Emotes per Sentence"
		}
		return "Deduplicate Emotes per Sentence (requires Speak Emotes)"
	}
	checkDedupe := widget.NewCheck(dedupeLabel(v.cfg.GlobalChatRules.SpeakEmotes), func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.DeduplicateEmotes = b
		})
		v.refreshPlatformOverrides()
	})
	checkDedupe.SetChecked(v.cfg.GlobalChatRules.DeduplicateEmotes)
	if !v.cfg.GlobalChatRules.SpeakEmotes {
		checkDedupe.Disable()
	}
	v.rulesDedupeCheck = checkDedupe

	stripPrefixLabel := func(speakOn bool) string {
		if speakOn {
			return "Strip Twitch Emote Prefixes"
		}
		return "Strip Twitch Emote Prefixes (requires Speak Emotes)"
	}
	checkStripEmotePrefixes := widget.NewCheck(stripPrefixLabel(v.cfg.GlobalChatRules.SpeakEmotes), func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.StripEmotePrefixes = b
		})
		v.refreshPlatformOverrides()
	})
	checkStripEmotePrefixes.SetChecked(v.cfg.GlobalChatRules.StripEmotePrefixes)
	if !v.cfg.GlobalChatRules.SpeakEmotes {
		checkStripEmotePrefixes.Disable()
	}
	v.rulesStripEmotePrefixesCheck = checkStripEmotePrefixes

	checkEmotes := widget.NewCheck("Speak Emotes & Emojis", func(b bool) {
		checkDedupe.SetText(dedupeLabel(b))
		checkStripEmotePrefixes.SetText(stripPrefixLabel(b))
		if b {
			checkDedupe.Enable()
			checkStripEmotePrefixes.Enable()
		} else {
			checkDedupe.Disable()
			checkStripEmotePrefixes.Disable()
		}
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.SpeakEmotes = b
		})
		v.refreshPlatformOverrides()
	})
	checkEmotes.SetChecked(v.cfg.GlobalChatRules.SpeakEmotes)
	v.rulesEmotesCheck = checkEmotes

	dupWordsSelect := widget.NewSelect(DuplicateWordsOptions, func(s string) {
		val := OptionToDuplicateWords(s)
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.MaxDuplicateWords = val
		})
		v.refreshPlatformOverrides()
	})
	dupWordsSelect.SetSelected(DuplicateWordsToOption(v.cfg.GlobalChatRules.MaxDuplicateWords))
	v.rulesDupWordsSelect = dupWordsSelect
	dupWordsRow := NewFormRow(250, "Max Consecutive Duplicate Words:", wrapCompactSelect(dupWordsSelect, 290))

	checkStripZalgo := widget.NewCheck("Strip Zalgo Combining Marks", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.StripZalgo = b
		})
		v.refreshPlatformOverrides()
	})
	checkStripZalgo.SetChecked(v.cfg.GlobalChatRules.StripZalgo)
	v.rulesStripZalgoCheck = checkStripZalgo

	checkStripASCIIArt := widget.NewCheck("Strip Braille & ASCII Symbol Art", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.StripASCIIArt = b
		})
		v.refreshPlatformOverrides()
	})
	checkStripASCIIArt.SetChecked(v.cfg.GlobalChatRules.StripASCIIArt)
	v.rulesStripASCIIArtCheck = checkStripASCIIArt

	copypastaSelect := widget.NewSelect(CopypastaWindowOptions, func(s string) {
		val := OptionToCopypastaSeconds(s)
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.DeduplicateCopypastaWindowSeconds = val
		})
		v.refreshPlatformOverrides()
	})
	copypastaSelect.SetSelected(CopypastaSecondsToOption(v.cfg.GlobalChatRules.DeduplicateCopypastaWindowSeconds))
	v.rulesCopypastaSelect = copypastaSelect
	copypastaRow := NewFormRow(250, "Suppress Copypasta Waves:", wrapCompactSelect(copypastaSelect, 290))

	checkPlatform := widget.NewCheck("Speak Platform Name Prefix (e.g. '[Twitch]')", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.SpeakPlatformName = b
		})
		v.refreshPlatformOverrides()
	})
	checkPlatform.SetChecked(v.cfg.GlobalChatRules.SpeakPlatformName)
	v.rulesPlatformCheck = checkPlatform

	allowBroadcasterCheck := widget.NewCheck("Allow @ mentions to broadcaster", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.AllowBroadcasterMentions = b
		})
		v.refreshPlatformOverrides()
	})
	allowBroadcasterCheck.SetChecked(v.cfg.GlobalChatRules.AllowBroadcasterMentions)
	v.rulesAllowBroadcasterCheck = allowBroadcasterCheck

	v.initIgnoredMentionAlertControl()

	syncMentionChecksState := func(mode string) {
		if config.NormalizeIgnoreMentionsMode(mode) != config.IgnoreMentionsOff {
			allowBroadcasterCheck.Enable()
			if v.rulesPlayAlertIgnoredMentionCheck != nil {
				v.rulesPlayAlertIgnoredMentionCheck.Enable()
			}
		} else {
			allowBroadcasterCheck.Disable()
			if v.rulesPlayAlertIgnoredMentionCheck != nil {
				v.rulesPlayAlertIgnoredMentionCheck.Disable()
			}
		}
	}
	syncMentionChecksState(v.cfg.GlobalChatRules.IgnoreMentionsMode)

	mentionsModeSelect := widget.NewSelect(IgnoreMentionsOptions, func(s string) {
		mode := OptionToIgnoreMentionsMode(s)
		syncMentionChecksState(mode)
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.IgnoreMentionsMode = mode
		})
		v.refreshPlatformOverrides()
	})
	mentionsModeSelect.SetSelected(IgnoreMentionsModeToOption(v.cfg.GlobalChatRules.IgnoreMentionsMode))
	v.rulesMentionsModeSelect = mentionsModeSelect
	mentionsModeRow := NewFormRow(250, "@ Mentions & Replies:", wrapCompactSelect(mentionsModeSelect, 290))

	unknownGenderSelect := widget.NewSelect(UnknownGenderPolicyOptions, func(s string) {
		pol := OptionToUnknownGenderPolicy(s)
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.UnknownGenderPolicy = pol
		})
	})
	unknownGenderSelect.SetSelected(UnknownGenderPolicyToOption(v.cfg.GlobalChatRules.UnknownGenderPolicy))
	v.rulesUnknownGenderSelect = unknownGenderSelect
	unknownGenderRow := NewFormRow(234, "Unknown Gender Voice Pool:", wrapSelectMinWidth(unknownGenderSelect, UnknownGenderPolicyOptions...))

	permittedVoicesLabel := widget.NewLabel(FormatPermittedVoicesSummary(v.cfg.TTS.EffectiveEnabledModels(), v.cfg.GlobalChatRules.DisabledChatterVoices))
	v.rulesPermittedVoicesLabel = permittedVoicesLabel

	permittedVoicesBtn := widget.NewButtonWithIcon("Select Voices...", theme.ListIcon(), func() {
		cfg := v.currentConfig()
		ShowPermittedVoicesDialog(
			v.window,
			v.session,
			cfg.TTS.EffectiveEnabledModels(),
			cfg.GlobalChatRules.DisabledChatterVoices,
			func(disabledVoices []string) {
				v.updateConfig(func(c *config.Config) {
					c.GlobalChatRules.DisabledChatterVoices = slices.Clone(disabledVoices)
				})
				cfgNow := v.currentConfig()
				permittedVoicesLabel.SetText(FormatPermittedVoicesSummary(cfgNow.TTS.EffectiveEnabledModels(), cfgNow.GlobalChatRules.DisabledChatterVoices))
				v.syncAutoBlendUIState(cfgNow)
				if cfgNow.GlobalChatRules.HashChatterVoices && cfgNow.GlobalChatRules.AutoBlendCount > 0 {
					v.syncAutoBlendsAsync()
				} else {
					v.setStatus("Permitted auto-assign voices updated.")
				}
			},
			v.setStatus,
		)
	})
	v.rulesPermittedVoicesBtn = permittedVoicesBtn

	permittedVoicesRow := NewFormRow(234, "Permitted Auto-Assign Voices:", container.NewBorder(nil, nil, nil, permittedVoicesBtn, permittedVoicesLabel))

	avoidReservedCheck := widget.NewCheck("Avoid assigning default & saved viewer voices to newcomers (when others are free)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.AvoidReservedChatterVoices = b
		})
	})
	avoidReservedCheck.SetChecked(v.cfg.GlobalChatRules.AvoidReservedChatterVoices)
	v.rulesAvoidReservedCheck = avoidReservedCheck

	autoBlendValueLabel := widget.NewLabel(formatAutoBlendSummary(
		v.cfg.TTS.EffectiveEnabledModels(),
		v.cfg.GlobalChatRules.DisabledChatterVoices,
		v.cfg.GlobalChatRules.HashChatterVoices,
		v.cfg.GlobalChatRules.AutoBlendCount,
	))
	autoBlendValueLabel.Truncation = fyne.TextTruncateEllipsis
	v.rulesAutoBlendValueLabel = autoBlendValueLabel

	viewAutoBlendsBtn := widget.NewButtonWithIcon("View Blends...", theme.VisibilityIcon(), func() {
		cur := v.currentConfig()
		ShowAutoBlendsDialog(
			v.window,
			v.session,
			cur.TTS.EffectiveEnabledModels(),
			cur.GlobalChatRules.DisabledChatterVoices,
			cur.GlobalChatRules.AutoBlendCount,
			v.setStatus,
		)
	})
	v.rulesViewAutoBlendsBtn = viewAutoBlendsBtn

	autoBlendSlider := widget.NewSlider(0, float64(config.MaxAutoBlendCount))
	autoBlendSlider.Step = float64(config.AutoBlendStep)
	autoBlendSlider.SetValue(float64(config.NormalizeAutoBlendCount(v.cfg.GlobalChatRules.AutoBlendCount)))
	autoBlendSlider.OnChanged = func(val float64) {
		if v.initializing {
			return
		}
		cnt := config.NormalizeAutoBlendCount(int(math.Round(val)))
		cur := v.currentConfig()
		autoBlendValueLabel.SetText(formatAutoBlendSummary(
			cur.TTS.EffectiveEnabledModels(),
			cur.GlobalChatRules.DisabledChatterVoices,
			cur.GlobalChatRules.HashChatterVoices,
			cnt,
		))
		if cur.GlobalChatRules.HashChatterVoices && tts.HasBlendCapableModel(cur.TTS.EffectiveEnabledModels()) && cnt > 0 {
			viewAutoBlendsBtn.Enable()
		} else {
			viewAutoBlendsBtn.Disable()
		}
	}
	autoBlendSlider.OnChangeEnded = func(val float64) {
		if v.initializing {
			return
		}
		cnt := config.NormalizeAutoBlendCount(int(math.Round(val)))
		prev := v.readConfig().GlobalChatRules.AutoBlendCount
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.AutoBlendCount = cnt
		})
		cur := v.currentConfig()
		v.syncAutoBlendUIState(cur)
		if cnt != prev && cur.GlobalChatRules.HashChatterVoices {
			v.syncAutoBlendsAsync()
		}
	}
	v.rulesAutoBlendSlider = autoBlendSlider
	autoBlendTrailing := container.NewHBox(
		container.New(&minWidthLayout{minWidth: 230}, autoBlendValueLabel),
		viewAutoBlendsBtn,
	)
	autoBlendRow := NewFormRow(234, "Pre-Compiled Blended Pool:", container.NewBorder(nil, nil, nil, autoBlendTrailing, autoBlendSlider))

	smartGenderCheck := widget.NewCheck("Smart Gender Detection (Chat Pronouns + Username Analysis)", func(b bool) {
		if v.cfg.GlobalChatRules.HashChatterVoices && b {
			unknownGenderSelect.Enable()
		} else {
			unknownGenderSelect.Disable()
		}
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.SmartGenderVoices = b
		})
		v.refreshPlatformOverrides()
	})
	smartGenderCheck.SetChecked(v.cfg.GlobalChatRules.SmartGenderVoices)
	v.rulesSmartGenderCheck = smartGenderCheck

	hashVoicesCheck := widget.NewCheck("Assign Unique Voices to Chatters Automatically (Collision-Aware Hash — Never Pollutes Viewers List)", func(b bool) {
		if v.initializing {
			return
		}
		if b {
			smartGenderCheck.Enable()
			permittedVoicesBtn.Enable()
			avoidReservedCheck.Enable()
			if smartGenderCheck.Checked {
				unknownGenderSelect.Enable()
			} else {
				unknownGenderSelect.Disable()
			}
		} else {
			smartGenderCheck.Disable()
			unknownGenderSelect.Disable()
			permittedVoicesBtn.Disable()
			avoidReservedCheck.Disable()
		}
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.HashChatterVoices = b
		})
		cur := v.currentConfig()
		v.syncAutoBlendUIState(cur)
		if cur.GlobalChatRules.AutoBlendCount > 0 {
			v.syncAutoBlendsAsync()
		}
		v.refreshPlatformOverrides()
	})
	hashVoicesCheck.SetChecked(v.cfg.GlobalChatRules.HashChatterVoices)
	v.rulesHashVoicesCheck = hashVoicesCheck

	if !v.cfg.GlobalChatRules.HashChatterVoices {
		smartGenderCheck.Disable()
		unknownGenderSelect.Disable()
		permittedVoicesBtn.Disable()
		avoidReservedCheck.Disable()
	} else if !v.cfg.GlobalChatRules.SmartGenderVoices {
		unknownGenderSelect.Disable()
	}
	v.syncAutoBlendUIState(v.cfg)

	speakerGroup := NewSubgroupBox(container.NewVBox(
		checkNames,
		coalesceRow,
		container.NewGridWithColumns(2, checkNaturalize, checkPlatform),
	))
	emotesSpamGroup := NewSubgroupBox(container.NewVBox(
		checkEmotes,
		indentLeft(22, container.NewGridWithColumns(2, checkDedupe, checkStripEmotePrefixes)),
		container.NewGridWithColumns(2, checkStripZalgo, checkStripASCIIArt),
		dupWordsRow,
		copypastaRow,
	))
	autoVoiceGroup := NewSubgroupBox(container.NewVBox(
		hashVoicesCheck,
		indentLeft(22, container.NewVBox(
			smartGenderCheck,
			unknownGenderRow,
			permittedVoicesRow,
			avoidReservedCheck,
			autoBlendRow,
		)),
	))
	mentionHintLbl := widget.NewLabel("Reads all @ mentions and replies normally. Choose an ignore mode above to reveal broadcaster exception and chime controls.")
	mentionHintLbl.Wrapping = fyne.TextWrapWord

	v.rulesMentionSoundSummaryLbl = widget.NewLabel("Off")
	v.rulesMentionSoundSummaryLbl.Truncation = fyne.TextTruncateEllipsis
	editMentionSoundBtn := widget.NewButton("Edit in Sounds & Alerts →", func() {
		v.openAudioDevicesTab(2)
	})
	editMentionSoundBtn.Importance = widget.LowImportance
	mentionSoundRow := NewFormRow(156, "Ignored-Mention Sound:", container.NewBorder(nil, nil, nil, editMentionSoundBtn, container.NewThemeOverride(v.rulesMentionSoundSummaryLbl, sharedMutedTextTheme)))

	mentionSubBox := indentLeft(250, container.NewVBox(
		allowBroadcasterCheck,
		mentionSoundRow,
	))
	mentionHintWrap := indentLeft(250, container.NewThemeOverride(mentionHintLbl, sharedMutedTextTheme))
	v.rulesMentionSubBox = mentionSubBox
	v.rulesMentionHintWrap = mentionHintWrap

	syncMentionVisibility := func(mode string) {
		if config.NormalizeIgnoreMentionsMode(mode) != config.IgnoreMentionsOff {
			allowBroadcasterCheck.Enable()
			if v.rulesPlayAlertIgnoredMentionCheck != nil {
				v.rulesPlayAlertIgnoredMentionCheck.Enable()
			}
			mentionSubBox.Show()
			mentionHintWrap.Hide()
		} else {
			allowBroadcasterCheck.Disable()
			if v.rulesPlayAlertIgnoredMentionCheck != nil {
				v.rulesPlayAlertIgnoredMentionCheck.Disable()
			}
			mentionSubBox.Hide()
			mentionHintWrap.Show()
		}
		v.refreshAudioSourceStrips()
	}
	syncMentionVisibility(v.cfg.GlobalChatRules.IgnoreMentionsMode)
	mentionsModeSelect.OnChanged = func(s string) {
		mode := OptionToIgnoreMentionsMode(s)
		syncMentionVisibility(mode)
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.IgnoreMentionsMode = mode
		})
		v.refreshPlatformOverrides()
	}

	mentionsGroup := NewSubgroupBox(container.NewVBox(
		mentionsModeRow,
		mentionSubBox,
		mentionHintWrap,
	))

	rulesContent := container.NewVBox(
		NewCalloutBanner("Platform tabs (Twitch, YouTube, TikTok, Kick) inherit these Global Chat Rules by default and can override any setting per service.", badgeSky),
		NewSubsectionHeader("Speaker & Username Formatting"),
		speakerGroup,
		NewSubsectionHeader("Emotes, Symbols & Spam Protection"),
		emotesSpamGroup,
		NewSubsectionHeader("@ Mentions & Replies"),
		mentionsGroup,
	)

	autoVoicesContent := container.NewVBox(
		autoVoiceGroup,
		NewCalloutBanner("Deterministic hash assignment picks consistent voices per viewer without adding clutter to your manual Viewers list.", badgeSky),
	)

	rulesCard := NewSectionCard("Chat Rules (Global Defaults)", "Speaker formatting, spam protection, and mention behavior across all connected platforms", rulesContent)
	autoVoicesCard := NewSectionCard("Auto-Assigned Chatter Voices", "Deterministic voice pool assignment for returning viewers without manual overrides", autoVoicesContent)
	return rulesCard, autoVoicesCard
}

func (v *SettingsView) buildSafetyCard() *SectionCard {
	curHotkey := v.cfg.Safety.PanicHotkey
	if curHotkey == "" {
		curHotkey = "Ctrl+Shift+M"
	}
	parsedSpec, parseErr := ParseHotkey(curHotkey)
	if parseErr != nil {
		parsedSpec, _ = ParseHotkey("Ctrl+Shift+M")
	}

	hotkeyDisplay := widget.NewLabelWithStyle(
		fmt.Sprintf("System-Wide Panic Hotkey: %s (plus Esc when TownCrier window is focused)", parsedSpec.String()),
		fyne.TextAlignLeading,
		fyne.TextStyle{Bold: true},
	)
	hotkeyDisplay.Wrapping = fyne.TextWrapWord

	var syncingHotkeyUI bool

	ctrlCheck := widget.NewCheck("Ctrl", nil)
	shiftCheck := widget.NewCheck("Shift", nil)
	altCheck := widget.NewCheck("Alt", nil)
	keySelect := widget.NewSelect(SupportedHotkeyKeys, nil)

	v.hotkeyCtrlCheck = ctrlCheck
	v.hotkeyShiftCheck = shiftCheck
	v.hotkeyAltCheck = altCheck
	v.hotkeyKeySelect = keySelect

	syncWidgetsFromSpec := func(spec HotkeySpec) {
		syncingHotkeyUI = true
		ctrlCheck.SetChecked(spec.Ctrl)
		shiftCheck.SetChecked(spec.Shift)
		altCheck.SetChecked(spec.Alt)
		keySelect.SetSelected(spec.Key)
		hotkeyDisplay.SetText(fmt.Sprintf("System-Wide Panic Hotkey: %s (plus Esc when TownCrier window is focused)", spec.String()))
		syncingHotkeyUI = false
	}

	applyNewHotkey := func(candidate string) {
		spec, err := ParseHotkey(candidate)
		if err != nil {
			v.setStatus("Warning: Invalid hotkey: " + err.Error())
			return
		}
		canonical := spec.String()
		v.updateConfig(func(c *config.Config) {
			c.Safety.PanicHotkey = canonical
		})
		syncWidgetsFromSpec(spec)
		if v.onHotkeyChanged != nil {
			if regErr := v.onHotkeyChanged(canonical); regErr != nil {
				v.setStatus(fmt.Sprintf("Warning: Hotkey saved (%s), but OS registration failed: %v", canonical, regErr))
				return
			}
		}
		v.setStatus("Global Panic Mute hotkey set to " + canonical)
	}

	onComboChanged := func() {
		if v.initializing || syncingHotkeyUI {
			return
		}
		tempSpec := HotkeySpec{
			Ctrl:  ctrlCheck.Checked,
			Shift: shiftCheck.Checked,
			Alt:   altCheck.Checked,
			Key:   keySelect.Selected,
		}
		applyNewHotkey(tempSpec.String())
	}

	syncWidgetsFromSpec(parsedSpec)

	ctrlCheck.OnChanged = func(bool) { onComboChanged() }
	shiftCheck.OnChanged = func(bool) { onComboChanged() }
	altCheck.OnChanged = func(bool) { onComboChanged() }
	keySelect.OnChanged = func(string) { onComboChanged() }

	recordBtn := widget.NewButtonWithIcon("Record Keypress...", theme.MediaRecordIcon(), func() {
		v.showRecordHotkeyDialog(parsedSpec, func(recorded string) {
			applyNewHotkey(recorded)
		})
	})
	v.hotkeyRecordBtn = recordBtn

	resetHotkeyBtn := widget.NewButtonWithIcon("Reset Default", theme.ViewRefreshIcon(), func() {
		applyNewHotkey("Ctrl+Shift+M")
	})
	v.hotkeyResetBtn = resetHotkeyBtn

	hotkeyControlsRow := container.NewHBox(
		widget.NewLabel("Modifiers:"),
		ctrlCheck,
		shiftCheck,
		altCheck,
		widget.NewLabel("Key:"),
		keySelect,
		recordBtn,
		resetHotkeyBtn,
	)

	// --- System-Wide TTS Mode Toggle Hotkey ---
	curModeHotkey := v.cfg.Safety.ModeToggleHotkey
	if curModeHotkey == "" {
		curModeHotkey = config.DefaultModeToggleHotkey
	}
	parsedModeSpec, parseModeErr := ParseHotkey(curModeHotkey)
	if parseModeErr != nil {
		parsedModeSpec, _ = ParseHotkey(config.DefaultModeToggleHotkey)
	}

	modeHotkeyDisplay := widget.NewLabelWithStyle(
		fmt.Sprintf("System-Wide TTS Mode Toggle Hotkey: %s (cycles Always On → Auto-AFK → Always Off)", parsedModeSpec.String()),
		fyne.TextAlignLeading,
		fyne.TextStyle{Bold: true},
	)
	modeHotkeyDisplay.Wrapping = fyne.TextWrapWord

	var syncingModeHotkeyUI bool

	modeCtrlCheck := widget.NewCheck("Ctrl", nil)
	modeShiftCheck := widget.NewCheck("Shift", nil)
	modeAltCheck := widget.NewCheck("Alt", nil)
	modeKeySelect := widget.NewSelect(SupportedHotkeyKeys, nil)

	v.modeHotkeyCtrlCheck = modeCtrlCheck
	v.modeHotkeyShiftCheck = modeShiftCheck
	v.modeHotkeyAltCheck = modeAltCheck
	v.modeHotkeyKeySelect = modeKeySelect

	syncModeWidgetsFromSpec := func(spec HotkeySpec) {
		syncingModeHotkeyUI = true
		modeCtrlCheck.SetChecked(spec.Ctrl)
		modeShiftCheck.SetChecked(spec.Shift)
		modeAltCheck.SetChecked(spec.Alt)
		modeKeySelect.SetSelected(spec.Key)
		modeHotkeyDisplay.SetText(fmt.Sprintf("System-Wide TTS Mode Toggle Hotkey: %s (cycles Always On → Auto-AFK → Always Off)", spec.String()))
		syncingModeHotkeyUI = false
	}

	applyNewModeHotkey := func(candidate string) {
		spec, err := ParseHotkey(candidate)
		if err != nil {
			v.setStatus("Warning: Invalid mode toggle hotkey: " + err.Error())
			return
		}
		canonical := spec.String()
		v.updateConfig(func(c *config.Config) {
			c.Safety.ModeToggleHotkey = canonical
		})
		syncModeWidgetsFromSpec(spec)
		if v.onModeToggleHotkeyChanged != nil {
			if regErr := v.onModeToggleHotkeyChanged(canonical); regErr != nil {
				v.setStatus(fmt.Sprintf("Warning: Mode hotkey saved (%s), but OS registration failed: %v", canonical, regErr))
				return
			}
		}
		v.setStatus("Global TTS Mode Toggle hotkey set to " + canonical)
	}

	onModeComboChanged := func() {
		if v.initializing || syncingModeHotkeyUI {
			return
		}
		tempSpec := HotkeySpec{
			Ctrl:  modeCtrlCheck.Checked,
			Shift: modeShiftCheck.Checked,
			Alt:   modeAltCheck.Checked,
			Key:   modeKeySelect.Selected,
		}
		applyNewModeHotkey(tempSpec.String())
	}

	syncModeWidgetsFromSpec(parsedModeSpec)

	modeCtrlCheck.OnChanged = func(bool) { onModeComboChanged() }
	modeShiftCheck.OnChanged = func(bool) { onModeComboChanged() }
	modeAltCheck.OnChanged = func(bool) { onModeComboChanged() }
	modeKeySelect.OnChanged = func(string) { onModeComboChanged() }

	modeRecordBtn := widget.NewButtonWithIcon("Record Keypress...", theme.MediaRecordIcon(), func() {
		v.showRecordHotkeyDialog(parsedModeSpec, func(recorded string) {
			applyNewModeHotkey(recorded)
		})
	})
	v.modeHotkeyRecordBtn = modeRecordBtn

	modeResetHotkeyBtn := widget.NewButtonWithIcon("Reset Default", theme.ViewRefreshIcon(), func() {
		applyNewModeHotkey(config.DefaultModeToggleHotkey)
	})
	v.modeHotkeyResetBtn = modeResetHotkeyBtn

	modeHotkeyControlsRow := container.NewHBox(
		widget.NewLabel("Modifiers:"),
		modeCtrlCheck,
		modeShiftCheck,
		modeAltCheck,
		widget.NewLabel("Key:"),
		modeKeySelect,
		modeRecordBtn,
		modeResetHotkeyBtn,
	)

	wordEmptyLbl := widget.NewLabelWithStyle("No words currently blocked.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	wordListContainer := container.NewVBox()
	wordDelBtnMap := make(map[string]*widget.Button)
	var refreshWords func()
	wordKeyed := NewKeyedContainer[string, string](
		wordListContainer,
		func(_ string, word string) fyne.CanvasObject {
			w := word
			delBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				v.updateConfig(func(c *config.Config) {
					var filtered []string
					for _, item := range c.Safety.BlockedWords {
						if item != w {
							filtered = append(filtered, item)
						}
					}
					c.Safety.BlockedWords = filtered
				})
				refreshWords()
				v.setStatus(fmt.Sprintf("Removed %q from blocklist.", w))
			})
			delBtn.Importance = widget.LowImportance
			wordDelBtnMap[w] = delBtn
			return container.NewBorder(nil, nil, widget.NewLabel("• "+w), delBtn)
		},
		func(_ fyne.CanvasObject, _ string, word string) {
			if delBtn := wordDelBtnMap[word]; delBtn != nil {
				if v.ttsEnabled {
					delBtn.Enable()
				} else {
					delBtn.Disable()
				}
			}
		},
	)

	refreshWords = func() {
		words := v.readConfig().Safety.BlockedWords
		if len(words) == 0 {
			wordEmptyLbl.Show()
		} else {
			wordEmptyLbl.Hide()
		}
		items := make([]KeyedItem[string, string], 0, len(words))
		for i, w := range words {
			items = append(items, KeyedItem[string, string]{Key: fmt.Sprintf("%d:%s", i, w), Data: w})
		}
		wordKeyed.Reconcile(items)
		v.wordDeleteBtns = v.wordDeleteBtns[:0]
		for _, w := range words {
			if btn := wordDelBtnMap[w]; btn != nil {
				if v.ttsEnabled {
					btn.Enable()
				} else {
					btn.Disable()
				}
				v.wordDeleteBtns = append(v.wordDeleteBtns, btn)
			}
		}
	}

	refreshWords()
	v.refreshWords = refreshWords

	newWordEntry := NewScrollPassEntry()
	newWordEntry.SetPlaceHolder("Enter word or pattern to block (e.g. slurs, bad words)")
	v.newWordEntry = newWordEntry

	addBtn := widget.NewButtonWithIcon("Block Word", theme.ContentAddIcon(), func() {
		text := strings.TrimSpace(newWordEntry.Text)
		if text == "" {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Safety.BlockedWords = append(c.Safety.BlockedWords, text)
		})
		newWordEntry.SetText("")
		refreshWords()
		v.setStatus(fmt.Sprintf("Added %q to blocklist.", text))
	})
	v.addWordBtn = addBtn

	addRow := container.NewBorder(nil, nil, nil, addBtn, newWordEntry)

	defaultBadWordsCheck := widget.NewCheck("Block Default Bad Words (built-in stream-safe profanity & slur list)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.Safety.BlockDefaultBadWords = b
		})
	})
	defaultBadWordsCheck.SetChecked(v.cfg.Safety.BlockDefaultBadWords)
	v.defaultBadWordsCheck = defaultBadWordsCheck

	cardContent := container.NewVBox(
		hotkeyDisplay,
		hotkeyControlsRow,
		widget.NewSeparator(),
		modeHotkeyDisplay,
		modeHotkeyControlsRow,
		widget.NewSeparator(),
		defaultBadWordsCheck,
		widget.NewLabel("Custom Blocked Words (masked with '***' before TTS):"),
		wordEmptyLbl,
		wordListContainer,
		addRow,
	)

	return NewSectionCard("Streamer Safety & Blocklist", "System-wide emergency hotkey and profanity filters", cardContent)
}

func (v *SettingsView) showRecordHotkeyDialog(initial HotkeySpec, onSave func(hotkey string)) {
	recCtrl := widget.NewCheck("Ctrl", nil)
	recCtrl.SetChecked(initial.Ctrl)
	recShift := widget.NewCheck("Shift", nil)
	recShift.SetChecked(initial.Shift)
	recAlt := widget.NewCheck("Alt", nil)
	recAlt.SetChecked(initial.Alt)

	capturedKey := initial.Key
	promptLabel := widget.NewLabelWithStyle(
		fmt.Sprintf("Press any key (A-Z, 0-9, F1-F12, Space...) — Current key: [%s]", capturedKey),
		fyne.TextAlignCenter,
		fyne.TextStyle{Bold: true},
	)

	if v.window == nil || v.window.Canvas() == nil {
		return
	}
	prevTypedKey := v.window.Canvas().OnTypedKey()
	restoreHook := func() {
		v.window.Canvas().SetOnTypedKey(prevTypedKey)
	}

	v.window.Canvas().SetOnTypedKey(func(ke *fyne.KeyEvent) {
		if canonical, ok := CanonicalKeyFromFyne(ke.Name); ok {
			capturedKey = canonical
			// If a single character key was pressed with no modifiers checked, default to Ctrl+Shift
			if len(capturedKey) == 1 && !recCtrl.Checked && !recShift.Checked && !recAlt.Checked {
				recCtrl.SetChecked(true)
				recShift.SetChecked(true)
			}
			promptLabel.SetText(fmt.Sprintf("Captured Key: [%s]", capturedKey))
		}
	})

	modRow := container.NewHBox(widget.NewLabel("Modifiers:"), recCtrl, recShift, recAlt)
	content := container.NewVBox(
		modRow,
		promptLabel,
	)

	dialog.ShowCustomConfirm("Record Panic Hotkey", "Save Hotkey", "Cancel", content, func(confirmed bool) {
		restoreHook()
		if !confirmed {
			return
		}
		spec := HotkeySpec{
			Ctrl:  recCtrl.Checked,
			Shift: recShift.Checked,
			Alt:   recAlt.Checked,
			Key:   capturedKey,
		}
		onSave(spec.String())
	}, v.window)
}

func (v *SettingsView) buildBotsCard() *SectionCard {
	knownBotsCheck := widget.NewCheck("Ignore Known Stream Bots (Nightbot, StreamElements, Fossabot, etc.)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.Bots.IgnoreKnownBots = b
		})
	})
	knownBotsCheck.SetChecked(v.cfg.Bots.IgnoreKnownBots)
	v.knownBotsCheck = knownBotsCheck

	ignoreBroadcasterCheck := widget.NewCheck("Ignore Broadcaster / Streamer Self-Chat (skip reading your own chat messages aloud)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.Bots.IgnoreBroadcaster = b
		})
	})
	ignoreBroadcasterCheck.SetChecked(v.cfg.Bots.IgnoreBroadcaster)
	v.ignoreBroadcasterCheck = ignoreBroadcasterCheck

	botListVersionText := func() string {
		if v.session != nil && v.session.Bots() != nil {
			return fmt.Sprintf("List v%d", v.session.Bots().Version())
		}
		return ""
	}
	botVersionLabel := widget.NewLabel(botListVersionText())

	autoUpdateBotsCheck := widget.NewCheck("Auto-update bot list from GitHub", func(b bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Bots.AutoUpdate = b
		})
		if b && v.session != nil {
			sess := v.session
			v.ensureTasks().RunLatest("check_known_bots", func(ctx context.Context) UIEvent {
				updated, ver, err := sess.CheckKnownBotsUpdate(ctx)
				return uiPostEvent{fn: func() {
					if v.closed.Load() {
						return
					}
					botVersionLabel.SetText(botListVersionText())
					if err != nil {
						v.setStatus("Failed to check bot list updates.")
					} else if updated {
						v.setStatus(fmt.Sprintf("Updated known bots list to v%d.", ver))
					}
				}}
			})
		}
	})
	autoUpdateBotsCheck.SetChecked(v.cfg.Bots.AutoUpdate)
	v.autoUpdateBotsCheck = autoUpdateBotsCheck

	checkBotsNowBtn := widget.NewButtonWithIcon("Check Now", theme.ViewRefreshIcon(), func() {
		if v.session == nil {
			return
		}
		sess := v.session
		v.setStatus("Checking GitHub for known bots list updates...")
		v.ensureTasks().RunLatest("check_known_bots", func(ctx context.Context) UIEvent {
			updated, ver, err := sess.CheckKnownBotsUpdate(ctx)
			return uiPostEvent{fn: func() {
				if v.closed.Load() {
					return
				}
				botVersionLabel.SetText(botListVersionText())
				switch {
				case err != nil:
					v.setStatus(fmt.Sprintf("Bot list update check failed: %v", err))
				case updated:
					v.setStatus(fmt.Sprintf("Updated known bots list to v%d.", ver))
				default:
					v.setStatus(fmt.Sprintf("Known bots list is up to date (v%d).", ver))
				}
			}}
		})
	})
	autoUpdateRow := container.NewBorder(nil, nil, nil, container.NewHBox(botVersionLabel, checkBotsNowBtn), autoUpdateBotsCheck)

	botEmptyLbl := widget.NewLabelWithStyle("No custom bot accounts added.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	botListContainer := container.NewVBox()
	var refreshBots func()
	botKeyed := NewKeyedContainer[string, string](
		botListContainer,
		func(_ string, botEntry string) fyne.CanvasObject {
			entry := botEntry
			plat, bName := bots.ParseCustomBotEntry(entry)
			display := bName
			if plat == "all" {
				display = bName + " (All Platforms)"
			} else {
				display = fmt.Sprintf("[%s] %s", plat, bName)
			}
			delBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				v.updateConfig(func(c *config.Config) {
					filtered := make([]string, 0, len(c.Bots.CustomBots))
					removed := false
					for _, item := range c.Bots.CustomBots {
						if !removed && item == entry {
							removed = true
							continue
						}
						filtered = append(filtered, item)
					}
					c.Bots.CustomBots = filtered
				})
				refreshBots()
				v.setStatus(fmt.Sprintf("Removed %q from custom bots.", display))
			})
			return container.NewBorder(nil, nil, nil, delBtn, widget.NewLabel(display))
		},
		nil,
	)
	refreshBots = func() {
		customBots := v.readConfig().Bots.CustomBots
		if len(customBots) == 0 {
			botEmptyLbl.Show()
		} else {
			botEmptyLbl.Hide()
		}
		items := make([]KeyedItem[string, string], 0, len(customBots))
		for i, botEntry := range customBots {
			items = append(items, KeyedItem[string, string]{Key: fmt.Sprintf("%d:%s", i, botEntry), Data: botEntry})
		}
		botKeyed.Reconcile(items)
	}
	refreshBots()
	v.refreshBots = refreshBots

	botPlatformSelect := widget.NewSelect([]string{"All Platforms", "Twitch", "YouTube", "Kick", "TikTok"}, nil)
	botPlatformSelect.SetSelected("All Platforms")

	newBotEntry := NewScrollPassEntry()
	newBotEntry.SetPlaceHolder("Enter custom bot username (e.g. mychannelbot)...")
	addBotBtn := widget.NewButtonWithIcon("Add Bot", theme.ContentAddIcon(), func() {
		plat := botPlatformSelect.Selected
		entry := bots.FormatCustomBotEntry(plat, newBotEntry.Text)
		if entry == "" {
			return
		}
		v.updateConfig(func(c *config.Config) {
			if !slices.Contains(c.Bots.CustomBots, entry) {
				c.Bots.CustomBots = append(c.Bots.CustomBots, entry)
			}
		})
		newBotEntry.SetText("")
		refreshBots()
		v.setStatus(fmt.Sprintf("Added %q to custom bots.", entry))
	})

	addRow := container.NewBorder(nil, nil, botPlatformSelect, addBotBtn, newBotEntry)

	cardContent := container.NewVBox(
		knownBotsCheck,
		autoUpdateRow,
		ignoreBroadcasterCheck,
		widget.NewSeparator(),
		widget.NewLabel("Custom Bot Usernames (ignored by TTS and hidden when 'Hide Bots' is active):"),
		botEmptyLbl,
		botListContainer,
		addRow,
	)

	return NewSectionCard("Bot Filters", "Filter out automated stream bots and optionally skip your own broadcaster chat messages", cardContent)
}


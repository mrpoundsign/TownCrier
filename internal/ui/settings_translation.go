package ui

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
)

// TranslationProviderOptions lists the selectable translation backends in the UI.
var TranslationProviderOptions = []string{
	"MyMemory Translated API (Free — Zero Setup, 5k–50k chars/day)",
	"Google Cloud Translation API v2 (Official API Key — 500k chars/mo Free)",
	"DeepL API Free / Pro (Official API Key — 500k chars/mo Free)",
	"LibreTranslate (Local / Self-Hosted)",
	"Local LLM (Ollama / OpenAI API)",
}

// FormatTranslationProviderOption converts a canonical provider identifier into its UI display label.
func FormatTranslationProviderOption(provider string) string {
	switch config.NormalizeTranslationProvider(provider) {
	case config.TranslationProviderGoogle:
		return "Google Cloud Translation API v2 (Official API Key — 500k chars/mo Free)"
	case config.TranslationProviderDeepL:
		return "DeepL API Free / Pro (Official API Key — 500k chars/mo Free)"
	case config.TranslationProviderLibreTranslate:
		return "LibreTranslate (Local / Self-Hosted)"
	case config.TranslationProviderOllama:
		return "Local LLM (Ollama / OpenAI API)"
	case config.TranslationProviderRemote:
		return "Remote Processing (LAN / Cloud)"
	default:
		return "MyMemory Translated API (Free — Zero Setup, 5k–50k chars/day)"
	}
}

// ParseTranslationProviderOption converts a UI display label back into its canonical provider identifier.
func ParseTranslationProviderOption(option string) string {
	switch option {
	case "Google Cloud Translation API v2 (Official API Key — 500k chars/mo Free)":
		return config.TranslationProviderGoogle
	case "DeepL API Free / Pro (Official API Key — 500k chars/mo Free)":
		return config.TranslationProviderDeepL
	case "LibreTranslate (Local / Self-Hosted)":
		return config.TranslationProviderLibreTranslate
	case "Local LLM (Ollama / OpenAI API)":
		return config.TranslationProviderOllama
	default:
		return config.TranslationProviderMyMemory
	}
}

// TranslationConfidenceOptions lists the selectable language detection sensitivity presets.
var TranslationConfidenceOptions = []string{
	"Strict (0.80 — High certainty only)",
	"Balanced (0.65 — Recommended)",
	"Aggressive (0.45 — Translate short phrases)",
}

// FormatTranslationConfidenceOption converts a numeric confidence threshold into its UI preset label.
func FormatTranslationConfidenceOption(val float64) string {
	norm := config.NormalizeTranslationMinConfidence(val)
	switch {
	case norm >= 0.75:
		return "Strict (0.80 — High certainty only)"
	case norm <= 0.55:
		return "Aggressive (0.45 — Translate short phrases)"
	default:
		return "Balanced (0.65 — Recommended)"
	}
}

// ParseTranslationConfidenceOption converts a UI preset label into its numeric confidence threshold.
func ParseTranslationConfidenceOption(option string) float64 {
	switch option {
	case "Strict (0.80 — High certainty only)":
		return 0.80
	case "Aggressive (0.45 — Translate short phrases)":
		return 0.45
	default:
		return 0.65
	}
}

// TranslationTargetLangOptions returns the selectable target language labels (`Name (code)`).
func TranslationTargetLangOptions() []string {
	opts := make([]string, 0, len(translate.TargetLanguages))
	for _, lang := range translate.TargetLanguages {
		opts = append(opts, fmt.Sprintf("%s (%s)", lang.Name, lang.Code))
	}
	return opts
}

// FormatTranslationTargetLangOption formats a canonical ISO-639-1 code into its UI dropdown label.
func FormatTranslationTargetLangOption(code string) string {
	norm := config.NormalizeTranslationTargetLang(code)
	for _, lang := range translate.TargetLanguages {
		if lang.Code == norm {
			return fmt.Sprintf("%s (%s)", lang.Name, lang.Code)
		}
	}
	return "English (en)"
}

// ParseTranslationTargetLangOption extracts the canonical ISO-639-1 code from a UI dropdown label.
func ParseTranslationTargetLangOption(option string) string {
	if openIdx := strings.LastIndex(option, "("); openIdx >= 0 {
		if closeIdx := strings.LastIndex(option, ")"); closeIdx > openIdx+1 {
			return config.NormalizeTranslationTargetLang(option[openIdx+1 : closeIdx])
		}
	}
	return config.NormalizeTranslationTargetLang(option)
}

const (
	TranslationRoutingOptionPriority   = "Priority Fallback (Top-to-Bottom — Default)"
	TranslationRoutingOptionRoundRobin = "Round-Robin Load Balancing"
)

// TranslationRoutingOptions lists the selectable multi-provider routing strategies.
var TranslationRoutingOptions = []string{
	TranslationRoutingOptionPriority,
	TranslationRoutingOptionRoundRobin,
}

// FormatTranslationRoutingOption converts a canonical routing mode into its UI display label.
func FormatTranslationRoutingOption(mode string) string {
	if config.NormalizeTranslationRoutingMode(mode) == config.TranslationRoutingRoundRobin {
		return TranslationRoutingOptionRoundRobin
	}
	return TranslationRoutingOptionPriority
}

// ParseTranslationRoutingOption converts a UI routing label into its canonical routing mode.
func ParseTranslationRoutingOption(option string) string {
	if option == TranslationRoutingOptionRoundRobin {
		return config.TranslationRoutingRoundRobin
	}
	return config.TranslationRoutingPriority
}

// TranslationProviderShortName returns a concise human-readable title for a translation provider node.
func TranslationProviderShortName(provider string) string {
	switch config.NormalizeTranslationProvider(provider) {
	case config.TranslationProviderGoogle:
		return "Google Cloud Translation v2"
	case config.TranslationProviderDeepL:
		return "DeepL API (Free / Pro)"
	case config.TranslationProviderLibreTranslate:
		return "LibreTranslate"
	case config.TranslationProviderOllama:
		return "Local LLM (Ollama / OpenAI)"
	case config.TranslationProviderRemote:
		return "Remote Processing (LAN / Cloud)"
	default:
		return "MyMemory Translated API (Free)"
	}
}

// FormatTranslationNodeStatus returns the SVG icon resource, compact status badge text, and detailed
// mouseover tooltip string for a translation provider node.
func FormatTranslationNodeStatus(entry config.TranslationProviderEntry, st translate.ProviderStatus, now time.Time) (fyne.Resource, string, string) {
	name := TranslationProviderShortName(entry.Provider)
	if !entry.Enabled {
		return resNodeDisabled,
			"Disabled",
			fmt.Sprintf("Node: %s — Disabled (Check the box to enable in routing chain)", name)
	}
	if st.InBackoff(now) {
		rem := max(st.CooldownUntil.Sub(now).Round(time.Second), time.Second)
		reason := strings.TrimSpace(st.LastError)
		if reason == "" {
			reason = "Rate limit or transient error"
		}
		tip := fmt.Sprintf("Warning: Backoff Reason: %s • %s (%s remaining, failure #%d • %d ok / %d failed)", reason, name, rem, st.ConsecutiveFail, st.SuccessCount, st.FailureCount)
		return resNodeBackoff, fmt.Sprintf("Backoff (%s)", rem), tip
	}
	badge := "Healthy (Ready)"
	if st.SuccessCount > 0 {
		badge = fmt.Sprintf("Healthy (%d ok, %dms)", st.SuccessCount, st.LastLatency.Milliseconds())
	}
	tip := fmt.Sprintf("Node: %s — Healthy (Ready) • Session: %d translated / %d failed", name, st.SuccessCount, st.FailureCount)
	if st.LastLatency > 0 {
		tip += fmt.Sprintf(" • Last Latency: %dms", st.LastLatency.Milliseconds())
	}
	if st.LastError != "" {
		tip += " • Last Error: " + st.LastError
	}
	return resNodeHealthy, badge, tip
}

// nodeDragHandle is a compact drag-and-drop grip ("≡") that reorders a provider node row when dragged vertically.
type nodeDragHandle struct {
	widget.Label
	onMove func(deltaSteps int)
	accumY float32
}

var (
	_ fyne.Draggable     = (*nodeDragHandle)(nil)
	_ desktop.Cursorable = (*nodeDragHandle)(nil)
)

func newNodeDragHandle(onMove func(deltaSteps int)) *nodeDragHandle {
	h := &nodeDragHandle{onMove: onMove}
	h.Text = "≡"
	h.Alignment = fyne.TextAlignCenter
	h.TextStyle = fyne.TextStyle{Bold: true}
	h.ExtendBaseWidget(h)
	return h
}

func (h *nodeDragHandle) Cursor() desktop.Cursor {
	return desktop.PointerCursor
}

func (h *nodeDragHandle) Dragged(ev *fyne.DragEvent) {
	if ev == nil || h.onMove == nil {
		return
	}
	h.accumY += ev.Dragged.DY
	const stepThreshold = 32.0
	if h.accumY <= -stepThreshold {
		h.accumY = 0
		h.onMove(-1)
	} else if h.accumY >= stepThreshold {
		h.accumY = 0
		h.onMove(1)
	}
}

func (h *nodeDragHandle) DragEnd() {
	h.accumY = 0
}

// FormatTranslationRateLimitSummary returns the dynamic rate limit & pricing guidance text for the active provider.
func FormatTranslationRateLimitSummary(provider string, hasAPIKey bool, hasEmail bool) string {
	switch config.NormalizeTranslationProvider(provider) {
	case config.TranslationProviderGoogle:
		base := "Rate Limits & 4-Step Setup (Google Cloud Translation Basic v2 — Official API Key Required):\n"
		if hasAPIKey {
			base = "Rate Limits & Pricing (Google Cloud Translation Basic v2 — Active API Key):\n"
		}
		return base +
			"• Why Basic (v2): Google's docs call v2 'Basic' and v3 'Advanced'. Basic (v2) accepts a simple API key and includes 500,000 FREE characters/month (~10,000 chat messages).\n" +
			"• 4-Step Console Setup: (1) Create/Select a GCP Project → (2) Enable Cloud Translation API → (3) Go to APIs & Services > Credentials > + Create Credentials > API key → (4) In IAM & Admin > Quotas, set 'v2 and v3 general model characters per day' to 15,000 to guarantee $0.00 overages."
	case config.TranslationProviderDeepL:
		return "Rate Limits & Pricing (DeepL API Free / Pro — Official API Key Required):\n" +
			"• Free Tier: 500,000 characters/month FREE (~10,000 chat messages) with a free DeepL developer key (ends in ':fx', hard-capped so you can never be charged overages).\n" +
			"• DeepL Pro: Unlimited pay-as-you-go volume."
	case config.TranslationProviderLibreTranslate:
		return "Rate Limits & Pricing (LibreTranslate):\n" +
			"• Local / Self-Hosted (http://localhost:5000): Unlimited messages, 100% offline & free.\n" +
			"• Public / Hosted Instances: Subject to the instance operator's rate limits (API key optional)."
	case config.TranslationProviderOllama:
		return "Rate Limits & Pricing (Local LLM / OpenAI-Compatible API):\n" +
			"• Local Ollama / LM Studio (http://localhost:11434): Unlimited messages, 100% offline & free on your GPU/CPU (recommended model: qwen2.5:3b).\n" +
			"• Hosted OpenAI-Compatible Endpoints: Subject to your provider's token rate limits and pricing."
	default:
		if hasEmail {
			return "Rate Limits & Pricing (MyMemory Translated API — 10x Email Quota Active):\n" +
				"• Free Quota: Up to 50,000 characters/day (~1,000 foreign chat messages/day) FREE.\n" +
				"• Official public REST API by Translated.net (no account signup, password, or credit card required)."
		}
		return "Rate Limits & Pricing (MyMemory Translated API — Default Zero-Setup Free Mode):\n" +
			"• Anonymous Free Quota: 5,000 characters/day (~100 foreign chat messages/day) with zero setup.\n" +
			"• 10x Free Upgrade: Enter your email address below to boost your free quota to 50,000 characters/day (~1,000 messages/day) with no signup or credit card."
	}
}

// TranslationProviderGuideURL returns the anchored URL on the TownCrier website for a provider's setup guide.
func TranslationProviderGuideURL(provider string) string {
	norm := config.NormalizeTranslationProvider(provider)
	return "https://mrpoundsign.com/TownCrier/translation-guides.html#" + norm
}

// TranslationProviderLinks returns the display text and URLs for getting an API key/setup guide and viewing the provider's Terms of Service.
func TranslationProviderLinks(provider string) (keyText, keyURL, tosText, tosURL string) {
	switch config.NormalizeTranslationProvider(provider) {
	case config.TranslationProviderGoogle:
		return "Open Google Cloud Credentials (Create API Key)",
			"https://console.cloud.google.com/apis/credentials",
			"Google Cloud Terms & Pricing",
			"https://cloud.google.com/terms/service-terms"
	case config.TranslationProviderDeepL:
		return "Get Free DeepL API Key (500k chars/mo)",
			"https://www.deepl.com/pro-api",
			"DeepL API Terms & Privacy Policy",
			"https://www.deepl.com/pro-license"
	case config.TranslationProviderLibreTranslate:
		return "LibreTranslate Self-Host Guide & API Keys",
			"https://github.com/LibreTranslate/LibreTranslate",
			"LibreTranslate Public Portal & Terms",
			"https://portal.libretranslate.com"
	case config.TranslationProviderOllama:
		return "Download Ollama & Local LLM Setup",
			"https://ollama.com/download",
			"Ollama Terms of Service & Privacy",
			"https://ollama.com/terms"
	default:
		return "MyMemory API & Free Quota Docs",
			"https://mymemory.translated.net/doc/usagelimits.php",
			"MyMemory Terms of Service & GDPR Privacy",
			"https://mymemory.translated.net/doc/terms.php"
	}
}

func (v *SettingsView) selectedTranslationProvider() string {
	if v.translationSelectedNode != "" {
		return config.NormalizeTranslationProvider(v.translationSelectedNode)
	}
	cfg := v.currentConfig()
	return config.NormalizeTranslationProvider(cfg.Translation.Provider)
}

func (v *SettingsView) providerEntryFor(provider string) config.TranslationProviderEntry {
	norm := config.NormalizeTranslationProvider(provider)
	cfg := v.currentConfig()
	tCfg := cfg.Translation
	config.NormalizeTranslationProviders(&tCfg)
	for _, p := range tCfg.Providers {
		if config.NormalizeTranslationProvider(p.Provider) == norm {
			return p
		}
	}
	return config.TranslationProviderEntry{Provider: norm}
}

func (v *SettingsView) updateProviderEntry(provider string, fn func(entry *config.TranslationProviderEntry)) {
	norm := config.NormalizeTranslationProvider(provider)
	v.updateConfig(func(c *config.Config) {
		config.NormalizeTranslationProviders(&c.Translation)
		for i := range c.Translation.Providers {
			if config.NormalizeTranslationProvider(c.Translation.Providers[i].Provider) == norm {
				fn(&c.Translation.Providers[i])
				if norm == config.TranslationProviderMyMemory {
					c.Translation.ContactEmail = c.Translation.Providers[i].ContactEmail
				}
				if c.Translation.Provider == norm {
					c.Translation.EndpointURL = c.Translation.Providers[i].EndpointURL
					c.Translation.Model = c.Translation.Providers[i].Model
				}
				break
			}
		}
	})
	if v.session != nil && v.session.Translator() != nil {
		v.session.Translator().ResetProviderBackoff(norm)
	}
}

func (v *SettingsView) syncTranslationProviderFields() {
	prov := v.selectedTranslationProvider()
	entry := v.providerEntryFor(prov)

	wasInit := v.initializing
	v.initializing = true
	if v.translationProviderSelect != nil {
		v.translationProviderSelect.SetSelected(FormatTranslationProviderOption(prov))
	}
	if v.translationEmailEntry != nil {
		v.translationEmailEntry.SetText(entry.ContactEmail)
	}
	if v.translationEndpointEntry != nil {
		v.translationEndpointEntry.SetText(entry.EndpointURL)
	}
	if v.translationModelEntry != nil {
		v.translationModelEntry.SetText(entry.Model)
	}
	var keyVal string
	if v.session != nil {
		keyVal = v.session.TranslationProviderAPIKey(prov)
	} else {
		keyVal = entry.APIKey
	}
	if v.translationAPIKeyEntry != nil {
		v.translationAPIKeyEntry.SetText(keyVal)
	}
	v.initializing = wasInit

	hasKey := strings.TrimSpace(keyVal) != ""
	hasEmail := strings.TrimSpace(entry.ContactEmail) != ""

	if v.translationLimitLabel != nil {
		v.translationLimitLabel.SetText(FormatTranslationRateLimitSummary(prov, hasKey, hasEmail))
	}

	if v.translationGuideLink != nil {
		v.translationGuideLink.SetText("Setup Guide (" + TranslationProviderShortName(prov) + ")")
		if u, err := url.Parse(TranslationProviderGuideURL(prov)); err == nil {
			v.translationGuideLink.SetURL(u)
		}
	}

	keyText, keyRawURL, tosText, tosRawURL := TranslationProviderLinks(prov)
	if v.translationKeyLink != nil {
		v.translationKeyLink.SetText(keyText)
		if u, err := url.Parse(keyRawURL); err == nil {
			v.translationKeyLink.SetURL(u)
		}
	}
	if v.translationTOSLink != nil {
		v.translationTOSLink.SetText(tosText)
		if u, err := url.Parse(tosRawURL); err == nil {
			v.translationTOSLink.SetURL(u)
		}
	}
	if v.translationQuotaLink != nil && v.translationQuotaSep != nil {
		if prov == config.TranslationProviderGoogle {
			v.translationQuotaSep.Show()
			v.translationQuotaLink.Show()
		} else {
			v.translationQuotaSep.Hide()
			v.translationQuotaLink.Hide()
		}
	}

	if v.translationEmailBox != nil {
		if prov == config.TranslationProviderMyMemory {
			v.translationEmailBox.Show()
		} else {
			v.translationEmailBox.Hide()
		}
	}

	if v.translationAPIKeyEntry != nil {
		switch prov {
		case config.TranslationProviderGoogle:
			v.translationAPIKeyEntry.SetPlaceHolder("Required — Enter Google Cloud Translation API v2 key (stored in OS Keyring)")
		case config.TranslationProviderDeepL:
			v.translationAPIKeyEntry.SetPlaceHolder("Required — Enter DeepL API Free (:fx) or Pro key (stored in OS Keyring)")
		default:
			v.translationAPIKeyEntry.SetPlaceHolder("Optional — Leave blank for free mode, or enter API key (stored in OS Keyring)")
		}
	}

	if v.translationEndpointBox != nil {
		switch prov {
		case config.TranslationProviderLibreTranslate:
			if v.translationEndpointEntry != nil {
				v.translationEndpointEntry.SetPlaceHolder(config.DefaultLibreTranslateURL)
			}
			v.translationEndpointBox.Show()
		case config.TranslationProviderOllama:
			if v.translationEndpointEntry != nil {
				v.translationEndpointEntry.SetPlaceHolder(config.DefaultOllamaURL)
			}
			v.translationEndpointBox.Show()
		default:
			v.translationEndpointBox.Hide()
		}
	}

	if v.translationModelBox != nil {
		if prov == config.TranslationProviderOllama {
			v.translationModelBox.Show()
		} else {
			v.translationModelBox.Hide()
		}
	}

	if v.translationConfigDrawer != nil {
		if v.translationSelectedNode != "" {
			v.translationConfigDrawer.Show()
		} else {
			v.translationConfigDrawer.Hide()
		}
	}

	if v.translationTestBtn != nil {
		if v.translationSelectedNode != "" {
			v.translationTestBtn.SetText("Test " + TranslationProviderShortName(v.translationSelectedNode))
		} else {
			v.translationTestBtn.SetText("Test Translation Chain")
		}
	}
}

func (v *SettingsView) showTranslationTooltip(obj fyne.CanvasObject, tip string, hovered bool) {
	defaultHoverMsg := "Hover over any node status icon or badge above to inspect live health, latency, and backoff reason."
	if v.translationNodeHoverLbl != nil {
		if hovered && tip != "" {
			v.translationNodeHoverLbl.SetText("" + tip)
			v.translationNodeHoverLbl.Show()
		} else {
			v.translationNodeHoverLbl.SetText(defaultHoverMsg)
			v.translationNodeHoverLbl.Hide()
		}
	}
	if !hovered || tip == "" {
		if v.translationTooltipBubble != nil {
			v.translationTooltipBubble.Hide()
			if v.window != nil && v.window.Canvas() != nil {
				v.window.Canvas().Refresh(v.translationTooltipBubble)
			}
		}
		return
	}
	if v.translationTooltipBubble == nil || v.translationTooltipText == nil || v.translationTooltipLayer == nil {
		return
	}
	shortTip := truncateTooltip(tip, 125)
	v.translationTooltipText.Text = shortTip
	v.translationTooltipText.Refresh()
	bubbleSize := v.translationTooltipBubble.MinSize()
	v.translationTooltipBubble.Resize(bubbleSize)

	appInstance := fyne.CurrentApp()
	if appInstance == nil || appInstance.Driver() == nil {
		return
	}
	objPos := appInstance.Driver().AbsolutePositionForObject(obj)
	layerPos := appInstance.Driver().AbsolutePositionForObject(v.translationTooltipLayer)
	relX := objPos.X - layerPos.X
	relY := objPos.Y - layerPos.Y

	layerWidth := v.translationTooltipLayer.Size().Width
	if layerWidth <= 0 && v.window != nil && v.window.Canvas() != nil {
		layerWidth = v.window.Canvas().Size().Width - 32
	}
	if layerWidth <= 0 {
		layerWidth = 880
	}

	x := max(relX-bubbleSize.Width+obj.Size().Width, float32(8))
	if x+bubbleSize.Width > layerWidth-8 {
		x = max(layerWidth-bubbleSize.Width-8, float32(8))
	}
	y := relY - bubbleSize.Height - 4
	if y < 4 {
		y = relY + obj.Size().Height + 4
	}
	v.translationTooltipBubble.Move(fyne.NewPos(x, y))
	v.translationTooltipBubble.Show()
	v.translationTooltipBubble.Refresh()
	if v.window != nil && v.window.Canvas() != nil {
		v.window.Canvas().Refresh(v.translationTooltipBubble)
	}
}

// FormatTestTranslationOutput formats the multi-line test result showing input, per-sentence cache/API resolution, and final output.
func FormatTestTranslationOutput(input, detName, detISO, tgtName, tgtLang, elapsedStr string, res translate.Result) string {
	srcLang := res.SourceLang
	if srcLang == "" || srcLang == "auto" {
		srcLang = detISO
	}
	srcName := translate.LanguageName(srcLang)
	if strings.TrimSpace(res.TranslatedText) == "" {
		hasIgnored := false
		for _, st := range res.Sentences {
			if st.SkippedIgnored {
				hasIgnored = true
				break
			}
		}
		if hasIgnored {
			return fmt.Sprintf(
				"Input — %s (%s): %q\nOutput — Ignored by translation phrase list (0 API characters used).",
				srcName, srcLang, input,
			)
		}
		return fmt.Sprintf(
			"Input — %s (%s): %q\nOutput — Already matches target language %s (%s) (short-circuited locally, 0 API characters used).",
			srcName, srcLang, input, tgtName, tgtLang,
		)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Input — %s (%s): %q\n", srcName, srcLang, input)

	for _, st := range res.Sentences {
		tier := "RAM"
		if st.PromotedToDisk {
			tier = "RAM + Disk"
		}
		provName := TranslationProviderShortName(st.Provider)
		switch {
		case st.FromCache && st.LiveTranslated != "":
			fmt.Fprintf(&b, "  • Sentence #%d [Cached (Hits: %d, %s) + Live API Verified via %s]:\n      Cached: %q | Live API: %q\n",
				st.Index, st.CacheHits, tier, provName, st.Translated, st.LiveTranslated)
		case st.FromCache:
			fmt.Fprintf(&b, "  • Sentence #%d [Cached — Hits: %d, %s (skipped API)]: %q → %q\n",
				st.Index, st.CacheHits, tier, st.Original, st.Translated)
		case st.SkippedIgnored:
			fmt.Fprintf(&b, "  • Sentence #%d [Skipped — Ignored phrase]: %q\n",
				st.Index, st.Original)
		case st.SkippedTarget:
			fmt.Fprintf(&b, "  • Sentence #%d [Skipped — Already %s (%s)]: %q\n",
				st.Index, tgtName, tgtLang, st.Original)
		default:
			fmt.Fprintf(&b, "  • Sentence #%d [Live API — %s, saved to %s cache (Hits: %d)]: %q → %q\n",
				st.Index, provName, tier, max(st.CacheHits, 1), st.Original, st.Translated)
		}
	}

	viaStr := elapsedStr
	if res.Provider != "" {
		viaStr = fmt.Sprintf("%s, %s", TranslationProviderShortName(res.Provider), elapsedStr)
	}
	fmt.Fprintf(&b, "Output — %s (%s) (%s): %q", tgtName, tgtLang, viaStr, res.TranslatedText)
	return b.String()
}

func (v *SettingsView) buildTranslationTab() fyne.CanvasObject {
	v.updateConfig(func(c *config.Config) {
		config.NormalizeTranslationProviders(&c.Translation)
	})
	cfg := v.currentConfig()

	v.translationTooltipBubble, v.translationTooltipText = buildTooltipBubble()
	v.translationTooltipLayer = container.NewWithoutLayout(v.translationTooltipBubble)

	v.translationTargetSelect = widget.NewSelect(TranslationTargetLangOptions(), func(selected string) {
		if v.initializing {
			return
		}
		code := ParseTranslationTargetLangOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.Translation.TargetLang = code
		})
		v.setStatus("Target translation language set to " + selected)
	})
	v.translationTargetSelect.SetSelected(FormatTranslationTargetLangOption(cfg.Translation.TargetLang))

	v.translationConfSelect = widget.NewSelect(TranslationConfidenceOptions, func(selected string) {
		if v.initializing {
			return
		}
		conf := ParseTranslationConfidenceOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.Translation.MinConfidence = conf
		})
		v.setStatus(fmt.Sprintf("Language detection sensitivity set to %.2f", conf))
	})
	v.translationConfSelect.SetSelected(FormatTranslationConfidenceOption(cfg.Translation.MinConfidence))

	makeFieldRow := func(label string, ctrl fyne.CanvasObject) *fyne.Container {
		lbl := widget.NewLabel(label)
		return container.NewBorder(nil, nil, container.NewGridWrap(fyne.NewSize(230, 36), lbl), nil, ctrl)
	}

	detectDesc := widget.NewLabelWithStyle(
		"Foreign chat messages are automatically detected in-process (<0.1ms) and split into sentences so repeated greetings, copypastas, and mixed-language messages resolve cached or target-language sentences locally at 0 API cost.",
		fyne.TextAlignLeading,
		fyne.TextStyle{Italic: true},
	)
	detectDesc.Wrapping = fyne.TextWrapWord

	v.translationCacheStatsLbl = widget.NewLabel("")
	v.translationRefreshCacheStats = func() {
		if v.translationCacheStatsLbl == nil {
			return
		}
		memCount, diskCount := 0, 0
		if v.session != nil {
			memCount, diskCount = v.session.TranslationCacheStats()
		}
		v.translationCacheStatsLbl.SetText(fmt.Sprintf("%d in RAM (L1) • %d promoted to Disk (L2, ≥2 hits)", memCount, diskCount))
	}
	v.translationClearCacheBtn = widget.NewButtonWithIcon("Clear Translation Cache", theme.DeleteIcon(), func() {
		if v.session != nil {
			_ = v.session.ClearTranslationCache()
		}
		if v.translationRefreshCacheStats != nil {
			v.translationRefreshCacheStats()
		}
		v.setStatus("Cleared RAM and Disk translation caches.")
	})
	v.translationClearCacheBtn.Importance = widget.MediumImportance
	v.translationRefreshCacheStats()
	cacheRow := makeFieldRow("Sentence Cache (Spam Protection):", container.NewBorder(nil, nil, nil, container.NewThemeOverride(v.translationClearCacheBtn, sharedDangerButtonTheme), v.translationCacheStatsLbl))

	ignoreDesc := widget.NewLabelWithStyle(
		"Phrases matching this list are never translated (case-insensitive, punctuation-insensitive, and stretched-letter tolerant so \"hiii nanaaa\" matches \"hi nana\"). Use parentheses for array expansion: (hi, hello) nana or (, hi, hey) nana.",
		fyne.TextAlignLeading,
		fyne.TextStyle{Italic: true},
	)
	ignoreDesc.Wrapping = fyne.TextWrapWord

	emptyIgnoreLbl := widget.NewLabelWithStyle("No ignored phrases configured.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	v.translationIgnoreEmptyLbl = container.NewThemeOverride(emptyIgnoreLbl, sharedMutedTextTheme)
	v.translationIgnoreListBox = container.NewVBox()
	v.translationIgnorePreviewLbl = widget.NewLabel("")
	v.translationIgnorePreviewLbl.Wrapping = fyne.TextWrapWord
	v.translationIgnorePreviewLbl.Hide()

	v.translationIgnoreKeyed = NewKeyedContainer[string, string](
		v.translationIgnoreListBox,
		func(_ string, pattern string) fyne.CanvasObject {
			pat := pattern
			delBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				v.updateConfig(func(c *config.Config) {
					filtered := make([]string, 0, len(c.Translation.IgnorePhrases))
					for _, item := range c.Translation.IgnorePhrases {
						if !strings.EqualFold(strings.TrimSpace(item), strings.TrimSpace(pat)) {
							filtered = append(filtered, item)
						}
					}
					c.Translation.IgnorePhrases = filtered
				})
				v.translationIgnoreRefresh()
				v.setStatus(fmt.Sprintf("Removed %q from ignored translation phrases.", pat))
			})
			delBtn.Importance = widget.LowImportance

			expanded := translate.ExpandIgnorePhrase(pat)
			var trailing fyne.CanvasObject = delBtn
			if len(expanded) > 1 {
				countLbl := widget.NewLabel(fmt.Sprintf("(%d phrases)", len(expanded)))
				trailing = container.NewHBox(container.NewThemeOverride(countLbl, sharedMutedTextTheme), delBtn)
			}
			return container.NewBorder(nil, nil, widget.NewLabel("• "+pat), trailing)
		},
		nil,
	)

	v.translationIgnoreRefresh = func() {
		if v.translationIgnoreListBox == nil {
			return
		}
		cur := v.currentConfig()
		phrases := cur.Translation.IgnorePhrases
		if v.translationIgnoreEmptyLbl != nil {
			if len(phrases) == 0 {
				v.translationIgnoreEmptyLbl.Show()
			} else {
				v.translationIgnoreEmptyLbl.Hide()
			}
		}
		items := make([]KeyedItem[string, string], 0, len(phrases))
		for _, pat := range phrases {
			items = append(items, KeyedItem[string, string]{Key: strings.ToLower(strings.TrimSpace(pat)), Data: pat})
		}
		v.translationIgnoreKeyed.Reconcile(items)
	}

	v.translationIgnoreEntry = NewScrollPassEntry()
	v.translationIgnoreEntry.SetPlaceHolder("e.g. (hi, hello) nana or nana")
	v.translationIgnoreEntry.OnChanged = func(text string) {
		if v.translationIgnorePreviewLbl == nil {
			return
		}
		expanded := translate.ExpandIgnorePhrase(text)
		if len(expanded) <= 1 {
			v.translationIgnorePreviewLbl.SetText("")
			v.translationIgnorePreviewLbl.Hide()
			return
		}
		limit := min(len(expanded), 6)
		quoted := make([]string, limit)
		for i := range limit {
			quoted[i] = fmt.Sprintf("%q", expanded[i])
		}
		suffix := ""
		if len(expanded) > limit {
			suffix = ", …"
		}
		v.translationIgnorePreviewLbl.SetText(fmt.Sprintf("Expands to %d phrases: %s%s", len(expanded), strings.Join(quoted, ", "), suffix))
		v.translationIgnorePreviewLbl.Show()
	}

	addIgnorePhrase := func() {
		text := strings.TrimSpace(v.translationIgnoreEntry.GetText())
		if text == "" {
			return
		}
		cur := v.currentConfig()
		for _, existing := range cur.Translation.IgnorePhrases {
			if strings.EqualFold(strings.TrimSpace(existing), text) {
				v.setStatus(fmt.Sprintf("%q is already in ignored translation phrases.", text))
				return
			}
		}
		v.updateConfig(func(c *config.Config) {
			c.Translation.IgnorePhrases = append(c.Translation.IgnorePhrases, text)
		})
		v.translationIgnoreEntry.SetText("")
		v.translationIgnoreRefresh()
		v.setStatus(fmt.Sprintf("Added %q to ignored translation phrases.", text))
	}
	v.translationIgnoreEntry.OnSubmitted = func(string) {
		addIgnorePhrase()
	}
	v.translationIgnoreAddBtn = widget.NewButtonWithIcon("Add Phrase", theme.ContentAddIcon(), addIgnorePhrase)
	v.translationIgnoreRefresh()

	ignoreAddRow := container.NewBorder(nil, nil, nil, v.translationIgnoreAddBtn, v.translationIgnoreEntry)

	v.translationChimeSummaryLbl = widget.NewLabel("Off")
	v.translationChimeSummaryLbl.Truncation = fyne.TextTruncateEllipsis
	editTransChimeBtn := widget.NewButton("Edit in Sounds & Alerts →", func() {
		v.openAudioDevicesTab(2)
	})
	editTransChimeBtn.Importance = widget.LowImportance

	v.chatTranslationLangCard = NewSectionCard(
		"Incoming Chat Translation (Target Language & Detection)",
		"Choose your chat target language and foreign-message detection sensitivity",
		container.NewVBox(
			detectDesc,
			makeFieldRow("Chat Target Language:", v.translationTargetSelect),
			makeFieldRow("Detection Sensitivity:", v.translationConfSelect),
			makeFieldRow("Translation Chime:", container.NewBorder(nil, nil, nil, editTransChimeBtn, container.NewThemeOverride(v.translationChimeSummaryLbl, sharedMutedTextTheme))),
			NewSubsectionHeader("Ignored Phrases (Never Translate)"),
			container.NewThemeOverride(ignoreDesc, sharedMutedTextTheme),
			ignoreAddRow,
			container.NewThemeOverride(v.translationIgnorePreviewLbl, sharedMutedTextTheme),
			v.translationIgnoreEmptyLbl,
			v.translationIgnoreListBox,
		),
	)

	// --- Translation Notification Chime Controls (mounted in Audio & Devices -> Sounds & Alerts) ---
	v.initTranslationChimeControls()

	// --- Multi-Provider Routing Mode & Reorderable Node List ---
	v.translationRoutingSelect = widget.NewSelect(TranslationRoutingOptions, func(selected string) {
		if v.initializing {
			return
		}
		mode := ParseTranslationRoutingOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.Translation.RoutingMode = mode
		})
		v.setStatus("Translation routing mode set to " + selected)
	})
	v.translationRoutingSelect.SetSelected(FormatTranslationRoutingOption(cfg.Translation.RoutingMode))

	v.translationChainDesc = widget.NewLabel("")
	v.translationChainDesc.Wrapping = fyne.TextWrapWord

	v.translationNodesBox = container.NewVBox()
	defaultHoverMsg := ""
	v.translationNodeHoverLbl = widget.NewLabel(defaultHoverMsg)
	v.translationNodeHoverLbl.Wrapping = fyne.TextWrapWord
	v.translationNodeHoverLbl.Hide()

	moveNode := func(fromIdx, delta int) {
		cur := v.currentConfig()
		tCfg := cur.Translation
		config.NormalizeTranslationProviders(&tCfg)
		toIdx := fromIdx + delta
		if fromIdx < 0 || fromIdx >= len(tCfg.Providers) || toIdx < 0 || toIdx >= len(tCfg.Providers) {
			return
		}
		v.updateConfig(func(c *config.Config) {
			config.NormalizeTranslationProviders(&c.Translation)
			c.Translation.Providers[fromIdx], c.Translation.Providers[toIdx] = c.Translation.Providers[toIdx], c.Translation.Providers[fromIdx]
			for _, p := range c.Translation.Providers {
				if p.Enabled {
					c.Translation.Provider = p.Provider
					break
				}
			}
		})
		if v.translationRefreshNodes != nil {
			v.translationRefreshNodes()
		}
	}

	v.translationRefreshNodes = func() {
		if v.translationNodesBox == nil {
			return
		}
		cur := v.currentConfig()
		tCfg := cur.Translation
		config.NormalizeTranslationProviders(&tCfg)

		var statuses map[string]translate.ProviderStatus
		if v.session != nil && v.session.Translator() != nil {
			statuses = v.session.Translator().ProviderStatuses()
		}
		now := time.Now()
		v.translationNodesBox.Objects = nil

		remoteActive := cur.EffectiveRemoteTranslateEnabled()
		if v.translationChainDesc != nil {
			switch {
			case remoteActive && cur.Remote.FallbackToLocal:
				v.translationChainDesc.SetText("Remote LAN worker runs first as Primary; enabled providers below act as fallback on errors (15s–1h exponential backoff). Drag '≡' or use ▲/▼ to reorder fallbacks.")
			case remoteActive && !cur.Remote.FallbackToLocal:
				v.translationChainDesc.SetText("Remote LAN worker runs strictly as Primary (local fallback is disabled in Remote Processing; providers below are bypassed).")
			default:
				v.translationChainDesc.SetText("Falls through on HTTP 429, quota, or offline errors (15s–1h exponential backoff). Drag '≡' or use ▲/▼ to reorder.")
			}
		}

		if remoteActive {
			host := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(cur.Remote.EndpointURL), "http://"), "https://")
			if host == "" {
				host = "unconfigured"
			}
			serverModel := ""
			remSt := statuses[translate.ProviderRemote]
			iconRes, badgeText, tipText := FormatTranslationNodeStatus(config.TranslationProviderEntry{
				Provider: config.TranslationProviderRemote,
				Enabled:  true,
			}, remSt, now)
			statusTone := badgeEmerald
			switch {
			case remSt.InBackoff(now):
				statusTone = badgeAmber
			case v.session != nil && v.session.RemoteClient() != nil:
				if conn, info, lastErr := v.session.RemoteClient().Status(); !conn {
					iconRes = resNodeBackoff
					badgeText = "Offline"
					statusTone = badgeAmber
					tipText = fmt.Sprintf("Node: Remote Processing (%s) — Offline (%s)", host, firstNonEmpty(lastErr, "disconnected"))
				} else {
					serverModel = strings.TrimSpace(info.TranslateModel)
				}
			default:
				badgeText = "Connecting..."
				statusTone = badgeSky
			}
			model := firstNonEmpty(serverModel, "server-configured model")

			remHoverIcon := &hoverIconWidget{
				res:     iconRes,
				minSize: fyne.NewSize(20, 20),
				tooltip: tipText,
				onHover: v.showTranslationTooltip,
			}
			remHoverIcon.ExtendBaseWidget(remHoverIcon)

			remBadgePill := NewStatusPill(badgeText, statusTone)
			v.translationRemotePill = remBadgePill
			v.translationRemoteBadgeBg = nil
			v.translationRemoteBadgeLbl = nil

			remRight := []fyne.CanvasObject{remHoverIcon, remBadgePill}
			if remSt.InBackoff(now) {
				resetRemBtn := widget.NewButtonWithIcon("Reset", theme.ViewRefreshIcon(), func() {
					if v.session != nil && v.session.Translator() != nil {
						v.session.Translator().ResetProviderBackoff(translate.ProviderRemote)
					}
					if v.translationRefreshNodes != nil {
						v.translationRefreshNodes()
					}
					v.setStatus("Cleared backoff cooldown for Remote Processing (LAN / Cloud)")
				})
				remRight = append(remRight, resetRemBtn)
			}
			remSettingsBtn := widget.NewButtonWithIcon("Remote Settings", theme.SettingsIcon(), func() {
				v.OpenRemoteProcessingTab()
			})
			remSettingsBtn.Importance = widget.LowImportance
			remRight = append(remRight, remSettingsBtn)

			remLeft := container.NewHBox(
				NewBadgePill("Primary", badgeEmerald),
				newOriginBadgePill(originRemote, "Remote"),
				widget.NewLabelWithStyle(fmt.Sprintf("Remote Processing (%s • %s)", host, model), fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			)
			v.translationNodesBox.Add(NewRowCard(container.NewBorder(nil, nil, remLeft, container.NewHBox(remRight...), widget.NewLabel(""))))
		} else {
			v.translationRemotePill = nil
			v.translationRemoteBadgeBg = nil
			v.translationRemoteBadgeLbl = nil
		}

		strictBypassed := remoteActive && !cur.Remote.FallbackToLocal
		if v.translationRoutingHeader != nil {
			if strictBypassed {
				v.translationRoutingHeader.Hide()
			} else {
				v.translationRoutingHeader.Show()
			}
		}
		if strictBypassed && v.translationSelectedNode != "" {
			v.translationSelectedNode = ""
			v.syncTranslationProviderFields()
		}
		if strictBypassed {
			noteLbl := widget.NewLabel("Local & cloud fallback providers are hidden because Offline Fallback is disabled in Remote Processing.")
			noteLbl.Wrapping = fyne.TextWrapWord
			v.translationNodesBox.Add(container.NewThemeOverride(noteLbl, sharedSubtleTextTheme))
			v.translationNodesBox.Refresh()
			return
		}
		for idx, entry := range tCfg.Providers {
			rowIdx := idx
			nodeEntry := entry
			prov := config.NormalizeTranslationProvider(nodeEntry.Provider)
			st := statuses[prov]

			iconRes, badgeText, tipText := FormatTranslationNodeStatus(nodeEntry, st, now)

			dragGrip := newNodeDragHandle(func(deltaSteps int) {
				if strictBypassed {
					return
				}
				moveNode(rowIdx, deltaSteps)
			})

			upBtn := widget.NewButtonWithIcon("", theme.MoveUpIcon(), func() {
				moveNode(rowIdx, -1)
			})
			upBtn.Importance = widget.LowImportance
			if rowIdx == 0 || strictBypassed {
				upBtn.Disable()
			}
			downBtn := widget.NewButtonWithIcon("", theme.MoveDownIcon(), func() {
				moveNode(rowIdx, 1)
			})
			downBtn.Importance = widget.LowImportance
			if rowIdx == len(tCfg.Providers)-1 || strictBypassed {
				downBtn.Disable()
			}

			rankTone := badgeSlate
			if !strictBypassed && nodeEntry.Enabled {
				rankTone = badgeSky
			}
			rankLbl := NewBadgePill(fmt.Sprintf("#%d", rowIdx+1), rankTone)

			enableChk := widget.NewCheck(TranslationProviderShortName(prov), func(checked bool) {
				v.updateProviderEntry(prov, func(e *config.TranslationProviderEntry) {
					e.Enabled = checked
				})
				if v.translationRefreshNodes != nil {
					v.translationRefreshNodes()
				}
			})
			enableChk.Checked = nodeEntry.Enabled
			if strictBypassed {
				enableChk.Disable()
			}

			hoverIcon := &hoverIconWidget{
				res:     iconRes,
				minSize: fyne.NewSize(20, 20),
				tooltip: tipText,
				onHover: v.showTranslationTooltip,
			}
			hoverIcon.ExtendBaseWidget(hoverIcon)

			statusTone := badgeSlate
			if strictBypassed {
				badgeText = "Bypassed (Remote Only)"
				statusTone = badgeSlate
			} else if nodeEntry.Enabled {
				if st.InBackoff(now) {
					statusTone = badgeAmber
				} else {
					statusTone = badgeEmerald
				}
			}

			isConfiguring := !strictBypassed && v.translationSelectedNode == prov
			cfgBtnLabel := "Configure"
			cfgBtnIcon := theme.SettingsIcon()
			cfgBtnImp := widget.MediumImportance
			if !nodeEntry.Enabled && !isConfiguring {
				cfgBtnImp = widget.LowImportance
			}
			if isConfiguring {
				cfgBtnLabel = "Done"
				cfgBtnIcon = theme.ConfirmIcon()
				cfgBtnImp = widget.HighImportance
			}
			cfgBtn := widget.NewButtonWithIcon(cfgBtnLabel, cfgBtnIcon, func() {
				if v.translationSelectedNode == prov {
					v.translationSelectedNode = ""
				} else {
					v.translationSelectedNode = prov
				}
				v.syncTranslationProviderFields()
				if v.translationRefreshNodes != nil {
					v.translationRefreshNodes()
				}
			})
			cfgBtn.Importance = cfgBtnImp
			if strictBypassed {
				cfgBtn.Disable()
			}

			originPill := newOriginBadgePill(originCloud, "Cloud")
			if prov == config.TranslationProviderOllama {
				originPill = newOriginBadgePill(originLocal, "Local")
			}

			rightControls := []fyne.CanvasObject{hoverIcon}
			if remoteActive && cur.Remote.FallbackToLocal && nodeEntry.Enabled {
				rightControls = append(rightControls, NewBadgePill("Offline Fallback", badgeAmber))
			}
			rightControls = append(rightControls, NewBadgePill(badgeText, statusTone))
			if !strictBypassed && st.InBackoff(now) {
				resetNodeBtn := widget.NewButtonWithIcon("Reset", theme.ViewRefreshIcon(), func() {
					if v.session != nil && v.session.Translator() != nil {
						v.session.Translator().ResetProviderBackoff(prov)
					}
					if v.translationRefreshNodes != nil {
						v.translationRefreshNodes()
					}
					v.setStatus("Cleared backoff cooldown for " + TranslationProviderShortName(prov))
				})
				rightControls = append(rightControls, resetNodeBtn)
			}
			rightControls = append(rightControls, cfgBtn)

			leftControls := container.NewHBox(
				container.NewGridWrap(fyne.NewSize(24, 32), dragGrip),
				newPaddingBox(0, 0, 4, 0, upBtn),
				newPaddingBox(0, 0, 4, 0, downBtn),
				rankLbl,
				originPill,
				enableChk,
			)
			row := NewRowCard(container.NewBorder(nil, nil, leftControls, container.NewHBox(rightControls...), widget.NewLabel("")))
			v.translationNodesBox.Add(row)
		}
		v.translationNodesBox.Refresh()
	}

	resetAllBtn := widget.NewButtonWithIcon("Reset All Backoffs", theme.ViewRefreshIcon(), func() {
		if v.session != nil && v.session.Translator() != nil {
			v.session.Translator().ResetAllBackoffs()
		}
		if v.translationRefreshNodes != nil {
			v.translationRefreshNodes()
		}
		v.setStatus("Reset all translation provider backoff timers.")
	})

	routingHeader := container.NewBorder(
		nil,
		nil,
		container.NewGridWrap(fyne.NewSize(230, 36), widget.NewLabel("Routing & Failover Mode:")),
		resetAllBtn,
		v.translationRoutingSelect,
	)
	v.translationRoutingHeader = routingHeader

	// --- Collapsible Selected Provider Configuration Drawer ---
	v.translationLimitLabel = widget.NewLabel("")
	v.translationLimitLabel.Wrapping = fyne.TextWrapWord
	limitBannerRow := container.NewBorder(
		nil,
		nil,
		container.NewVBox(widget.NewIcon(theme.InfoIcon())),
		nil,
		v.translationLimitLabel,
	)

	v.translationGuideLink = widget.NewHyperlink("", nil)
	v.translationKeyLink = widget.NewHyperlink("", nil)
	v.translationTOSLink = widget.NewHyperlink("", nil)
	quotaURL, _ := url.Parse("https://console.cloud.google.com/iam-admin/quotas")
	v.translationQuotaLink = widget.NewHyperlink("Set $0 Daily Quota Cap (Prevent Overages)", quotaURL)
	v.translationQuotaSep = widget.NewLabel("•")
	linksRow := container.NewHBox(
		widget.NewIcon(theme.HelpIcon()),
		v.translationGuideLink,
		widget.NewLabel("•"),
		v.translationKeyLink,
		widget.NewLabel("•"),
		widget.NewIcon(theme.DocumentIcon()),
		v.translationTOSLink,
		v.translationQuotaSep,
		v.translationQuotaLink,
	)

	v.translationProviderSelect = widget.NewSelect(TranslationProviderOptions, func(selected string) {
		if v.initializing {
			return
		}
		prov := ParseTranslationProviderOption(selected)
		v.translationSelectedNode = prov
		v.syncTranslationProviderFields()
		if v.translationRefreshNodes != nil {
			v.translationRefreshNodes()
		}
	})

	v.translationDoneConfigBtn = widget.NewButtonWithIcon("Done Configuring", theme.ConfirmIcon(), func() {
		v.translationSelectedNode = ""
		v.syncTranslationProviderFields()
		if v.translationRefreshNodes != nil {
			v.translationRefreshNodes()
		}
	})
	v.translationDoneConfigBtn.Importance = widget.HighImportance

	configHeaderRow := makeFieldRow(
		"Configuring Provider Node:",
		container.NewBorder(nil, nil, nil, v.translationDoneConfigBtn, v.translationProviderSelect),
	)

	v.translationEmailEntry = NewScrollPassEntry()
	v.translationEmailEntry.SetPlaceHolder("Optional — Enter your email to boost free MyMemory quota 10x (50,000 chars/day, no signup)")
	v.translationEmailEntry.OnChanged = func(text string) {
		if v.initializing {
			return
		}
		trimmed := strings.TrimSpace(text)
		v.updateProviderEntry(v.selectedTranslationProvider(), func(e *config.TranslationProviderEntry) {
			e.ContactEmail = trimmed
		})
		v.syncTranslationProviderFields()
	}
	v.translationEmailBox = makeFieldRow("Email (10x Free Quota):", v.translationEmailEntry)

	v.translationEndpointEntry = NewScrollPassEntry()
	v.translationEndpointEntry.SetPlaceHolder(config.DefaultLibreTranslateURL)
	v.translationEndpointEntry.OnChanged = func(text string) {
		if v.initializing {
			return
		}
		trimmed := strings.TrimSpace(text)
		v.updateProviderEntry(v.selectedTranslationProvider(), func(e *config.TranslationProviderEntry) {
			e.EndpointURL = trimmed
		})
	}
	v.translationEndpointBox = makeFieldRow("Server Endpoint URL:", v.translationEndpointEntry)

	v.translationModelEntry = NewScrollPassEntry()
	v.translationModelEntry.SetPlaceHolder(config.DefaultOllamaModel + " (e.g. qwen2.5:3b, llama3.2:3b, gemma2:2b)")
	v.translationModelEntry.OnChanged = func(text string) {
		if v.initializing {
			return
		}
		trimmed := strings.TrimSpace(text)
		v.updateProviderEntry(v.selectedTranslationProvider(), func(e *config.TranslationProviderEntry) {
			e.Model = trimmed
		})
	}
	v.translationModelBox = makeFieldRow("LLM Model Name:", v.translationModelEntry)

	v.translationAPIKeyEntry = NewScrollPassEntry()
	v.translationAPIKeyEntry.Password = true
	v.translationAPIKeyEntry.SetPlaceHolder("Optional — Leave blank for free zero-setup mode, or enter API key (stored in OS Keyring)")
	v.translationAPIKeyEntry.OnChanged = func(text string) {
		if v.initializing {
			return
		}
		trimmed := strings.TrimSpace(text)
		prov := v.selectedTranslationProvider()
		if v.session != nil {
			_ = v.session.SetTranslationProviderAPIKey(prov, trimmed)
		}
		v.updateProviderEntry(prov, func(e *config.TranslationProviderEntry) {
			e.APIKey = ""
		})
		v.syncTranslationProviderFields()
		if v.translationRefreshNodes != nil {
			v.translationRefreshNodes()
		}
	}

	clearKeyBtn := widget.NewButtonWithIcon("Clear Key", theme.ContentClearIcon(), func() {
		prov := v.selectedTranslationProvider()
		v.translationAPIKeyEntry.SetText("")
		if v.session != nil {
			_ = v.session.SetTranslationProviderAPIKey(prov, "")
		}
		v.syncTranslationProviderFields()
		if v.translationRefreshNodes != nil {
			v.translationRefreshNodes()
		}
		v.setStatus("Cleared API key for " + TranslationProviderShortName(prov))
	})
	v.translationAPIKeyBox = makeFieldRow("API Key (OS Keyring):", container.NewBorder(nil, nil, nil, clearKeyBtn, v.translationAPIKeyEntry))

	v.translationConfigDrawer = container.NewVBox(
		widget.NewSeparator(),
		configHeaderRow,
		limitBannerRow,
		linksRow,
		widget.NewSeparator(),
		v.translationEmailBox,
		v.translationEndpointBox,
		v.translationModelBox,
		v.translationAPIKeyBox,
	)

	v.translationTestEntry = NewScrollPassEntry()
	v.translationTestEntry.SetPlaceHolder("Enter foreign text (single or multi-sentence) to test...")
	v.translationTestEntry.SetText("Hola amigos, este directo está increíble hoy!")

	v.translationTestResultLbl = widget.NewLabel("")
	v.translationTestResultLbl.Wrapping = fyne.TextWrapWord

	v.translationTestBtn = widget.NewButtonWithIcon("Test Translation Chain", theme.MediaPlayIcon(), func() {
		sample := strings.TrimSpace(v.translationTestEntry.GetText())
		if sample == "" {
			sample = "Hola amigos, este directo está increíble hoy!"
		}
		curCfg := v.currentConfig()
		targetLang := config.NormalizeTranslationTargetLang(curCfg.Translation.TargetLang)
		targetName := translate.LanguageName(targetLang)
		detectedISO := translate.DetectSourceLangWithOptions(sample, translate.DetectOptions{
			TargetLang:    targetLang,
			MinConfidence: curCfg.Translation.MinConfidence,
			IgnorePhrases: curCfg.Translation.IgnorePhrases,
		})
		detectedName := translate.LanguageName(detectedISO)
		targetProv := v.translationSelectedNode

		v.translationTestBtn.Disable()
		v.translationTestResultLbl.SetText(fmt.Sprintf("Detected Language: %s (%s) → Translating to %s (%s)...", detectedName, detectedISO, targetName, targetLang))

		sess := v.session
		prov := v.selectedTranslationProvider()
		entry := v.providerEntryFor(prov)
		apiKey := ""
		if v.translationAPIKeyEntry != nil {
			apiKey = strings.TrimSpace(v.translationAPIKeyEntry.GetText())
		}
		ignorePhrases := slices.Clone(curCfg.Translation.IgnorePhrases)
		inputSample := sample
		v.ensureTasks().RunLatest("test_translation", func(ctx context.Context) UIEvent {
			var res translate.Result
			var elapsedStr string
			var err error
			if sess != nil {
				r, dur, e := sess.TestTranslationForProvider(ctx, targetProv, inputSample)
				res = r
				elapsedStr = fmt.Sprintf("%dms", dur.Milliseconds())
				err = e
			} else {
				svc := translate.NewService()
				r, e := svc.TranslateChain(ctx, inputSample, targetLang, detectedISO, config.TranslationRoutingPriority, []translate.Options{
					{
						Provider:      prov,
						TargetLang:    targetLang,
						SourceLang:    detectedISO,
						ContactEmail:  entry.ContactEmail,
						EndpointURL:   entry.EndpointURL,
						Model:         entry.Model,
						APIKey:        apiKey,
						IgnorePhrases: ignorePhrases,
					},
				})
				res = r
				elapsedStr = "ok"
				err = e
			}
			return uiPostEvent{fn: func() {
				if v.closed.Load() {
					return
				}
				v.translationTestBtn.Enable()
				if v.translationRefreshNodes != nil {
					v.translationRefreshNodes()
				}
				if v.translationRefreshCacheStats != nil {
					v.translationRefreshCacheStats()
				}
				if err != nil {
					msg := fmt.Sprintf("Warning: Input — %s (%s): %q\nError: %v", detectedName, detectedISO, inputSample, err)
					v.translationTestResultLbl.SetText(msg)
					v.setStatus("Warning: Translation test failed: " + err.Error())
					return
				}
				outMsg := FormatTestTranslationOutput(inputSample, detectedName, detectedISO, targetName, targetLang, elapsedStr, res)
				v.translationTestResultLbl.SetText(outMsg)
				v.setStatus("Translation test complete.")
			}}
		})
	})

	testRow := makeFieldRow("Test Sample Phrase:", container.NewBorder(nil, nil, nil, v.translationTestBtn, v.translationTestEntry))
	v.translationTestBtn.Importance = widget.HighImportance

	v.syncTranslationProviderFields()
	v.translationRefreshNodes()

	targetCode := config.NormalizeTranslationTargetLang(cfg.Translation.TargetLang)
	openTargetBtn := widget.NewButton(fmt.Sprintf("Target: %s →", translate.LanguageName(targetCode)), func() {
		if v.translationPanel != nil {
			v.translationPanel.ScrollTo(1)
		}
	})
	openTargetBtn.Importance = widget.MediumImportance

	providerCard := NewSectionCard(
		"Shared Translation Service (Providers, Failover & Cache)",
		"Shared by both Chat Translation and Voice Subtitles — click 'Configure' on any provider to edit API keys or local endpoints",
		container.NewVBox(
			NewSubsectionHeader("Routing & Provider Chain"),
			routingHeader,
			container.NewThemeOverride(v.translationChainDesc, sharedMutedTextTheme),
			v.translationNodesBox,
			v.translationNodeHoverLbl,
			v.translationConfigDrawer,
			NewSubsectionHeader("Cache & Diagnostics"),
			cacheRow,
			testRow,
			v.translationTestResultLbl,
		),
	)
	providerCard.SetHeaderRight(openTargetBtn)

	v.syncChatTranslationCardsVisibility()

	v.translationPanel = newPagedSectionPanel([]panelSection{
		{Label: "Providers & Cache", Target: container.NewVBox(v.buildRemoteModeBanner("translate"), providerCard)},
		{Label: "Target Language", Target: v.chatTranslationLangCard},
	})
	return container.NewStack(v.translationPanel.Root(), v.translationTooltipLayer)
}

func (v *SettingsView) syncChatTranslationCardsVisibility() {
	if v.chatTranslationLangCard != nil {
		if v.translationEnabled {
			v.chatTranslationLangCard.Show()
		} else {
			v.chatTranslationLangCard.Hide()
		}
	}
	if v.chatTranslationChimeCard != nil {
		if v.translationEnabled {
			v.chatTranslationChimeCard.Show()
		} else {
			v.chatTranslationChimeCard.Hide()
		}
	}
	if v.translationScrollBody != nil {
		v.translationScrollBody.Refresh()
	}
	if v.translationPanel != nil {
		v.translationPanel.SyncVisibility()
	}
	v.settingsSearchDirty = true
}

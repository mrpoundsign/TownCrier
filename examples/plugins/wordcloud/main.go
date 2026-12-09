package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"

	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk/ui"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

const (
	cloudWidth  = 960.0
	cloudHeight = 560.0
)

var (
	urlRe     = regexp.MustCompile(`https?://\S+`)
	mentionRe = regexp.MustCompile(`(?:^|\s)@\S+`)
	wordRe    = regexp.MustCompile(`[a-zA-Z0-9_']+`)
)

var defaultBots = map[string]bool{
	"octothorpebot": true, "streamelements": true, "sery_bot": true,
	"nightbot": true, "streamlabs": true, "fossabot": true,
	"moobot": true, "wizebot": true, "soundalerts": true,
	"botrix": true, "kickbot": true,
}

var stopwords = map[string]bool{
	"the": true, "be": true, "to": true, "of": true, "and": true, "a": true,
	"in": true, "that": true, "have": true, "it": true, "for": true, "not": true,
	"on": true, "with": true, "he": true, "as": true, "you": true, "do": true,
	"at": true, "this": true, "but": true, "his": true, "by": true, "from": true,
	"they": true, "we": true, "say": true, "her": true, "she": true, "or": true,
	"an": true, "will": true, "my": true, "one": true, "all": true, "would": true,
	"there": true, "their": true, "what": true, "so": true, "up": true, "out": true,
	"if": true, "about": true, "who": true, "get": true, "which": true, "go": true,
	"me": true, "when": true, "make": true, "can": true, "like": true, "time": true,
	"no": true, "just": true, "him": true, "know": true, "take": true, "into": true,
	"year": true, "your": true, "good": true, "some": true, "could": true, "them": true,
	"see": true, "other": true, "than": true, "then": true, "now": true, "look": true,
	"only": true, "come": true, "its": true, "over": true, "think": true, "also": true,
	"back": true, "after": true, "use": true, "two": true, "how": true, "our": true,
	"work": true, "first": true, "well": true, "way": true, "even": true, "new": true,
	"want": true, "because": true, "any": true, "these": true, "give": true, "day": true,
	"most": true, "is": true, "are": true, "was": true, "were": true, "been": true,
	"being": true, "has": true, "had": true, "did": true, "does": true, "doing": true,
	"am": true, "im": true, "i'm": true, "it's": true, "don't": true, "dont": true,
	"can't": true, "cant": true, "won't": true, "wont": true, "didn't": true,
	"didnt": true, "isn't": true, "isnt": true, "you're": true, "youre": true,
	"that's": true, "thats": true, "there's": true, "here": true, "where": true,
	"why": true, "very": true, "too": true, "more": true, "much": true, "many": true,
	"such": true, "own": true, "same": true, "still": true, "should": true, "got": true,
	"really": true, "right": true, "yeah": true, "yes": true, "nah": true, "nope": true,
	"ok": true, "okay": true, "oh": true, "ah": true, "um": true, "uh": true,
	"lol": true, "lmao": true, "haha": true, "hahaha": true, "xd": true, "tho": true,
	"though": true, "gonna": true, "wanna": true, "gotta": true, "kinda": true,
	"sorta": true, "thing": true, "things": true, "something": true, "anything": true,
	"everything": true, "nothing": true, "someone": true, "anyone": true, "everyone": true,
	"maybe": true, "actually": true, "literally": true, "pretty": true, "super": true,
	"probably": true, "definitely": true,
}

var (
	fontOnce   sync.Once
	parsedFont *opentype.Font
	faceMu     sync.Mutex
	faceCache  = make(map[int]font.Face)
)

func getFontFace(size int) font.Face {
	fontOnce.Do(func() {
		f, err := opentype.Parse(gobold.TTF)
		if err == nil {
			parsedFont = f
		}
	})
	if parsedFont == nil {
		return nil
	}
	faceMu.Lock()
	defer faceMu.Unlock()
	if face, ok := faceCache[size]; ok {
		return face
	}
	face, err := opentype.NewFace(parsedFont, &opentype.FaceOptions{
		Size:    float64(size),
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		return nil
	}
	faceCache[size] = face
	return face
}

type wordEntry struct {
	Count    int
	LastSeen time.Time
}

type placedWord struct {
	Word    string  `json:"word"`
	Count   int     `json:"count"`
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	Size    int     `json:"size"`
	Weight  string  `json:"weight"`
	Color   string  `json:"color"`
	Opacity float64 `json:"opacity"`
}

type overlayPayload struct {
	Width         float64      `json:"width"`
	Height        float64      `json:"height"`
	TotalMessages int          `json:"total_messages"`
	UniqueWords   int          `json:"unique_words"`
	Words         []placedWord `json:"words"`
}

type svgBox struct {
	x, y, w, h float64
}

type filterOptions struct {
	IgnoreBots        bool
	IgnoreBroadcaster bool
	IgnoreEmotes      bool
	IgnoreBotCommands bool
	IgnoreMentions    bool
	IgnoredUsers      string
	IgnoredWords      string
	FadeSeconds       int
	MaxWords          int
}

type tcFilterLists struct {
	IgnoredPrefixes     []string
	BotCommandTriggers  []string
	CustomBots          map[string]bool
	BroadcasterAccounts map[string]bool
}

type wordCloudPlugin struct {
	pluginsdk.BasePlugin
	host *pluginsdk.Host

	mu            sync.Mutex
	words         map[string]*wordEntry
	totalMessages int
	opts          filterOptions
	tcConfig      tcFilterLists
	lastSaved     string
	rev           uint64

	lastLiveRender time.Time
	lastLivePNG    []byte

	selectedTab     string
	sessionOptions  []string
	sessionLabelIDs map[string]int64
	selectedSession string
	searchPlatform  string
	searchUser      string
	searchText      string
	searchSummary   string
	lastSearchSVG   []byte
	lastSearchPNG   []byte
}

func (p *wordCloudPlugin) Manifest() *pluginv1.Manifest {
	return &pluginv1.Manifest{
		Uuid:                 "com.github.mrpoundsign.wordcloud",
		Name:                 "Chat Word Cloud",
		Version:              "1.0.0",
		Author:               "mrpoundsign",
		Description:          "Live session chat word cloud with fading SVG OBS overlay, live preview, and historical log search.",
		MinTowncrierVersion:  "0.5.0-beta2",
		ApiVersion:           &pluginv1.ProtocolVersion{Major: 1, Minor: 4, Patch: 0, MinHostMinor: 4},
		RequiredCapabilities: []string{"core.v1", "events.v1", "eventlog.v1", "exports.v1", "ui.v1", "overlay.v1", "overlay.routes.v1", "overlay.widgets.v1", "kv.v1"},
		SubscribedEvents:     []string{"message", "stream_offline"},
		Permissions: &pluginv1.Permissions{
			UiViews:          true,
			OverlayBroadcast: true,
			KvStorage:        true,
			ReadEvents:       true,
		},
		Views: []*pluginv1.ViewDescriptor{
			{Id: "main", Title: "Word Cloud", IconName: "cloud", Placement: pluginv1.ViewPlacement_VIEW_PLACEMENT_MAIN_TAB},
		},
		OverlayWidgets: []*pluginv1.OverlayWidgetDescriptor{
			{
				Id:          "wordcloud",
				Name:        "Chat Word Cloud",
				Description: "Live fading SVG chat word cloud overlay",
				IconName:    "cloud",
				EntryAsset:  "index.html",
				DefaultX:    0.05,
				DefaultY:    0.55,
				DefaultW:    0.40,
				DefaultH:    0.40,
			},
		},
		GlobalSettingsSchema: []*pluginv1.SettingField{
			{Key: "ignore_bots", Label: "Ignore Bots", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL, Section: "Filters", DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_BoolVal{BoolVal: true}}},
			{Key: "ignore_broadcaster", Label: "Ignore Broadcaster", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL, Section: "Filters", DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_BoolVal{BoolVal: true}}},
			{Key: "ignore_emotes", Label: "Ignore Emotes", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL, Section: "Filters", DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_BoolVal{BoolVal: true}}},
			{Key: "ignore_bot_commands", Label: "Ignore Bot Commands (TownCrier Config)", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL, Section: "Filters", DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_BoolVal{BoolVal: true}}},
			{Key: "ignore_mentions", Label: "Ignore @mentions", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL, Section: "Filters", DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_BoolVal{BoolVal: true}}},
			{Key: "ignored_users", Label: "Ignored Users (comma-separated)", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_TEXT, Section: "Filters", DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_StringVal{StringVal: ""}}},
			{Key: "ignored_words", Label: "Ignored Words (comma-separated)", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_TEXT, Section: "Filters", DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_StringVal{StringVal: "test"}}},
			{Key: "fade_seconds", Label: "Overlay Fade Window (seconds)", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_NUMBER, Section: "Display", DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_NumberVal{NumberVal: 180}}, MinValue: 15, MaxValue: 3600, Step: 15},
			{Key: "max_words", Label: "Max Words", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_NUMBER, Section: "Display", DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_NumberVal{NumberVal: 100}}, MinValue: 10, MaxValue: 250, Step: 10},
		},
	}
}

func (p *wordCloudPlugin) Init(h *pluginsdk.Host) error {
	p.mu.Lock()
	p.host = h
	p.words = make(map[string]*wordEntry)
	p.opts = filterOptions{
		IgnoreBots:        true,
		IgnoreBroadcaster: true,
		IgnoreEmotes:      true,
		IgnoreBotCommands: true,
		IgnoreMentions:    true,
		IgnoredWords:      "test",
		FadeSeconds:       180,
		MaxWords:          100,
	}
	p.rev = 1
	p.selectedTab = "live"
	p.sessionOptions = []string{"All Sessions"}
	p.sessionLabelIDs = map[string]int64{"All Sessions": 0}
	p.selectedSession = "All Sessions"
	p.searchPlatform = "All"
	p.searchSummary = "Pick filters and click Generate Word Cloud to query TownCrier's event log."
	p.mu.Unlock()

	if h != nil {
		if settings, err := h.GetGlobalSettings(); err == nil && settings != nil {
			p.applySettings(settings)
		}
		p.refreshTCConfig()
	}
	return nil
}

func (p *wordCloudPlugin) OnGlobalSettings(settings *pluginv1.SettingsMap) error {
	p.applySettings(settings)
	return nil
}

func (p *wordCloudPlugin) applySettings(settings *pluginv1.SettingsMap) {
	if settings == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.opts.IgnoreBots = pluginsdk.GetSettingBool(settings, "ignore_bots", p.opts.IgnoreBots)
	p.opts.IgnoreBroadcaster = pluginsdk.GetSettingBool(settings, "ignore_broadcaster", p.opts.IgnoreBroadcaster)
	p.opts.IgnoreEmotes = pluginsdk.GetSettingBool(settings, "ignore_emotes", p.opts.IgnoreEmotes)
	p.opts.IgnoreBotCommands = pluginsdk.GetSettingBool(settings, "ignore_bot_commands", p.opts.IgnoreBotCommands)
	p.opts.IgnoreMentions = pluginsdk.GetSettingBool(settings, "ignore_mentions", p.opts.IgnoreMentions)
	p.opts.IgnoredUsers = pluginsdk.GetSettingString(settings, "ignored_users", p.opts.IgnoredUsers)
	p.opts.IgnoredWords = pluginsdk.GetSettingString(settings, "ignored_words", p.opts.IgnoredWords)
	p.opts.FadeSeconds = max(15, int(pluginsdk.GetSettingNumber(settings, "fade_seconds", float64(p.opts.FadeSeconds))))
	p.opts.MaxWords = min(250, max(10, int(pluginsdk.GetSettingNumber(settings, "max_words", float64(p.opts.MaxWords)))))
}

func (p *wordCloudPlugin) refreshTCConfig() {
	p.mu.Lock()
	host := p.host
	p.mu.Unlock()
	if host == nil {
		return
	}
	resp, err := host.GetChatFilterConfig()
	if err != nil || resp == nil {
		return
	}
	customBots := make(map[string]bool)
	for _, b := range resp.GetCustomBots() {
		if k := strings.ToLower(strings.TrimSpace(b)); k != "" {
			customBots[k] = true
		}
	}
	broadcasters := make(map[string]bool)
	for _, b := range resp.GetBroadcasterAccounts() {
		if k := strings.ToLower(strings.TrimSpace(b)); k != "" {
			broadcasters[k] = true
		}
	}
	p.mu.Lock()
	p.tcConfig = tcFilterLists{
		IgnoredPrefixes:     slices.Clone(resp.GetIgnoredPrefixes()),
		BotCommandTriggers:  slices.Clone(resp.GetBotCommandTriggers()),
		CustomBots:          customBots,
		BroadcasterAccounts: broadcasters,
	}
	p.mu.Unlock()
}

func (p *wordCloudPlugin) Shutdown() error {
	p.saveSnapshot()
	return nil
}

func (p *wordCloudPlugin) OnEvent(ev *pluginv1.StreamEvent) error {
	if ev == nil {
		return nil
	}
	if ev.GetKind() == "stream_offline" {
		p.saveSnapshot()
		p.mu.Lock()
		host := p.host
		base := p.rev
		p.rev++
		next := p.rev
		lbl := p.savedText()
		p.mu.Unlock()
		if host != nil {
			_ = host.SendUIPatch(ui.PatchBatch("main", base, next, ui.SetText("saved_lbl", lbl)))
		}
		return nil
	}
	if ev.GetKind() != "message" {
		return nil
	}

	user := normalizedUser(ev.GetUserName(), ev.GetDisplayName())

	p.mu.Lock()
	opts := p.opts
	tcCfg := p.tcConfig
	if shouldSkipMessage(user, ev.GetChannel(), ev.GetText(), "", ev.GetIsBotSignal(), opts, tcCfg) {
		p.mu.Unlock()
		return nil
	}

	words := extractFilteredWords(ev.GetText(), ev.GetEmoteSpans(), opts)
	if len(words) == 0 {
		p.mu.Unlock()
		return nil
	}

	now := time.Now()
	for _, wl := range words {
		entry, ok := p.words[wl]
		if !ok {
			entry = &wordEntry{}
			p.words[wl] = entry
		}
		entry.Count++
		entry.LastSeen = now
	}
	p.totalMessages++

	shouldPushPreview := now.Sub(p.lastLiveRender) >= time.Second
	var host *pluginsdk.Host
	var batch *pluginv1.UIPatchBatch
	if shouldPushPreview {
		p.lastLiveRender = now
		p.refreshLivePreviewLocked(now)
		base := p.rev
		p.rev++
		next := p.rev
		host = p.host
		batch = ui.PatchBatch("main", base, next,
			ui.SetText("stats_lbl", p.statsText()),
			ui.ReplaceNode("live_preview", p.buildLivePreviewNode()),
		)
	}
	p.mu.Unlock()

	if host != nil && batch != nil {
		_ = host.SendUIPatch(batch)
	}
	return nil
}

func (p *wordCloudPlugin) RenderView(viewID string) (*pluginv1.UISnapshot, error) {
	p.refreshSessions()
	p.refreshTCConfig()

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rev == 0 {
		p.rev = 1
	}
	if len(p.words) > 0 {
		p.refreshLivePreviewLocked(time.Now())
	}
	return ui.Snapshot(viewID, p.rev, p.buildUI()), nil
}

func (p *wordCloudPlugin) OnUIEvent(ev *pluginv1.UIEvent) (*pluginv1.UIPatchBatch, error) {
	var ops []*pluginv1.UIPatchOp

	switch ev.GetNodeId() {
	case "wc_tabs":
		if ev.GetStringValue() != "" {
			p.mu.Lock()
			p.selectedTab = ev.GetStringValue()
			p.mu.Unlock()
		}
	case "save_live_as_btn":
		p.mu.Lock()
		svg, _ := p.buildLiveWordCloudArtifactsLocked(time.Now())
		p.mu.Unlock()
		if len(svg) == 0 {
			ops = append(ops, ui.Toast("No live session words yet", pluginv1.SemanticTone_TONE_WARNING))
		} else {
			ts := time.Now().Format("20060102-150405")
			ops = append(ops, ui.SaveFile("wordcloud-session-"+ts+".svg", svg, "image/svg+xml"))
		}
	case "save_live_png_btn":
		p.mu.Lock()
		_, pngBytes := p.buildLiveWordCloudArtifactsLocked(time.Now())
		p.mu.Unlock()
		if len(pngBytes) == 0 {
			ops = append(ops, ui.Toast("No live session words yet", pluginv1.SemanticTone_TONE_WARNING))
		} else {
			ts := time.Now().Format("20060102-150405")
			ops = append(ops, ui.SaveFile("wordcloud-session-"+ts+".png", pngBytes, "image/png"))
		}
	case "save_btn":
		p.saveSnapshot()
		p.mu.Lock()
		lbl := p.savedText()
		last := p.lastSaved
		p.mu.Unlock()
		if last != "" {
			ops = append(ops, ui.SetText("saved_lbl", lbl), ui.Toast("Exported to "+last, pluginv1.SemanticTone_TONE_SUCCESS))
		} else {
			ops = append(ops, ui.Toast("No live session words yet", pluginv1.SemanticTone_TONE_WARNING))
		}
	case "reset_btn":
		p.mu.Lock()
		p.words = make(map[string]*wordEntry)
		p.totalMessages = 0
		p.lastLivePNG = nil
		ops = append(ops,
			ui.SetText("stats_lbl", p.statsText()),
			ui.ReplaceNode("live_preview", p.buildLivePreviewNode()),
		)
		p.mu.Unlock()

	case "opt_bots":
		p.mu.Lock()
		p.opts.IgnoreBots = ev.GetBoolValue()
		p.mu.Unlock()
	case "opt_broadcaster":
		p.mu.Lock()
		p.opts.IgnoreBroadcaster = ev.GetBoolValue()
		p.mu.Unlock()
	case "opt_emotes":
		p.mu.Lock()
		p.opts.IgnoreEmotes = ev.GetBoolValue()
		p.mu.Unlock()
	case "opt_commands":
		p.mu.Lock()
		p.opts.IgnoreBotCommands = ev.GetBoolValue()
		p.mu.Unlock()
	case "opt_mentions":
		p.mu.Lock()
		p.opts.IgnoreMentions = ev.GetBoolValue()
		p.mu.Unlock()
	case "opt_users":
		p.mu.Lock()
		p.opts.IgnoredUsers = ev.GetStringValue()
		p.mu.Unlock()
	case "opt_words":
		p.mu.Lock()
		p.opts.IgnoredWords = ev.GetStringValue()
		p.mu.Unlock()
	case "opt_fade":
		if n, err := strconv.Atoi(strings.TrimSpace(ev.GetStringValue())); err == nil {
			p.mu.Lock()
			p.opts.FadeSeconds = max(15, min(3600, n))
			p.mu.Unlock()
		}
	case "opt_max_words":
		if n, err := strconv.Atoi(strings.TrimSpace(ev.GetStringValue())); err == nil {
			p.mu.Lock()
			p.opts.MaxWords = max(10, min(250, n))
			p.mu.Unlock()
		}
	case "refresh_tc_btn":
		p.refreshTCConfig()
		p.mu.Lock()
		ops = append(ops,
			ui.SetText("tc_cfg_lbl", p.tcConfigSummary()),
			ui.Toast("Synced bot commands & accounts from TownCrier config", pluginv1.SemanticTone_TONE_ACCENT),
		)
		p.mu.Unlock()
	case "save_opts_btn":
		p.saveOptions()
		p.mu.Lock()
		p.refreshLivePreviewLocked(time.Now())
		ops = append(ops,
			ui.SetText("stats_lbl", p.statsText()),
			ui.ReplaceNode("live_preview", p.buildLivePreviewNode()),
			ui.Toast("Word Cloud options saved", pluginv1.SemanticTone_TONE_SUCCESS),
		)
		p.mu.Unlock()

	case "refresh_sessions_btn":
		p.refreshSessions()
		p.mu.Lock()
		ops = append(ops,
			ui.SetOptions("search_session_sel", p.sessionOptions),
			ui.SetValue("search_session_sel", p.selectedSession),
			ui.Toast(fmt.Sprintf("Loaded %d sessions", max(0, len(p.sessionOptions)-1)), pluginv1.SemanticTone_TONE_ACCENT),
		)
		p.mu.Unlock()
	case "search_session_sel":
		p.mu.Lock()
		if val := ev.GetStringValue(); val != "" {
			p.selectedSession = val
		}
		p.mu.Unlock()
	case "search_platform_sel":
		p.mu.Lock()
		if val := ev.GetStringValue(); val != "" {
			p.searchPlatform = val
		}
		p.mu.Unlock()
	case "search_user_input":
		p.mu.Lock()
		p.searchUser = ev.GetStringValue()
		p.mu.Unlock()
	case "search_text_input":
		p.mu.Lock()
		p.searchText = ev.GetStringValue()
		p.mu.Unlock()
	case "generate_cloud_btn":
		ops = append(ops, p.generateSearchCloudOps()...)
	case "save_search_btn":
		ops = append(ops, p.saveSearchCloudOps(false)...)
	case "save_search_png_btn":
		ops = append(ops, p.saveSearchCloudOps(true)...)
	}

	p.mu.Lock()
	base := p.rev
	p.rev++
	next := p.rev
	if len(ops) == 0 {
		ops = append(ops, ui.SetText("stats_lbl", p.statsText()))
	}
	batch := ui.PatchBatch("main", base, next, ops...)
	host := p.host
	p.mu.Unlock()

	if host != nil {
		_ = host.SendUIPatch(batch)
	}
	return batch, nil
}

func (p *wordCloudPlugin) saveOptions() {
	p.mu.Lock()
	host := p.host
	opts := p.opts
	p.mu.Unlock()
	if host == nil {
		return
	}
	m := pluginsdk.EnsureSettingsMap(nil)
	pluginsdk.SetSettingBool(m, "ignore_bots", opts.IgnoreBots)
	pluginsdk.SetSettingBool(m, "ignore_broadcaster", opts.IgnoreBroadcaster)
	pluginsdk.SetSettingBool(m, "ignore_emotes", opts.IgnoreEmotes)
	pluginsdk.SetSettingBool(m, "ignore_bot_commands", opts.IgnoreBotCommands)
	pluginsdk.SetSettingBool(m, "ignore_mentions", opts.IgnoreMentions)
	pluginsdk.SetSettingString(m, "ignored_users", opts.IgnoredUsers)
	pluginsdk.SetSettingString(m, "ignored_words", opts.IgnoredWords)
	pluginsdk.SetSettingNumber(m, "fade_seconds", float64(opts.FadeSeconds))
	pluginsdk.SetSettingNumber(m, "max_words", float64(opts.MaxWords))
	_ = host.SaveGlobalSettings(m)
}

func (p *wordCloudPlugin) buildUI() *pluginv1.UINode {
	liveTab := ui.Tab("live", "Live Session", "cloud",
		ui.VBox("live_root",
			ui.Text("stats_lbl", p.statsText(), ui.WithBold()),
			ui.HBox("live_actions",
				ui.Button("save_live_as_btn", "Save SVG As...", ui.WithImportance(pluginv1.ButtonImportance_BUTTON_IMPORTANCE_HIGH)),
				ui.Button("save_live_png_btn", "Save PNG As..."),
				ui.Button("save_btn", "Auto-Save to Exports"),
				ui.Button("reset_btn", "Reset Session"),
			),
			ui.Text("saved_lbl", p.savedText(), ui.WithTone(pluginv1.SemanticTone_TONE_MUTED)),
			p.buildLivePreviewNode(),
		),
	)

	searchTab := ui.Tab("search", "Log Search", "search",
		ui.VBox("search_root",
			ui.Grid("search_filters_grid", 2,
				ui.HBox("search_sess_row",
					ui.Select("search_session_sel", p.sessionOptions, p.selectedSession),
					ui.Button("refresh_sessions_btn", "Refresh"),
				),
				ui.Select("search_platform_sel", []string{"All", "twitch", "youtube", "kick", "tiktok"}, p.searchPlatform),
				ui.TextInput("search_user_input", ui.WithPlaceholder("Filter by username..."), ui.WithValue(p.searchUser)),
				ui.TextInput("search_text_input", ui.WithPlaceholder("Filter by message text..."), ui.WithValue(p.searchText)),
			),
			ui.HBox("search_actions",
				ui.Button("generate_cloud_btn", "Generate Word Cloud", ui.WithImportance(pluginv1.ButtonImportance_BUTTON_IMPORTANCE_HIGH)),
				ui.Button("save_search_btn", "Save SVG As..."),
				ui.Button("save_search_png_btn", "Save PNG As..."),
			),
			ui.Text("search_summary_lbl", p.searchSummary, ui.WithTone(pluginv1.SemanticTone_TONE_MUTED)),
			p.buildSearchPreviewNode(),
		),
	)

	optionsTab := ui.Tab("options", "Options", "settings",
		ui.Scroll("options_scroll",
			ui.VBox("options_root",
				ui.Card("opt_filters_card", "Chat Filters", "Applied to both Live Session capture and Log Search generation.",
					ui.VBox("opt_filters_box",
						ui.Grid("opt_checks_grid", 2,
							ui.Checkbox("opt_bots", "Ignore Bots", p.opts.IgnoreBots),
							ui.Checkbox("opt_broadcaster", "Ignore Broadcaster", p.opts.IgnoreBroadcaster),
							ui.Checkbox("opt_emotes", "Ignore Emotes", p.opts.IgnoreEmotes),
							ui.Checkbox("opt_commands", "Ignore Bot Commands (TownCrier Config)", p.opts.IgnoreBotCommands),
							ui.Checkbox("opt_mentions", "Ignore @mentions", p.opts.IgnoreMentions),
						),
						ui.Text("tc_cfg_lbl", p.tcConfigSummary(), ui.WithWrap(), ui.WithTone(pluginv1.SemanticTone_TONE_MUTED)),
						ui.HBox("opt_tc_row",
							ui.Button("refresh_tc_btn", "Sync TownCrier Config"),
						),
						ui.Separator("opt_sep1"),
						ui.Text("opt_users_lbl", "Ignored Users (comma-separated)"),
						ui.TextInput("opt_users", ui.WithPlaceholder("e.g. user1, user2"), ui.WithValue(p.opts.IgnoredUsers)),
						ui.Text("opt_words_lbl", "Ignored Words (comma-separated)"),
						ui.TextInput("opt_words", ui.WithPlaceholder("e.g. test, testing"), ui.WithValue(p.opts.IgnoredWords)),
					),
				),
				ui.Card("opt_display_card", "Display & Overlay", "Controls fade window on the live SVG overlay and word count limit.",
					ui.Grid("opt_num_grid", 2,
						ui.VBox("opt_fade_box",
							ui.Text("opt_fade_lbl", "Overlay Fade Window (seconds)"),
							ui.TextInput("opt_fade", ui.WithValue(strconv.Itoa(p.opts.FadeSeconds))),
						),
						ui.VBox("opt_max_box",
							ui.Text("opt_max_lbl", "Max Words (10–250)"),
							ui.TextInput("opt_max_words", ui.WithValue(strconv.Itoa(p.opts.MaxWords))),
						),
					),
				),
				ui.HBox("opt_save_row",
					ui.Button("save_opts_btn", "Save Options", ui.WithImportance(pluginv1.ButtonImportance_BUTTON_IMPORTANCE_HIGH)),
				),
			),
		),
	)

	return ui.Tabs("wc_tabs", p.selectedTab, liveTab, searchTab, optionsTab)
}

func (p *wordCloudPlugin) buildLivePreviewNode() *pluginv1.UINode {
	if len(p.lastLivePNG) == 0 {
		return ui.VBox("live_preview",
			ui.EmptyState("live_empty", "Waiting for chat messages", "Words appear here live as chat rolls in, and on the /overlay SVG widget.", "cloud", "", ""),
		)
	}
	return ui.VBox("live_preview",
		ui.ImageBytes("live_img", p.lastLivePNG, 760, 400, ui.WithFillMode(pluginv1.ImageFillMode_IMAGE_FILL_CONTAIN)),
	)
}

func (p *wordCloudPlugin) buildSearchPreviewNode() *pluginv1.UINode {
	if len(p.lastSearchPNG) == 0 {
		return ui.VBox("search_preview",
			ui.EmptyState("search_empty", "No word cloud generated yet", "Choose a session or filter above and click Generate Word Cloud.", "cloud", "", ""),
		)
	}
	return ui.VBox("search_preview",
		ui.ImageBytes("search_img", p.lastSearchPNG, 760, 420, ui.WithFillMode(pluginv1.ImageFillMode_IMAGE_FILL_CONTAIN)),
	)
}

func (p *wordCloudPlugin) refreshSessions() {
	p.mu.Lock()
	host := p.host
	p.mu.Unlock()
	if host == nil {
		return
	}
	resp, err := host.ListSessions(50)
	if err != nil || resp == nil {
		return
	}

	opts := []string{"All Sessions"}
	labelIDs := map[string]int64{"All Sessions": 0}
	for _, s := range resp.GetSessions() {
		started := time.UnixMilli(s.GetStartedAtUnixMs()).Local().Format("2006-01-02 15:04")
		plat := strings.Join(s.GetPlatforms(), "/")
		if plat == "" {
			plat = "stream"
		}
		label := fmt.Sprintf("#%d · %s (%s)", s.GetId(), started, plat)
		opts = append(opts, label)
		labelIDs[label] = s.GetId()
	}

	p.mu.Lock()
	p.sessionOptions = opts
	p.sessionLabelIDs = labelIDs
	if _, ok := labelIDs[p.selectedSession]; !ok {
		p.selectedSession = "All Sessions"
	}
	p.mu.Unlock()
}

func (p *wordCloudPlugin) generateSearchCloudOps() []*pluginv1.UIPatchOp {
	p.refreshTCConfig()

	p.mu.Lock()
	host := p.host
	sessID := p.sessionLabelIDs[p.selectedSession]
	plat := p.searchPlatform
	if plat == "All" {
		plat = ""
	}
	userQuery := strings.TrimSpace(p.searchUser)
	textQuery := strings.TrimSpace(p.searchText)
	opts := p.opts
	tcCfg := p.tcConfig
	p.mu.Unlock()

	if host == nil {
		return []*pluginv1.UIPatchOp{ui.Toast("Host unavailable", pluginv1.SemanticTone_TONE_DANGER)}
	}

	const pageSize uint32 = 2000
	counts := make(map[string]int)
	msgCount := 0
	var totalMatched int32
	var offset uint32

	for {
		resp, err := host.QueryEventLogs(&pluginv1.QueryEventLogsRequest{
			SessionId:  sessID,
			Platform:   plat,
			KindFilter: "message",
			UserQuery:  userQuery,
			TextQuery:  textQuery,
			HideBots:   opts.IgnoreBots,
			Limit:      pageSize,
			Offset:     offset,
		})
		if err != nil {
			return []*pluginv1.UIPatchOp{ui.Toast("Query failed: "+err.Error(), pluginv1.SemanticTone_TONE_DANGER)}
		}
		totalMatched = resp.GetTotalCount()
		entries := resp.GetEntries()
		msgCount += accumulateEntryWords(entries, counts, opts, tcCfg)

		if !resp.GetHasMore() || len(entries) == 0 {
			break
		}
		next := resp.GetNextOffset()
		if next <= offset {
			break
		}
		offset = next
	}

	placed := computeWordCloudLayout(counts, nil, time.Time{}, 0, false, opts.MaxWords, cloudWidth, cloudHeight)
	header := fmt.Sprintf("Chat Word Cloud (%d messages · %d unique words)", msgCount, len(counts))
	svgBytes := renderWordCloudSVG(placed, header, cloudWidth, cloudHeight)
	pngBytes := renderWordCloudPNG(placed, header, int(cloudWidth), int(cloudHeight))
	summary := fmt.Sprintf("Matched %d log entries · %d filtered messages · %d unique words", totalMatched, msgCount, len(counts))

	p.mu.Lock()
	p.searchSummary = summary
	p.lastSearchSVG = svgBytes
	p.lastSearchPNG = pngBytes
	preview := p.buildSearchPreviewNode()
	p.mu.Unlock()

	if len(counts) == 0 {
		return []*pluginv1.UIPatchOp{
			ui.SetText("search_summary_lbl", summary),
			ui.ReplaceNode("search_preview", preview),
			ui.Toast("No chat words matched the current filters", pluginv1.SemanticTone_TONE_WARNING),
		}
	}
	return []*pluginv1.UIPatchOp{
		ui.SetText("search_summary_lbl", summary),
		ui.ReplaceNode("search_preview", preview),
	}
}

func (p *wordCloudPlugin) saveSearchCloudOps(asPNG bool) []*pluginv1.UIPatchOp {
	p.mu.Lock()
	svg := p.lastSearchSVG
	pngBytes := p.lastSearchPNG
	p.mu.Unlock()

	ts := time.Now().Format("20060102-150405")
	if asPNG {
		if len(pngBytes) == 0 {
			return []*pluginv1.UIPatchOp{ui.Toast("Generate a word cloud first", pluginv1.SemanticTone_TONE_WARNING)}
		}
		return []*pluginv1.UIPatchOp{ui.SaveFile("wordcloud-search-"+ts+".png", pngBytes, "image/png")}
	}
	if len(svg) == 0 {
		return []*pluginv1.UIPatchOp{ui.Toast("Generate a word cloud first", pluginv1.SemanticTone_TONE_WARNING)}
	}
	return []*pluginv1.UIPatchOp{ui.SaveFile("wordcloud-search-"+ts+".svg", svg, "image/svg+xml")}
}

func (p *wordCloudPlugin) statsText() string {
	return fmt.Sprintf("Messages: %d · Unique Words: %d · Fade Window: %ds · Max Words: %d", p.totalMessages, len(p.words), p.opts.FadeSeconds, p.opts.MaxWords)
}

func (p *wordCloudPlugin) tcConfigSummary() string {
	prefixes := strings.Join(p.tcConfig.IgnoredPrefixes, ", ")
	if prefixes == "" {
		prefixes = "(none)"
	}
	triggers := strings.Join(p.tcConfig.BotCommandTriggers, ", ")
	if triggers == "" {
		triggers = "(none)"
	}
	return fmt.Sprintf("TownCrier config — Prefixes: %s | Bot commands: %s", prefixes, triggers)
}

func (p *wordCloudPlugin) savedText() string {
	if p.lastSaved == "" {
		return "Auto-exports .svg to plugins/exports/com.github.mrpoundsign.wordcloud/ when stream ends or app closes."
	}
	return "Last exported: " + p.lastSaved
}

func (p *wordCloudPlugin) refreshLivePreviewLocked(now time.Time) {
	if len(p.words) == 0 {
		p.lastLivePNG = nil
		return
	}
	_, pngBytes := p.buildLiveWordCloudArtifactsLocked(now)
	p.lastLivePNG = pngBytes
}

func (p *wordCloudPlugin) buildLiveWordCloudArtifactsLocked(now time.Time) ([]byte, []byte) {
	if len(p.words) == 0 {
		return nil, nil
	}
	counts := make(map[string]int, len(p.words))
	lastSeen := make(map[string]time.Time, len(p.words))
	for w, e := range p.words {
		counts[w] = e.Count
		lastSeen[w] = e.LastSeen
	}
	placed := computeWordCloudLayout(counts, lastSeen, now, p.opts.FadeSeconds, false, p.opts.MaxWords, cloudWidth, cloudHeight)
	header := fmt.Sprintf("Live Session Word Cloud (%d messages · %d unique words)", p.totalMessages, len(counts))
	return renderWordCloudSVG(placed, header, cloudWidth, cloudHeight), renderWordCloudPNG(placed, header, int(cloudWidth), int(cloudHeight))
}

func (p *wordCloudPlugin) saveSnapshot() {
	p.mu.Lock()
	host := p.host
	if host == nil || len(p.words) == 0 {
		p.mu.Unlock()
		return
	}
	payload := p.buildOverlayPayloadLocked(time.Now(), false)
	svgBytes, _ := p.buildLiveWordCloudArtifactsLocked(time.Now())
	ts := time.Now().Format("20060102-150405")
	p.mu.Unlock()

	var savedPath string
	if len(svgBytes) > 0 {
		if path, err := host.SaveExportFile("wordcloud-session-"+ts+".svg", svgBytes); err == nil {
			savedPath = path
		}
	}
	if data, err := json.Marshal(payload); err == nil {
		_ = host.KVSet("snapshot:"+ts, data)
		_ = host.KVSet("latest_snapshot", data)
	}
	p.mu.Lock()
	if savedPath != "" {
		p.lastSaved = savedPath
	} else {
		p.lastSaved = "KV snapshot:" + ts
	}
	p.mu.Unlock()
}

func (p *wordCloudPlugin) buildOverlayPayloadLocked(now time.Time, applyFade bool) overlayPayload {
	counts := make(map[string]int, len(p.words))
	lastSeen := make(map[string]time.Time, len(p.words))
	for w, e := range p.words {
		counts[w] = e.Count
		lastSeen[w] = e.LastSeen
	}
	placed := computeWordCloudLayout(counts, lastSeen, now, p.opts.FadeSeconds, applyFade, p.opts.MaxWords, cloudWidth, cloudHeight)
	return overlayPayload{
		Width:         cloudWidth,
		Height:        cloudHeight,
		TotalMessages: p.totalMessages,
		UniqueWords:   len(p.words),
		Words:         placed,
	}
}

func (p *wordCloudPlugin) GetOverlayAsset(assetPath string) (string, []byte, bool, error) {
	switch assetPath {
	case "data.json":
		p.mu.Lock()
		payload := p.buildOverlayPayloadLocked(time.Now(), true)
		p.mu.Unlock()
		b, err := json.Marshal(payload)
		return "application/json; charset=utf-8", b, true, err
	case "search.svg":
		p.mu.Lock()
		svg := p.lastSearchSVG
		p.mu.Unlock()
		if len(svg) == 0 {
			return "", nil, false, nil
		}
		return "image/svg+xml; charset=utf-8", svg, true, nil
	case "index.html", "":
		return "text/html; charset=utf-8", []byte(overlayHTML), true, nil
	default:
		return "", nil, false, nil
	}
}

func normalizedUser(userName, displayName string) string {
	u := strings.ToLower(strings.TrimSpace(userName))
	if u == "" {
		u = strings.ToLower(strings.TrimSpace(displayName))
	}
	return u
}

func parseCSVSet(raw string) map[string]bool {
	out := make(map[string]bool)
	for part := range strings.FieldsFuncSeq(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	}) {
		if clean := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(part), "@")); clean != "" {
			out[clean] = true
		}
	}
	return out
}

func shouldSkipMessage(user, channel, rawText, outcome string, isBotSignal bool, opts filterOptions, tcCfg tcFilterLists) bool {
	if opts.IgnoreBots {
		if isBotSignal || outcome == "dropped_bot" || defaultBots[user] || tcCfg.CustomBots[user] {
			return true
		}
	}
	if opts.IgnoreBroadcaster && user != "" {
		if strings.EqualFold(user, strings.TrimSpace(channel)) || tcCfg.BroadcasterAccounts[user] {
			return true
		}
	}
	if user != "" {
		ignoredUsers := parseCSVSet(opts.IgnoredUsers)
		if ignoredUsers[user] {
			return true
		}
	}

	text := strings.TrimSpace(rawText)
	if text == "" {
		return true
	}
	if opts.IgnoreBotCommands {
		if outcome == "dropped_bot_command" {
			return true
		}
		lower := strings.ToLower(text)
		for _, pref := range tcCfg.IgnoredPrefixes {
			p := strings.ToLower(strings.TrimSpace(pref))
			if p != "" && strings.HasPrefix(lower, p) {
				return true
			}
		}
		firstWord := lower
		if idx := strings.IndexAny(lower, " \t\r\n"); idx >= 0 {
			firstWord = lower[:idx]
		}
		for _, trig := range tcCfg.BotCommandTriggers {
			t := strings.ToLower(strings.TrimSpace(trig))
			if t != "" && firstWord == t {
				return true
			}
		}
	}
	return false
}

func stripEmoteSpans(text string, spans []*pluginv1.EmoteSpan) string {
	if len(spans) == 0 {
		return text
	}
	runes := []rune(text)
	totalRunes := len(runes)
	sorted := make([]*pluginv1.EmoteSpan, len(spans))
	copy(sorted, spans)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].GetStart() > sorted[j].GetStart()
	})
	for _, sp := range sorted {
		start := int(sp.GetStart())
		end := int(sp.GetEnd())
		if start < 0 || end > totalRunes || start >= end {
			continue
		}
		runes = append(runes[:start], runes[end:]...)
		totalRunes = len(runes)
	}
	return string(runes)
}

func extractFilteredWords(raw string, spans []*pluginv1.EmoteSpan, opts filterOptions) []string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return nil
	}
	if opts.IgnoreEmotes && len(spans) > 0 {
		cleaned = stripEmoteSpans(cleaned, spans)
	}
	cleaned = urlRe.ReplaceAllString(cleaned, " ")
	if opts.IgnoreMentions {
		cleaned = mentionRe.ReplaceAllString(cleaned, " ")
	}
	customStop := parseCSVSet(opts.IgnoredWords)

	var out []string
	for _, w := range wordRe.FindAllString(cleaned, -1) {
		wl := strings.Trim(strings.ToLower(w), "'")
		if len(wl) < 3 || stopwords[wl] || customStop[wl] || isDigits(wl) {
			continue
		}
		out = append(out, wl)
	}
	return out
}

func accumulateEntryWords(entries []*pluginv1.EventLogEntry, counts map[string]int, opts filterOptions, tcCfg tcFilterLists) int {
	msgCount := 0
	for _, e := range entries {
		if !strings.EqualFold(e.GetKind(), "message") {
			continue
		}
		user := normalizedUser(e.GetUserName(), e.GetDisplayName())
		if shouldSkipMessage(user, e.GetChannel(), e.GetRawText(), e.GetOutcome(), false, opts, tcCfg) {
			continue
		}
		words := extractFilteredWords(e.GetRawText(), e.GetEmoteSpans(), opts)
		if len(words) == 0 {
			continue
		}
		for _, wl := range words {
			counts[wl]++
		}
		msgCount++
	}
	return msgCount
}

func computeWordCloudLayout(counts map[string]int, lastSeen map[string]time.Time, now time.Time, fadeSeconds int, applyFade bool, maxWords int, width, height float64) []placedWord {
	if len(counts) == 0 {
		return nil
	}
	if maxWords <= 0 {
		maxWords = 100
	}
	type item struct {
		word string
		freq int
	}
	list := make([]item, 0, len(counts))
	for w, f := range counts {
		list = append(list, item{w, f})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].freq == list[j].freq {
			return list[i].word < list[j].word
		}
		return list[i].freq > list[j].freq
	})
	if len(list) > maxWords {
		list = list[:maxWords]
	}

	cx, cy := width/2, height/2
	palette := []string{"#38BDF8", "#F8FAFC", "#34D399", "#A78BFA", "#FBBF24", "#F472B6", "#60A5FA"}
	var placedBoxes []svgBox
	out := make([]placedWord, 0, len(list))

	maxFreq := float64(list[0].freq)
	minFreq := float64(list[len(list)-1].freq)
	denom := math.Log(maxFreq+1) - math.Log(minFreq+1)
	if denom < 1e-6 {
		denom = 1
	}
	fadeWin := float64(fadeSeconds)
	if fadeWin <= 0 {
		fadeWin = 180
	}

	for idx, it := range list {
		norm := (math.Log(float64(it.freq)+1) - math.Log(minFreq+1)) / denom
		fontSize := int(16 + norm*52)
		tw := float64(len(it.word)) * float64(fontSize) * 0.58
		if face := getFontFace(fontSize); face != nil {
			adv := font.MeasureString(face, it.word)
			tw = max(tw*0.7, float64(adv.Round()))
		}
		th := float64(fontSize) * 0.95

		opacity := 1.0
		if applyFade && lastSeen != nil {
			age := now.Sub(lastSeen[it.word]).Seconds()
			if age > 0 {
				opacity = math.Max(0.08, 1.0-(age/fadeWin))
			}
		}

		angle := float64(idx) * 0.7
		radius := 0.0
		for range 2000 {
			x := cx + radius*math.Cos(angle) - tw/2
			y := cy + radius*math.Sin(angle) - th/2
			if x >= 20 && x+tw <= width-20 && y >= 40 && y+th <= height-20 {
				if !svgOverlaps(x, y, tw, th, placedBoxes) {
					placedBoxes = append(placedBoxes, svgBox{x, y, tw, th})
					weight := "400"
					if fontSize >= 32 {
						weight = "700"
					} else if fontSize >= 22 {
						weight = "600"
					}
					out = append(out, placedWord{
						Word:    it.word,
						Count:   it.freq,
						X:       x + tw/2,
						Y:       y + th*0.82,
						Size:    fontSize,
						Weight:  weight,
						Color:   palette[idx%len(palette)],
						Opacity: math.Round(opacity*100) / 100,
					})
					break
				}
			}
			angle += 0.25
			radius += 0.35
		}
	}
	return out
}

func renderWordCloudSVG(placed []placedWord, header string, width, height float64) []byte {
	if len(placed) == 0 {
		return nil
	}
	var elems strings.Builder
	for _, pw := range placed {
		fmt.Fprintf(&elems,
			`<text x="%.1f" y="%.1f" font-family="Segoe UI, Inter, sans-serif" font-size="%d" font-weight="%s" fill="%s" fill-opacity="%.2f" text-anchor="middle">%s</text>`,
			pw.X, pw.Y, pw.Size, pw.Weight, pw.Color, pw.Opacity, pw.Word,
		)
	}
	svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.0f %.0f" width="%.0f" height="%.0f">
  <rect width="%.0f" height="%.0f" fill="#0F172A" rx="12"/>
  <text x="24" y="30" font-family="Segoe UI, Inter, sans-serif" font-size="14" font-weight="600" fill="#94A3B8">%s</text>
  %s
</svg>`, width, height, width, height, width, height, header, elems.String())
	return []byte(svg)
}

func renderWordCloudPNG(placed []placedWord, header string, width, height int) []byte {
	if len(placed) == 0 {
		return nil
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	bg := color.RGBA{R: 15, G: 23, B: 42, A: 255}
	draw.Draw(img, img.Bounds(), &image.Uniform{C: bg}, image.Point{}, draw.Src)

	if hFace := getFontFace(14); hFace != nil {
		d := &font.Drawer{
			Dst:  img,
			Src:  image.NewUniform(color.RGBA{R: 148, G: 163, B: 184, A: 255}),
			Face: hFace,
			Dot:  fixed.P(24, 28),
		}
		d.DrawString(header)
	}

	for _, pw := range placed {
		face := getFontFace(pw.Size)
		if face == nil {
			continue
		}
		col := parseHexRGBA(pw.Color, pw.Opacity)
		adv := font.MeasureString(face, pw.Word)
		startX := int(pw.X) - adv.Round()/2
		d := &font.Drawer{
			Dst:  img,
			Src:  image.NewUniform(col),
			Face: face,
			Dot:  fixed.P(startX, int(pw.Y)),
		}
		d.DrawString(pw.Word)
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil
	}
	return buf.Bytes()
}

func parseHexRGBA(hexStr string, opacity float64) color.RGBA {
	c := color.RGBA{R: 248, G: 250, B: 252, A: 255}
	if len(hexStr) == 7 && hexStr[0] == '#' {
		if v, err := strconv.ParseUint(hexStr[1:], 16, 32); err == nil {
			c.R = uint8((v >> 16) & 0xff)
			c.G = uint8((v >> 8) & 0xff)
			c.B = uint8(v & 0xff)
		}
	}
	alpha := uint8(math.Round(max(0.0, min(1.0, opacity)) * 255.0))
	c.A = alpha
	return c
}

func svgOverlaps(x, y, w, h float64, boxes []svgBox) bool {
	const pad = 4.0
	for _, b := range boxes {
		if !(x+w+pad < b.x || x-pad > b.x+b.w || y+h+pad < b.y || y-pad > b.y+b.h) {
			return true
		}
	}
	return false
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return len(s) > 0
}

const overlayHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8"/>
<title>TownCrier Chat Word Cloud</title>
<style>
  html, body { margin: 0; padding: 0; width: 100%; height: 100%; background: transparent; overflow: hidden; }
  svg { width: 100%; height: 100%; display: block; }
  text { font-family: "Segoe UI", Inter, system-ui, sans-serif; filter: drop-shadow(0 2px 6px rgba(15, 23, 42, 0.85)); transition: opacity 1.2s ease, font-size 0.5s ease; }
</style>
</head>
<body>
<svg id="cloud" viewBox="0 0 960 560" preserveAspectRatio="xMidYMid meet"></svg>
<script>
const SVG_NS = "http://www.w3.org/2000/svg";
async function refresh() {
  try {
    const res = await fetch("data.json", { cache: "no-store" });
    if (!res.ok) return;
    const data = await res.json();
    const svg = document.getElementById("cloud");
    svg.setAttribute("viewBox", "0 0 " + (data.width || 960) + " " + (data.height || 560));
    const existing = new Map();
    for (const el of Array.from(svg.querySelectorAll("text[data-word]"))) {
      existing.set(el.getAttribute("data-word"), el);
    }
    const seen = new Set();
    for (const item of (data.words || [])) {
      seen.add(item.word);
      let el = existing.get(item.word);
      if (!el) {
        el = document.createElementNS(SVG_NS, "text");
        el.setAttribute("data-word", item.word);
        el.setAttribute("text-anchor", "middle");
        el.textContent = item.word;
        svg.appendChild(el);
      }
      el.setAttribute("x", item.x.toFixed(1));
      el.setAttribute("y", item.y.toFixed(1));
      el.setAttribute("font-size", item.size);
      el.setAttribute("font-weight", item.weight || "700");
      el.setAttribute("fill", item.color || "#38BDF8");
      el.style.opacity = item.opacity;
    }
    for (const [word, el] of existing.entries()) {
      if (!seen.has(word)) el.remove();
    }
  } catch (e) {}
}
refresh();
setInterval(refresh, 1500);
</script>
</body>
</html>`

func init() {
	pluginsdk.Register(&wordCloudPlugin{})
}

func main() {
	_ = pluginsdk.Run()
}

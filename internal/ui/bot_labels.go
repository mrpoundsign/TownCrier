package ui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// compareNaturalFold compares two strings case-insensitively with natural numeric ordering
// (so "30 seconds" < "60 seconds" < "120 seconds" and "Item 2" < "Item 10").
func compareNaturalFold(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		ra, wa := utf8.DecodeRuneInString(a[ia:])
		rb, wb := utf8.DecodeRuneInString(b[ib:])
		if ra >= '0' && ra <= '9' && rb >= '0' && rb <= '9' {
			ea := ia
			for ea < len(a) && a[ea] >= '0' && a[ea] <= '9' {
				ea++
			}
			eb := ib
			for eb < len(b) && b[eb] >= '0' && b[eb] <= '9' {
				eb++
			}
			na := strings.TrimLeft(a[ia:ea], "0")
			nb := strings.TrimLeft(b[ib:eb], "0")
			if c := cmp.Compare(len(na), len(nb)); c != 0 {
				return c
			}
			if c := cmp.Compare(na, nb); c != 0 {
				return c
			}
			// Equal numeric value; prefer fewer leading zeros if different widths.
			if c := cmp.Compare(ea-ia, eb-ib); c != 0 {
				return c
			}
			ia = ea
			ib = eb
			continue
		}
		la := unicode.ToLower(ra)
		lb := unicode.ToLower(rb)
		if c := cmp.Compare(la, lb); c != 0 {
			return c
		}
		ia += wa
		ib += wb
	}
	if c := cmp.Compare(len(a)-ia, len(b)-ib); c != 0 {
		return c
	}
	return cmp.Compare(a, b)
}

func sortStringsNaturalFold(items []string) {
	slices.SortFunc(items, compareNaturalFold)
}

// botOption maps a canonical config.json key to a natural-English UI label.
type botOption struct {
	Key   string
	Label string
}

func botOptionLabels(opts []botOption) []string {
	var head, mid, tail []string
	for _, o := range opts {
		k := strings.ToLower(strings.TrimSpace(o.Key))
		switch k {
		case "":
			head = append(head, o.Label)
		case "custom":
			tail = append(tail, o.Label)
		default:
			mid = append(mid, o.Label)
		}
	}
	sortStringsNaturalFold(mid)
	out := make([]string, 0, len(opts))
	out = append(out, head...)
	out = append(out, mid...)
	out = append(out, tail...)
	return out
}

func botOptionLabel(opts []botOption, key string) string {
	clean := strings.TrimSpace(key)
	for _, o := range opts {
		if strings.EqualFold(o.Key, clean) {
			return o.Label
		}
	}
	if len(opts) > 0 && clean == "" {
		return opts[0].Label
	}
	return clean
}

func botOptionKey(opts []botOption, label string) string {
	clean := strings.TrimSpace(label)
	for _, o := range opts {
		if o.Label == clean || strings.EqualFold(o.Key, clean) {
			return o.Key
		}
	}
	if len(opts) > 0 && clean == "" {
		return opts[0].Key
	}
	return clean
}

var botSubActionKindOptions = []botOption{
	{Key: "send_chat", Label: "Send Chat Message"},
	{Key: "speak_tts", Label: "Speak Text-to-Speech (TTS)"},
	{Key: "play_sound", Label: "Play Sound / Alert Tone"},
	{Key: "platform_action", Label: "Platform Action"},
	{Key: "moderate", Label: "Moderate User / Message"},
	{Key: "redemption_status", Label: "Fulfill / Refund Channel Point Redemption"},
	{Key: "set_var", Label: "Set Variable"},
	{Key: "inc_var", Label: "Increment Variable"},
	{Key: "delay", Label: "Wait / Delay"},
	{Key: "http_request", Label: "Send HTTP Request"},
	{Key: "obs", Label: "Control OBS Studio"},
	{Key: "voice_subtitles", Label: "Control Voice Subtitles (CC)"},
	{Key: "plugin_action", Label: "Run Plugin Action"},
	{Key: "streamerbot_action", Label: "Streamer.bot Remote Action"},
	{Key: "overlay_broadcast", Label: "Send Overlay Event"},
	{Key: "overlay_visibility", Label: "Unified Overlay Object (Show / Hide)"},
	{Key: "run_action", Label: "Run Another Action"},
	{Key: "foreach", Label: "For Each (Loop Over List)"},
	{Key: "repeat", Label: "Repeat (Loop N Times)"},
	{Key: "while", Label: "While Loop"},
	{Key: "if_else", Label: "If / Else Condition"},
	{Key: "random_group", Label: "Random Sub-Action Group"},
	{Key: "file_io", Label: "File I/O (Read / Write)"},
	{Key: "bot_control", Label: "Bot Control (State / Groups / Queues)"},
	{Key: "quote", Label: "Quotes (Add / Get / Delete)"},
	{Key: "input_dialog", Label: "Input Dialog (Prompt User)"},
	{Key: "run_program", Label: "Run Program (Opt-In)"},
	{Key: "notification", Label: "OS Desktop Notification"},
	{Key: "deck_visual", Label: "Set Deck Button Visual"},
	{Key: "comment", Label: "Comment / Log"},
	{Key: "break", Label: "Break / Continue / Stop Action"},
}

var botLoopExecModeOptions = []botOption{
	{Key: "inline", Label: "Inline Steps (Code Block)"},
	{Key: "action", Label: "Run Target Action"},
}

var botBreakModeOptions = []botOption{
	{Key: "action", Label: "Stop Action (Halt Remaining Steps)"},
	{Key: "loop", Label: "Break Loop (Exit Enclosing Loop)"},
	{Key: "continue", Label: "Continue Loop (Next Iteration)"},
}

var botFileIOOpOptions = []botOption{
	{Key: "read_random_line", Label: "Read Random Line"},
	{Key: "read_line", Label: "Read Specific Line"},
	{Key: "read_lines", Label: "Read Entire File"},
	{Key: "write_line", Label: "Write File"},
	{Key: "append_line", Label: "Append Line to File"},
	{Key: "file_exists", Label: "Check File Exists"},
	{Key: "folder_exists", Label: "Check Folder Exists"},
}

var botBotControlOpOptions = []botOption{
	{Key: "set_action_enabled", Label: "Set Action State"},
	{Key: "set_action_group_enabled", Label: "Set Action Group State"},
	{Key: "set_command_enabled", Label: "Set Command State"},
	{Key: "set_timer_enabled", Label: "Set Timer State"},
	{Key: "add_user_to_group", Label: "Add User to Group"},
	{Key: "remove_user_from_group", Label: "Remove User from Group"},
	{Key: "user_in_group", Label: "Check User in Group"},
	{Key: "clear_group", Label: "Clear User Group"},
	{Key: "get_commands", Label: "Get Commands"},
	{Key: "pause_queue", Label: "Pause Queue"},
	{Key: "resume_queue", Label: "Resume Queue"},
	{Key: "pause_all_queues", Label: "Pause All Queues"},
	{Key: "resume_all_queues", Label: "Resume All Queues"},
}

var botOBSOperationOptions = []botOption{
	{Key: "set_scene", Label: "Switch Scene"},
	{Key: "previous_scene", Label: "Switch to Previous Scene"},
	{Key: "set_source_visible", Label: "Show / Hide / Toggle Source"},
	{Key: "set_filter_enabled", Label: "Enable / Disable / Toggle Filter"},
	{Key: "zoom_source", Label: "Zoom Source (Relative Step)"},
	{Key: "set_transform", Label: "Set Source Transform"},
	{Key: "reset_transform", Label: "Reset Source Transform"},
	{Key: "set_mute", Label: "Mute / Unmute / Toggle Input"},
	{Key: "set_volume", Label: "Set / Step Input Volume"},
	{Key: "set_text", Label: "Set Text Source"},
	{Key: "media_action", Label: "Control Media Playback"},
	{Key: "refresh_browser", Label: "Refresh Browser Source"},
	{Key: "set_transition", Label: "Set Scene Transition"},
	{Key: "studio_mode", Label: "Studio Mode Action"},
	{Key: "toggle_record", Label: "Toggle Recording"},
	{Key: "toggle_stream", Label: "Toggle Streaming"},
	{Key: "save_replay", Label: "Save Replay Buffer"},
	{Key: "custom_request", Label: "Custom OBS WebSocket Request"},
}

var botOBSSceneTargetOptions = []botOption{
	{Key: "program", Label: "Program (Live)"},
	{Key: "preview", Label: "Preview (Studio Mode)"},
}

var botOBSVisibilityModeOptions = []botOption{
	{Key: "toggle", Label: "Toggle"},
	{Key: "show", Label: "Show"},
	{Key: "hide", Label: "Hide"},
}

var botOBSFilterModeOptions = []botOption{
	{Key: "toggle", Label: "Toggle"},
	{Key: "enable", Label: "Enable"},
	{Key: "disable", Label: "Disable"},
}

var botOBSMuteModeOptions = []botOption{
	{Key: "toggle", Label: "Toggle"},
	{Key: "mute", Label: "Mute"},
	{Key: "unmute", Label: "Unmute"},
}

var botOBSVolumeModeOptions = []botOption{
	{Key: "set", Label: "Set Exact Volume (%)"},
	{Key: "step", Label: "Step Relative (+/- %)"},
}

var botOBSMediaActionOptions = []botOption{
	{Key: "play", Label: "Play"},
	{Key: "pause", Label: "Pause"},
	{Key: "restart", Label: "Restart"},
	{Key: "stop", Label: "Stop"},
}

var botOBSStudioModeOptions = []botOption{
	{Key: "transition", Label: "Trigger Transition"},
	{Key: "toggle", Label: "Toggle Studio Mode"},
	{Key: "enable", Label: "Enable Studio Mode"},
	{Key: "disable", Label: "Disable Studio Mode"},
}

var botOBSStreamModeOptions = []botOption{
	{Key: "toggle", Label: "Toggle Streaming"},
	{Key: "start", Label: "Start Streaming"},
	{Key: "stop", Label: "Stop Streaming"},
}

var botVoiceSubtitlesOpOptions = []botOption{
	{Key: "toggle", Label: "Toggle Pause / Resume"},
	{Key: "pause", Label: "Pause Subtitles"},
	{Key: "resume", Label: "Resume Subtitles"},
	{Key: "clear", Label: "Clear Active Subtitle"},
}

var botOverlayVisibilityModeOptions = []botOption{
	{Key: "toggle", Label: "Toggle"},
	{Key: "show", Label: "Show (Enable)"},
	{Key: "hide", Label: "Hide (Disable)"},
}

var botOBSEventPresetOptions = []botOption{
	{Key: "InputMuteStateChanged", Label: "Audio Source Mute Changed (InputMuteStateChanged)"},
	{Key: "CurrentProgramSceneChanged", Label: "Program Scene Changed (CurrentProgramSceneChanged)"},
	{Key: "CurrentPreviewSceneChanged", Label: "Preview Scene Changed (CurrentPreviewSceneChanged)"},
	{Key: "StreamStateChanged", Label: "Stream Started / Stopped (StreamStateChanged)"},
	{Key: "RecordStateChanged", Label: "Recording Started / Stopped (RecordStateChanged)"},
	{Key: "Connected", Label: "OBS Connected (Connected)"},
	{Key: "custom", Label: "Custom OBS Event Type..."},
}

var botOBSMuteStateFilterOptions = []botOption{
	{Key: "any", Label: "Any State (Muted or Unmuted)"},
	{Key: "muted", Label: "Muted Only"},
	{Key: "unmuted", Label: "Unmuted Only"},
}

var botVarScopeOptions = []botOption{
	{Key: "global_persistent", Label: "Global (Saved)"},
	{Key: "session", Label: "Session (Current Stream)"},
	{Key: "action", Label: "Per-Action (Current Run)"},
	{Key: "user_persistent", Label: "Per-User (Saved)"},
	{Key: "arg", Label: "Argument (Current Run)"},
}

var botGlobalVarScopeOptions = botVarScopeOptions[:2]

func canonicalBotVarScope(scope string) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "session", "global_ephemeral", "ephemeral":
		return "session"
	case "action", "local", "per_action":
		return "action"
	case "user", "user_persistent":
		return "user_persistent"
	case "arg", "argument":
		return "arg"
	default:
		return "global_persistent"
	}
}

var botSetVarModeOptions = []botOption{
	{Key: "direct", Label: "Direct Value"},
	{Key: "list_add_unique", Label: "List: Add Unique Item"},
	{Key: "list_append", Label: "List: Add Item (Append)"},
	{Key: "list_remove", Label: "List: Remove Item"},
	{Key: "list_clear", Label: "List: Clear All Items"},
	{Key: "regex_extract", Label: "Regex Extract (Match → Output)"},
	{Key: "regex_replace", Label: "Regex Replace (Pattern → Output)"},
}

var botVarKindOptions = []botOption{
	{Key: "string", Label: "Text"},
	{Key: "int", Label: "Whole Number (Int)"},
	{Key: "float", Label: "Decimal (Float)"},
	{Key: "bool", Label: "True / False (Bool)"},
	{Key: "list", Label: "List / Array"},
}

var botConditionOperatorOptions = []botOption{
	{Key: "eq", Label: "Equals"},
	{Key: "neq", Label: "Does Not Equal"},
	{Key: "contains", Label: "Contains"},
	{Key: "regex", Label: "Matches Regex"},
	{Key: "not_regex", Label: "Does Not Match Regex"},
	{Key: "list_contains", Label: "Contains Item (List)"},
	{Key: "list_not_contains", Label: "Does Not Contain Item (List)"},
	{Key: "gt", Label: "Greater Than (>)"},
	{Key: "gte", Label: "Greater Than or Equal (≥)"},
	{Key: "lt", Label: "Less Than (<)"},
	{Key: "lte", Label: "Less Than or Equal (≤)"},
	{Key: "empty", Label: "Is Empty"},
	{Key: "not_empty", Label: "Is Not Empty"},
}

var botConditionBranchModeOptions = []botOption{
	{Key: "continue", Label: "Continue to Next Step"},
	{Key: "break", Label: "Stop Action (Break)"},
	{Key: "run_action", Label: "Run Another Action"},
	{Key: "run_action_break", Label: "Run Action & Stop"},
}

var botConditionLHSPresetOptions = []botOption{
	{Key: "%obs.scene%", Label: "Current OBS Scene (%obs.scene%)"},
	{Key: "%obs.previousScene%", Label: "Previous OBS Scene (%obs.previousScene%)"},
	{Key: "%obs.previewScene%", Label: "Preview OBS Scene (%obs.previewScene%)"},
	{Key: "%obs.connected%", Label: "OBS Connected (%obs.connected%)"},
	{Key: "%obs.streaming%", Label: "OBS Streaming (%obs.streaming%)"},
	{Key: "%obs.recording%", Label: "OBS Recording (%obs.recording%)"},
	{Key: "%obs.muted(Mic/Aux)%", Label: "OBS Input Muted (%obs.muted(Input)%)"},
	{Key: "%cc.paused%", Label: "Voice Subtitles Paused (%cc.paused%)"},
	{Key: "%overlay.visible(tts)%", Label: "Unified Overlay Object Visible (%overlay.visible(Key)%)"},
	{Key: "%lookupExists%", Label: "Lookup User Exists (%lookupExists%)"},
	{Key: "%user%", Label: "Triggering User (%user%)"},
	{Key: "%user.category%", Label: "Triggering User Category (%user.category%)"},
	{Key: "%user.streamTitle%", Label: "Triggering User Stream Title (%user.streamTitle%)"},
	{Key: "%targetUser.category%", Label: "Target User Category (%targetUser.category%)"},
	{Key: "%targetUser.streamTitle%", Label: "Target User Stream Title (%targetUser.streamTitle%)"},
	{Key: "%arg0%", Label: "First Command Arg (%arg0%)"},
	{Key: "%rawInput%", Label: "Full Message Input (%rawInput%)"},
	{Key: "%platform%", Label: "Platform (%platform%)"},
	{Key: "%amount%", Label: "Event Amount (%amount%)"},
	{Key: "%currency%", Label: "Event Currency (%currency%)"},
	{Key: "%reward%", Label: "Reward / Title (%reward%)"},
	{Key: "%item%", Label: "Gift / Power-Up Item (%item%)"},
	{Key: "%count%", Label: "Item / Viewer Count (%count%)"},
	{Key: "%kind%", Label: "Event Kind (%kind%)"},
}

var botModerationOpOptions = []botOption{
	{Key: "delete", Label: "Delete Message"},
	{Key: "timeout", Label: "Timeout User"},
	{Key: "ban", Label: "Ban User"},
	{Key: "unban", Label: "Unban User"},
}

var botTriggerSourceOptions = []botOption{
	{Key: "platform_event", Label: "Platform Event"},
	{Key: "plugin_trigger", Label: "Plugin Trigger"},
	{Key: "obs_event", Label: "OBS Studio Event"},
}

var botCommandMatchModeOptions = []botOption{
	{Key: "prefix", Label: "Starts With (Prefix)"},
	{Key: "exact", Label: "Exact Match"},
	{Key: "regex", Label: "Regular Expression (Regex)"},
}

var botVoiceMatchModeOptions = []botOption{
	{Key: "contains", Label: "Contains Phrase"},
	{Key: "phonetic", Label: "Phonetic / Sound-Alike"},
	{Key: "exact", Label: "Exact Match"},
	{Key: "regex", Label: "Regular Expression (Regex)"},
}

var botPlatformOptions = []botOption{
	{Key: "", Label: "Any Platform"},
	{Key: "twitch", Label: "Twitch"},
	{Key: "youtube", Label: "YouTube"},
	{Key: "kick", Label: "Kick"},
	{Key: "tiktok", Label: "TikTok"},
}

var botItemFilterModeOptions = []botOption{
	{Key: "exact", Label: "Exact Match"},
	{Key: "contains", Label: "Contains"},
	{Key: "regex", Label: "Regular Expression (Regex)"},
}

var botRedemptionStatusOptions = []botOption{
	{Key: "FULFILLED", Label: "Fulfill Redemption"},
	{Key: "CANCELED", Label: "Refund / Cancel Redemption"},
}

var botPlatformActionPlatformOptions = []botOption{
	{Key: "twitch", Label: "Twitch"},
	{Key: "youtube", Label: "YouTube"},
	{Key: "kick", Label: "Kick"},
}

var botTwitchActionOpOptions = []botOption{
	{Key: "shoutout", Label: "Send Shoutout (/shoutout)"},
	{Key: "announcement", Label: "Send Announcement (/announce)"},
	{Key: "lookup_user", Label: "Lookup User (Check If Exists)"},
	{Key: "broadcaster_info", Label: "Get Broadcaster Info"},
	{Key: "follow_age", Label: "Get Follow Age Info"},
	{Key: "create_clip", Label: "Create Clip"},
	{Key: "stream_marker", Label: "Create Stream Marker"},
	{Key: "update_channel_info", Label: "Update Channel Info (Title / Category / Tags)"},
	{Key: "toggle_reward", Label: "Toggle / Pause Channel Point Reward"},
	{Key: "clear_chat", Label: "Clear Chat (/clear)"},
	{Key: "chat_mode", Label: "Set Chat Mode (Slow / Emote / Follower / Sub / Unique)"},
	{Key: "shield_mode", Label: "Toggle Shield Mode"},
	{Key: "commercial", Label: "Run Commercial / Ad Break"},
	{Key: "raid", Label: "Start / Cancel Raid"},
}

var botYouTubeActionOpOptions = []botOption{
	{Key: "update_broadcast", Label: "Update Broadcast Title / Description"},
	{Key: "ad_break", Label: "Insert Ad Break Cuepoint"},
}

var botKickActionOpOptions = []botOption{
	{Key: "lookup_user", Label: "Lookup Channel / User"},
	{Key: "update_channel_info", Label: "Update Channel Info (Title / Category / Tags)"},
	{Key: "toggle_reward", Label: "Toggle / Pause Channel Reward"},
	{Key: "ad_break", Label: "Run Ad Break"},
}

var botRewardToggleModeOptions = []botOption{
	{Key: "enable", Label: "Enable Reward"},
	{Key: "disable", Label: "Disable Reward"},
	{Key: "pause", Label: "Pause Reward"},
	{Key: "unpause", Label: "Unpause Reward"},
}

var botTwitchChatModeOptions = []botOption{
	{Key: "slow_on", Label: "Enable Slow Mode"},
	{Key: "slow_off", Label: "Disable Slow Mode"},
	{Key: "emote_on", Label: "Enable Emote-Only Mode"},
	{Key: "emote_off", Label: "Disable Emote-Only Mode"},
	{Key: "follower_on", Label: "Enable Follower-Only Mode"},
	{Key: "follower_off", Label: "Disable Follower-Only Mode"},
	{Key: "subscriber_on", Label: "Enable Subscriber-Only Mode"},
	{Key: "subscriber_off", Label: "Disable Subscriber-Only Mode"},
	{Key: "unique_on", Label: "Enable Unique-Chat Mode"},
	{Key: "unique_off", Label: "Disable Unique-Chat Mode"},
}

var botShieldModeOptions = []botOption{
	{Key: "on", Label: "Activate Shield Mode"},
	{Key: "off", Label: "Deactivate Shield Mode"},
}

var botRaidModeOptions = []botOption{
	{Key: "start", Label: "Start Raid"},
	{Key: "cancel", Label: "Cancel Pending Raid"},
}

var botCommercialLengthOptions = []botOption{
	{Key: "30", Label: "30 seconds"},
	{Key: "60", Label: "60 seconds"},
	{Key: "90", Label: "90 seconds"},
	{Key: "120", Label: "120 seconds"},
	{Key: "150", Label: "150 seconds"},
	{Key: "180", Label: "180 seconds"},
}

func botPlatformOpOptionsFor(platform string) []botOption {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "youtube":
		return botYouTubeActionOpOptions
	case "kick":
		return botKickActionOpOptions
	default:
		return botTwitchActionOpOptions
	}
}

var botAnnouncementColorOptions = []botOption{
	{Key: "", Label: "Primary (Default)"},
	{Key: "blue", Label: "Blue"},
	{Key: "green", Label: "Green"},
	{Key: "orange", Label: "Orange"},
	{Key: "purple", Label: "Purple"},
}

type botPlatformEventSpec struct {
	Key           string
	Label         string
	Platforms     []string
	HasItemFilter bool
	HasAmount     bool
	DefaultUnit   string
	PlatformUnits map[string]string
}

var botPlatformEventSpecs = []botPlatformEventSpec{
	{Key: "follow", Label: "New Follow"},
	{Key: "sub", Label: "New Subscription / Member"},
	{Key: "resub", Label: "Resubscription / Milestone", HasAmount: true, DefaultUnit: "Months"},
	{Key: "gift_sub", Label: "Gifted Subscriptions", HasAmount: true, DefaultUnit: "Subs"},
	{Key: "gift_redemption", Label: "Received Gift Membership", Platforms: []string{"youtube"}},
	{Key: "sub_upgrade", Label: "Subscription Upgrade", Platforms: []string{"twitch"}},
	{Key: "cheer", Label: "Bits Cheer / Power-Up", Platforms: []string{"twitch"}, HasItemFilter: true, HasAmount: true, DefaultUnit: "Bits"},
	{Key: "bits_badge_tier", Label: "Bits Badge Tier", Platforms: []string{"twitch"}, HasAmount: true, DefaultUnit: "Bits"},
	{Key: "redemption", Label: "Channel Point Redemption", Platforms: []string{"twitch", "kick"}, HasItemFilter: true, HasAmount: true, DefaultUnit: "Points"},
	{Key: "super_chat", Label: "Super Chat", Platforms: []string{"youtube"}, HasAmount: true, DefaultUnit: "Currency"},
	{Key: "super_sticker", Label: "Super Sticker", Platforms: []string{"youtube"}, HasItemFilter: true, HasAmount: true, DefaultUnit: "Currency"},
	{
		Key:           "gift",
		Label:         "Gift (TikTok / YouTube / Kick)",
		Platforms:     []string{"youtube", "kick", "tiktok"},
		HasItemFilter: true,
		HasAmount:     true,
		DefaultUnit:   "Amount",
		PlatformUnits: map[string]string{"tiktok": "Diamonds", "youtube": "Jewels", "kick": "Kicks"},
	},
	{Key: "charity_donation", Label: "Charity Donation", Platforms: []string{"twitch", "youtube"}, HasAmount: true, DefaultUnit: "Currency"},
	{Key: "any_paid", Label: "Any Paid Event (Cheer / Super Chat / Gift)", HasAmount: true, DefaultUnit: "Amount"},
	{Key: "raid", Label: "Raid / Host", Platforms: []string{"twitch", "youtube", "kick"}, HasAmount: true, DefaultUnit: "Viewers"},
	{Key: "outgoing_raid", Label: "Outgoing Raid Completed", Platforms: []string{"twitch"}, HasAmount: true, DefaultUnit: "Viewers"},
	{Key: "watch_streak", Label: "Watch Streak", Platforms: []string{"twitch"}, HasAmount: true, DefaultUnit: "Streams"},
	{Key: "announcement", Label: "Channel Announcement", Platforms: []string{"twitch"}},
	{Key: "first_words", Label: "First Words (First Message in Session)"},
	{Key: "share", Label: "Stream Share", Platforms: []string{"tiktok"}},
	{Key: "like", Label: "Stream Likes", Platforms: []string{"tiktok"}, HasAmount: true, DefaultUnit: "Likes"},
	{Key: "message", Label: "Chat Message"},
}

var botPlatformEventOptions = func() []botOption {
	out := make([]botOption, len(botPlatformEventSpecs))
	for i, s := range botPlatformEventSpecs {
		out[i] = botOption{Key: s.Key, Label: s.Label}
	}
	return out
}()

func findPlatformEventSpec(key string) (botPlatformEventSpec, bool) {
	clean := strings.ToLower(strings.TrimSpace(key))
	for _, s := range botPlatformEventSpecs {
		if strings.EqualFold(s.Key, clean) {
			return s, true
		}
	}
	return botPlatformEventSpec{}, false
}

func platformEventsForPlatform(platform string) []botPlatformEventSpec {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		return append([]botPlatformEventSpec(nil), botPlatformEventSpecs...)
	}
	var out []botPlatformEventSpec
	for _, s := range botPlatformEventSpecs {
		if len(s.Platforms) == 0 {
			out = append(out, s)
			continue
		}
		for _, p := range s.Platforms {
			if strings.EqualFold(p, plat) {
				out = append(out, s)
				break
			}
		}
	}
	return out
}

func platformEventAmountUnit(spec botPlatformEventSpec, platform string) string {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat != "" && spec.PlatformUnits != nil {
		if u, ok := spec.PlatformUnits[plat]; ok && u != "" {
			return u
		}
	}
	return spec.DefaultUnit
}

func formatCSharpPluginSubActionSummary(sa config.BotSubActionDef) (string, bool) {
	switch strings.TrimSpace(sa.PluginActionID) {
	case "run_csharp_script":
		lbl := strings.TrimSpace(sa.Params["script_name"])
		if lbl == "" {
			lbl = strings.TrimSpace(sa.Params["script_id"])
		}
		if lbl != "" {
			return fmt.Sprintf("C# Script: Execute() (%s)", lbl), true
		}
		return "C# Script: Execute()", true
	case "run_csharp_method":
		method := strings.TrimSpace(sa.Params["method"])
		if method != "" {
			return fmt.Sprintf("C# Method: %s()", method), true
		}
		return "C# Method", true
	default:
		return "", false
	}
}

var botDeckIconOptions = []botOption{
	{Key: "towncrier", Label: "TownCrier Logo (Default)"},
	{Key: "mic", Label: "Microphone"},
	{Key: "mic_off", Label: "Microphone Muted"},
	{Key: "volume", Label: "Speaker / Volume"},
	{Key: "volume_off", Label: "Speaker Muted"},
	{Key: "eye", Label: "Eye (Visible)"},
	{Key: "eye_off", Label: "Eye Off (Hidden)"},
	{Key: "broadcast", Label: "Broadcast / Live"},
	{Key: "record", Label: "Record"},
	{Key: "alert", Label: "Alert / Warning"},
	{Key: "check", Label: "Checkmark"},
	{Key: "play", Label: "Play"},
	{Key: "pause", Label: "Pause"},
	{Key: "bolt", Label: "Lightning Bolt"},
}

var botDeckColorPresets = []botOption{
	{Key: "#38BDF8", Label: "Electric Sky (#38BDF8)"},
	{Key: "#22C55E", Label: "Live Green (#22C55E)"},
	{Key: "#EF4444", Label: "Muted Red (#EF4444)"},
	{Key: "#F59E0B", Label: "Warning Amber (#F59E0B)"},
	{Key: "#A855F7", Label: "Accent Purple (#A855F7)"},
	{Key: "#64748B", Label: "Muted Slate (#64748B)"},
	{Key: "custom", Label: "Custom Hex / %variable%..."},
}

func botSubActionKindGroup(key string) string {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "send_chat", "speak_tts", "play_sound", "voice_subtitles":
		return "Chat & Audio"
	case "platform_action", "moderate", "redemption_status":
		return "Platform & Moderation"
	case "set_var", "inc_var", "delay", "run_action", "foreach", "repeat", "while", "if_else", "random_group", "comment", "break":
		return "Variables & Logic"
	case "obs", "plugin_action", "streamerbot_action", "overlay_broadcast", "overlay_visibility", "deck_visual":
		return "OBS, Plugins & Deck"
	case "http_request", "file_io", "bot_control", "quote", "input_dialog", "run_program", "notification":
		return "System & Bot Control"
	default:
		return "Other"
	}
}

func botSubActionKindPickerItems() []botPickerItem {
	items := make([]botPickerItem, 0, len(botSubActionKindOptions))
	for _, opt := range botSubActionKindOptions {
		items = append(items, botPickerItem{
			Key:      opt.Key,
			Label:    opt.Label,
			Group:    botSubActionKindGroup(opt.Key),
			Keywords: opt.Key,
		})
	}
	return items
}

func botOBSOperationGroup(key string) string {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "set_scene", "previous_scene", "set_transition", "studio_mode":
		return "Scenes & Studio"
	case "set_source_visible", "set_filter_enabled", "zoom_source", "set_transform", "reset_transform", "set_text", "refresh_browser":
		return "Sources & Filters"
	case "set_mute", "set_volume", "media_action":
		return "Audio & Media"
	case "toggle_record", "toggle_stream", "save_replay", "custom_request":
		return "Stream, Record & Requests"
	default:
		return "OBS"
	}
}

func botOBSOperationPickerItems() []botPickerItem {
	items := make([]botPickerItem, 0, len(botOBSOperationOptions))
	for _, opt := range botOBSOperationOptions {
		items = append(items, botPickerItem{
			Key:      opt.Key,
			Label:    opt.Label,
			Group:    botOBSOperationGroup(opt.Key),
			Keywords: opt.Key,
		})
	}
	return items
}

func botActionPickerItems(b config.BotAutomationConfig, excludeActionID string) []botPickerItem {
	nameCounts := make(map[string]int, len(b.Actions))
	baseNames := make([]string, len(b.Actions))
	for i, a := range b.Actions {
		lbl := actionDisplayLabel(a)
		baseNames[i] = lbl
		nameCounts[lbl]++
	}
	seenCounts := make(map[string]int, len(b.Actions))
	var items []botPickerItem
	for _, i := range sortedActionIndicesByGroup(b.Actions) {
		a := b.Actions[i]
		name := baseNames[i]
		lbl := name
		if nameCounts[name] > 1 {
			seenCounts[name]++
			lbl = fmt.Sprintf("%s (#%d)", name, seenCounts[name])
		}
		if excludeActionID != "" && a.ID == excludeActionID {
			continue
		}
		grp := strings.TrimSpace(a.Group)
		if grp == "" {
			grp = "Ungrouped"
		}
		detail := fmt.Sprintf("%d step", len(a.SubActions))
		if len(a.SubActions) != 1 {
			detail += "s"
		}
		if !a.Enabled {
			detail += " • disabled"
		}
		items = append(items, botPickerItem{
			Key:      a.ID,
			Label:    lbl,
			Group:    grp,
			Detail:   detail,
			Keywords: strings.TrimSpace(a.Name + " " + a.Group + " " + a.ID),
		})
	}
	return items
}

func botActionLabelsToPickerItems(actLabels []string, actToID map[string]string) []botPickerItem {
	items := make([]botPickerItem, 0, len(actLabels))
	for _, lbl := range actLabels {
		grp := "Ungrouped"
		if g, _, ok := strings.Cut(lbl, " / "); ok && strings.TrimSpace(g) != "" {
			grp = strings.TrimSpace(g)
		}
		key := lbl
		if actToID != nil {
			if id := strings.TrimSpace(actToID[lbl]); id != "" {
				key = id
			}
		}
		items = append(items, botPickerItem{
			Key:      key,
			Label:    lbl,
			Group:    grp,
			Keywords: lbl,
		})
	}
	return items
}

func botBotControlOpGroup(key string) string {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "set_action_enabled", "set_action_group_enabled":
		return "Actions"
	case "set_command_enabled", "get_commands", "set_timer_enabled":
		return "Commands & Timers"
	case "add_user_to_group", "remove_user_from_group", "user_in_group", "clear_group":
		return "User Groups"
	case "pause_queue", "resume_queue", "pause_all_queues", "resume_all_queues":
		return "Execution Queues"
	default:
		return "Bot Control"
	}
}

func botBotControlOpPickerItems() []botPickerItem {
	items := make([]botPickerItem, 0, len(botBotControlOpOptions))
	for _, opt := range botBotControlOpOptions {
		items = append(items, botPickerItem{
			Key:      opt.Key,
			Label:    opt.Label,
			Group:    botBotControlOpGroup(opt.Key),
			Keywords: opt.Key,
		})
	}
	return items
}

func botPlatformOpGroup(platform, key string) string {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "youtube":
		return "YouTube"
	case "kick":
		return "Kick"
	default:
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "shoutout", "announcement", "clear_chat", "chat_mode", "shield_mode":
			return "Chat & Announcements"
		case "update_channel_info", "toggle_reward", "create_clip", "stream_marker", "commercial", "raid":
			return "Channel & Stream"
		case "lookup_user", "broadcaster_info", "follow_age":
			return "Users & Lookup"
		default:
			return "Twitch"
		}
	}
}

func botPlatformOpPickerItems(platform string) []botPickerItem {
	opts := botPlatformOpOptionsFor(platform)
	items := make([]botPickerItem, 0, len(opts))
	for _, opt := range opts {
		items = append(items, botPickerItem{
			Key:      opt.Key,
			Label:    opt.Label,
			Group:    botPlatformOpGroup(platform, opt.Key),
			Keywords: opt.Key,
		})
	}
	return items
}

func botConditionLHSPickerItems(presets []botOption) []botPickerItem {
	items := make([]botPickerItem, 0, len(presets))
	for _, opt := range presets {
		grp := botTemplateVarCategory(TemplateVar{Var: opt.Key, Desc: opt.Label})
		detail := opt.Key
		if strings.Contains(opt.Label, opt.Key) {
			detail = ""
		}
		items = append(items, botPickerItem{
			Key:      opt.Key,
			Label:    opt.Label,
			Group:    grp,
			Detail:   detail,
			Keywords: strings.TrimSpace(opt.Key + " " + opt.Label),
		})
	}
	return items
}

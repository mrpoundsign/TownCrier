package bot

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

const (
	tcMetaPrefix   = "__tc_"
	tcUnsetArgsKey = "__tc_unset_args"
)

func isCSharpPluginAction(actionID string) bool {
	switch strings.TrimSpace(actionID) {
	case "run_csharp_script", "run_csharp_method", "compile_csharp_script":
		return true
	default:
		return false
	}
}

func formatCSharpPluginTraceTitle(sa config.BotSubActionDef) string {
	switch strings.TrimSpace(sa.PluginActionID) {
	case "run_csharp_method":
		if m := strings.TrimSpace(sa.Params["method"]); m != "" {
			return "C# Method (" + m + ")"
		}
		return "C# Method"
	case "compile_csharp_script":
		return "C# Compile Check"
	default:
		return "C# Script (Execute)"
	}
}

func populateCSharpPluginArgs(pbArgs *pluginv1.ActionArgs, sa config.BotSubActionDef, scriptDef *config.BotCSharpScriptDef, st *execState) {
	if pbArgs == nil {
		return
	}
	if pbArgs.Args == nil {
		pbArgs.Args = make(map[string]*pluginv1.ActionValue)
	}
	setStr := func(k, v string) {
		pbArgs.Args[k] = &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_StringVal{StringVal: v}}
	}

	effPlatform := strings.TrimSpace(st.platform)
	if effPlatform == "" {
		effPlatform = strings.TrimSpace(st.args["platform"])
	}
	effChannel := strings.TrimSpace(st.channel)
	if effChannel == "" {
		effChannel = strings.TrimSpace(st.args["channel"])
	}
	effUserID := strings.TrimSpace(st.userID)
	if effUserID == "" {
		effUserID = strings.TrimSpace(st.args["userId"])
	}
	effReplyID := strings.TrimSpace(st.replyID)
	if effReplyID == "" {
		effReplyID = strings.TrimSpace(st.args["messageId"])
	}
	if effPlatform != "" && strings.TrimSpace(st.args["commandSource"]) == "" {
		setStr("commandSource", effPlatform)
	}
	if strings.TrimSpace(st.args["targetUser"]) == "" {
		delete(pbArgs.Args, "targetUser")
	}
	// Streamer.bot exposes display name in "user" and lowercase login in "userName".
	if disp := strings.TrimSpace(st.args["displayName"]); disp != "" {
		if strings.TrimSpace(st.args["userName"]) == "" && strings.TrimSpace(st.args["user"]) != "" {
			setStr("userName", strings.TrimSpace(st.args["user"]))
		}
		setStr("user", disp)
	}

	method := strings.TrimSpace(sa.Params["method"])
	if method == "" && strings.TrimSpace(sa.PluginActionID) == "run_csharp_script" {
		method = "Execute"
	}

	scriptID := strings.TrimSpace(sa.Params["script_id"])
	scriptName := strings.TrimSpace(sa.Params["script_name"])
	scriptCode := sa.Params["code"]
	var refs []string
	if scriptDef != nil {
		if scriptDef.ID != "" {
			scriptID = scriptDef.ID
		}
		if scriptDef.Name != "" {
			scriptName = scriptDef.Name
		}
		if scriptDef.Code != "" {
			scriptCode = scriptDef.Code
		}
		refs = scriptDef.References
	}
	refsJSON := "[]"
	if len(refs) > 0 {
		if b, err := json.Marshal(refs); err == nil {
			refsJSON = string(b)
		}
	}

	setStr("__tc_script_id", scriptID)
	setStr("__tc_script_name", scriptName)
	setStr("__tc_script_code", scriptCode)
	setStr("__tc_script_refs", refsJSON)
	setStr("__tc_method", method)
	setStr("__tc_platform", effPlatform)
	setStr("__tc_channel", effChannel)
	setStr("__tc_user_id", effUserID)
	setStr("__tc_reply_id", effReplyID)
	setStr("__tc_event_source", mapCSharpEventSource(effPlatform, st))
	setStr("__tc_event_type", mapCSharpEventType(effPlatform, st))
	setStr("__tc_is_test", strconv.FormatBool(st.isTest))
}

func mapCSharpEventSource(platform string, st *execState) string {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "twitch":
		return "Twitch"
	case "youtube":
		return "YouTube"
	case "kick":
		return "Kick"
	case "tiktok":
		return "TikTok"
	case "obs":
		return "Obs"
	}
	if st != nil && strings.TrimSpace(st.args["obsEvent"]) != "" {
		return "Obs"
	}
	if st != nil && strings.TrimSpace(st.args["command"]) != "" {
		return "Command"
	}
	return "General"
}

func mapCSharpEventType(platform string, st *execState) string {
	if st != nil {
		if et := strings.TrimSpace(st.args["eventType"]); et != "" {
			return et
		}
		if strings.TrimSpace(st.args["command"]) != "" {
			return "CommandTriggered"
		}
		if strings.TrimSpace(st.args["timerName"]) != "" {
			return "TimedAction"
		}
		if oe := strings.TrimSpace(st.args["obsEvent"]); oe != "" {
			switch oe {
			case "CurrentProgramSceneChanged":
				return "ObsSceneChanged"
			case "StreamStateChanged":
				if strings.EqualFold(strings.TrimSpace(st.args["outputActive"]), "false") {
					return "ObsStreamingStopped"
				}
				return "ObsStreamingStarted"
			case "RecordStateChanged":
				if strings.EqualFold(strings.TrimSpace(st.args["outputActive"]), "false") {
					return "ObsRecordingStopped"
				}
				return "ObsRecordingStarted"
			default:
				return "ObsEvent"
			}
		}
		kind := strings.ToLower(strings.TrimSpace(st.args["kind"]))
		plat := strings.ToLower(strings.TrimSpace(platform))
		switch plat {
		case "twitch":
			switch kind {
			case "message":
				return "TwitchChatMessage"
			case "announcement":
				return "TwitchAnnouncement"
			case "follow":
				return "TwitchFollow"
			case "sub":
				return "TwitchSub"
			case "resub":
				return "TwitchReSub"
			case "giftsub", "gift_redemption":
				return "TwitchGiftSub"
			case "cheer":
				return "TwitchCheer"
			case "raid":
				return "TwitchRaid"
			case "redemption":
				return "TwitchRewardRedemption"
			}
		case "youtube":
			switch kind {
			case "message":
				return "YouTubeMessage"
			case "superchat":
				return "YouTubeSuperChat"
			case "supersticker":
				return "YouTubeSuperSticker"
			case "sub", "resub":
				return "YouTubeNewSponsor"
			case "giftsub":
				return "YouTubeGiftMembershipReceived"
			}
		case "kick":
			switch kind {
			case "message":
				return "KickChatMessage"
			case "follow":
				return "KickFollow"
			case "sub":
				return "KickSubscription"
			case "resub":
				return "KickResubscription"
			case "giftsub":
				return "KickGiftSubscription"
			}
		}
		if st.isTest {
			return "Test"
		}
	}
	return "Custom"
}

func formatFollowAgeDuration(from, now time.Time) (longStr, shortStr string) {
	longStr, shortStr, _, _, _, _, _, _ = formatFollowAgeComponents(from, now)
	return longStr, shortStr
}

func formatFollowAgeComponents(from, now time.Time) (longStr, shortStr string, years, months, days, hours, mins, secs int) {
	f := from.UTC()
	n := now.UTC()
	if f.After(n) {
		return "less than a minute", "<1m", 0, 0, 0, 0, 0, 0
	}

	years = n.Year() - f.Year()
	months = int(n.Month()) - int(f.Month())
	days = n.Day() - f.Day()
	hours = n.Hour() - f.Hour()
	mins = n.Minute() - f.Minute()
	secs = n.Second() - f.Second()

	if secs < 0 {
		secs += 60
		mins--
	}
	if mins < 0 {
		mins += 60
		hours--
	}
	if hours < 0 {
		hours += 24
		days--
	}
	if days < 0 {
		prevMonthDays := daysInMonth(n.Year(), n.Month()-1)
		days += prevMonthDays
		months--
	}
	if months < 0 {
		months += 12
		years--
	}

	var longParts []string
	var shortParts []string
	addPart := func(val int, singular, plural, shortUnit string) {
		if val <= 0 {
			return
		}
		unit := plural
		if val == 1 {
			unit = singular
		}
		longParts = append(longParts, strconv.Itoa(val)+" "+unit)
		shortParts = append(shortParts, strconv.Itoa(val)+shortUnit)
	}

	addPart(years, "year", "years", "y")
	addPart(months, "month", "months", "mo")
	addPart(days, "day", "days", "d")
	if years == 0 && months == 0 && days == 0 {
		addPart(hours, "hour", "hours", "h")
		addPart(mins, "minute", "minutes", "m")
	}

	if len(longParts) == 0 {
		return "less than a minute", "<1m", years, months, days, hours, mins, secs
	}
	return strings.Join(longParts, ", "), strings.Join(shortParts, " "), years, months, days, hours, mins, secs
}

func daysInMonth(year int, month time.Month) int {
	for month <= 0 {
		month += 12
		year--
	}
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func mergeUpdatedPluginArgs(dst map[string]string, updated *pluginv1.ActionArgs) {
	if dst == nil || updated == nil {
		return
	}
	argsMap := updated.GetArgs()
	if unsetVal, ok := argsMap[tcUnsetArgsKey]; ok && unsetVal != nil {
		raw := strings.TrimSpace(unsetVal.GetStringVal())
		if raw != "" {
			var keys []string
			if err := json.Unmarshal([]byte(raw), &keys); err == nil {
				for _, k := range keys {
					if clean := strings.TrimSpace(k); clean != "" {
						delete(dst, clean)
					}
				}
			}
		}
	}
	for k, v := range argsMap {
		if v == nil || strings.HasPrefix(k, tcMetaPrefix) {
			continue
		}
		switch tv := v.Kind.(type) {
		case *pluginv1.ActionValue_StringVal:
			dst[k] = tv.StringVal
		case *pluginv1.ActionValue_IntVal:
			dst[k] = strconv.FormatInt(tv.IntVal, 10)
		case *pluginv1.ActionValue_DoubleVal:
			dst[k] = strconv.FormatFloat(tv.DoubleVal, 'f', -1, 64)
		case *pluginv1.ActionValue_BoolVal:
			dst[k] = strconv.FormatBool(tv.BoolVal)
		}
	}
}

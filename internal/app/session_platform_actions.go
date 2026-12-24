package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/platform/kick"
	"github.com/mrpoundsign/TownCrier/pkg/platform/tiktok"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)
// ListExternalActions implements ws.ActionProvider, enumerating exported Bot Actions and loaded Plugin Actions.
func (s *Session) ListExternalActions() ws.ExternalActionCatalog {
	s.mu.RLock()
	var botActions []ws.ExternalBotAction
	if s.cfg != nil && len(s.cfg.Bot.Actions) > 0 {
		botActions = make([]ws.ExternalBotAction, 0, len(s.cfg.Bot.Actions))
		for _, a := range s.cfg.Bot.Actions {
			if !a.ExposeToDeck {
				continue
			}
			defVis := bot.DefaultBotActionVisual(a)
			botActions = append(botActions, ws.ExternalBotAction{
				ID:           a.ID,
				Name:         a.Name,
				Group:        strings.TrimSpace(a.Group),
				Enabled:      a.Enabled,
				QueueID:      a.QueueID,
				DefaultTitle: defVis.Title,
				DefaultColor: defVis.Color,
				DefaultImage: defVis.Image,
				HideTitle:    true,
			})
		}
	} else {
		botActions = make([]ws.ExternalBotAction, 0)
	}
	botEng := s.botEngine
	plugMgr := s.pluginMgr
	s.mu.RUnlock()

	cat := ws.ExternalActionCatalog{
		BotActions:    botActions,
		PluginActions: make([]ws.ExternalPluginAction, 0),
	}
	if botEng != nil {
		for i := range cat.BotActions {
			if live, ok := botEng.ActionVisual(cat.BotActions[i].ID); ok {
				cat.BotActions[i].Visual = &ws.ExternalActionVisual{
					Title:           live.Title,
					Subtitle:        live.Subtitle,
					Color:           live.Color,
					BackgroundColor: live.BackgroundColor,
					Image:           live.Image,
					State:           live.State,
					HasProgress:     live.HasProgress,
					ProgressPercent: live.ProgressPercent,
					FeedbackValue:   live.FeedbackValue,
				}
			}
		}
	}
	if plugMgr != nil {
		for _, p := range plugMgr.Plugins() {
			if p.State != pluginhost.StatusRunning {
				continue
			}
			for _, ad := range p.Actions {
				if ad == nil {
					continue
				}
				ext := ws.ExternalPluginAction{
					PluginUUID:     p.UUID,
					PluginName:     p.Name,
					ActionID:       ad.GetId(),
					ActionName:     ad.GetName(),
					Description:    ad.GetDescription(),
					Controllers:    slices.Clone(ad.GetControllers()),
					DefaultTitle:   ad.GetDefaultTitle(),
					DefaultColor:   ad.GetDefaultColor(),
					DefaultImage:   ad.GetDefaultImage(),
					HideTitle:      ad.GetHideTitle(),
					SettingsSchema: convertPluginParamsSchema(ad.GetParamsSchema()),
				}
				if av := p.ActionVisuals[ad.GetId()]; av != nil {
					ext.Visual = &ws.ExternalActionVisual{
						Title:           av.GetTitle(),
						Subtitle:        av.GetSubtitle(),
						Color:           av.GetColor(),
						BackgroundColor: av.GetBackgroundColor(),
						Image:           av.GetImageDataUri(),
						State:           int(av.GetState()),
						HasProgress:     av.GetHasProgress(),
						ProgressPercent: int(av.GetProgressPercent()),
						FeedbackValue:   av.GetFeedbackValue(),
					}
				}
				cat.PluginActions = append(cat.PluginActions, ext)
			}
		}
	}
	return cat
}

func convertPluginParamsSchema(fields []*pluginv1.SettingField) []ws.ExternalActionSettingField {
	if len(fields) == 0 {
		return nil
	}
	out := make([]ws.ExternalActionSettingField, 0, len(fields))
	for _, sf := range fields {
		if sf == nil || strings.TrimSpace(sf.GetKey()) == "" {
			continue
		}
		var fieldType string
		switch sf.GetType() {
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_SELECT:
			fieldType = "select"
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_NUMBER:
			fieldType = "number"
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL:
			fieldType = "bool"
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_MULTILINE:
			fieldType = "multiline"
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_COLOR:
			fieldType = "color"
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_FILE:
			fieldType = "file"
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_PASSWORD:
			fieldType = "password"
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_INFO,
			pluginv1.SettingFieldType_SETTING_FIELD_TYPE_LINK,
			pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BUTTON:
			continue
		default:
			fieldType = "text"
		}
		var defVal any
		if dv := sf.GetDefaultValue(); dv != nil {
			switch k := dv.Kind.(type) {
			case *pluginv1.SettingValue_StringVal:
				defVal = k.StringVal
			case *pluginv1.SettingValue_NumberVal:
				defVal = k.NumberVal
			case *pluginv1.SettingValue_BoolVal:
				defVal = k.BoolVal
			}
		}
		var opts []ws.ExternalActionSettingOption
		if rawOpts := sf.GetOptions(); len(rawOpts) > 0 {
			opts = make([]ws.ExternalActionSettingOption, 0, len(rawOpts))
			for _, o := range rawOpts {
				if o == nil {
					continue
				}
				opts = append(opts, ws.ExternalActionSettingOption{
					Label: o.GetLabel(),
					Value: o.GetValue(),
				})
			}
		}
		out = append(out, ws.ExternalActionSettingField{
			Key:            sf.GetKey(),
			Label:          sf.GetLabel(),
			Type:           fieldType,
			Section:        sf.GetSection(),
			Default:        defVal,
			Placeholder:    sf.GetPlaceholder(),
			Help:           sf.GetHelp(),
			Options:        opts,
			FileExtensions: slices.Clone(sf.GetFileExtensions()),
			Required:       sf.GetRequired(),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// RunExternalBotAction implements ws.ActionProvider, dispatching a configured Bot Automation action.
func (s *Session) RunExternalBotAction(actionIDOrName string, args map[string]string, runImmediately bool) error {
	if s.botEngine == nil {
		return errors.New("bot engine unavailable")
	}
	return s.botEngine.RunActionAsync(actionIDOrName, args, runImmediately)
}

// RunExternalPluginAction implements ws.ActionProvider, invoking an exported plugin action by UUID and action ID.
func (s *Session) RunExternalPluginAction(ctx context.Context, pluginUUID, actionID string, args map[string]string) error {
	if s.pluginMgr == nil {
		return errors.New("plugin manager unavailable")
	}
	var pbArgs *pluginv1.ActionArgs
	if len(args) > 0 {
		m := make(map[string]*pluginv1.ActionValue, len(args))
		for k, v := range args {
			m[k] = &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_StringVal{StringVal: v}}
		}
		pbArgs = &pluginv1.ActionArgs{Args: m}
	}
	_, _, err := s.pluginMgr.RunPluginAction(ctx, pluginUUID, actionID, pbArgs)
	return err
}

// ModeratePlatformUser executes an outbound moderation action (delete, timeout, ban, unban) on the target platform.
func (s *Session) ModeratePlatformUser(ctx context.Context, platform, action, userID, userName, messageID string, durationSec int, reason string) error {
	act := strings.ToLower(strings.TrimSpace(action))
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "twitch":
		if s.twitchConnector == nil {
			return errors.New("twitch connector unavailable")
		}
		switch act {
		case "delete", "delete_message":
			return s.twitchConnector.DeleteChatMessage(ctx, messageID)
		case "timeout":
			if durationSec <= 0 {
				durationSec = 600
			}
			return s.twitchConnector.BanOrTimeoutUser(ctx, userID, userName, durationSec, reason)
		case "ban":
			return s.twitchConnector.BanOrTimeoutUser(ctx, userID, userName, 0, reason)
		case "unban", "untimeout":
			return s.twitchConnector.UnbanUser(ctx, userID, userName)
		default:
			return fmt.Errorf("unsupported twitch moderation action %q", action)
		}
	case "youtube":
		if s.youtubeConnector == nil {
			return errors.New("youtube connector unavailable")
		}
		switch act {
		case "delete", "delete_message":
			return s.youtubeConnector.DeleteChatMessage(ctx, messageID)
		case "timeout":
			if durationSec <= 0 {
				durationSec = 300
			}
			return s.youtubeConnector.BanOrTimeoutUser(ctx, userID, durationSec)
		case "ban":
			return s.youtubeConnector.BanOrTimeoutUser(ctx, userID, 0)
		default:
			return fmt.Errorf("unsupported youtube moderation action %q", action)
		}
	case "kick":
		if s.kickConnector == nil {
			return errors.New("kick connector unavailable")
		}
		targetID := strings.TrimSpace(userID)
		if targetID == "" && strings.TrimSpace(userName) != "" && (act == "timeout" || act == "ban" || act == "unban" || act == "untimeout") {
			if chInfo, exists, lErr := s.kickConnector.LookupChannel(ctx, userName); lErr == nil && exists && chInfo.BroadcasterUserID > 0 {
				targetID = strconv.FormatInt(chInfo.BroadcasterUserID, 10)
			}
		}
		switch act {
		case "delete", "delete_message":
			return s.kickConnector.DeleteChatMessage(ctx, messageID)
		case "timeout":
			if durationSec <= 0 {
				durationSec = 600
			}
			return s.kickConnector.BanOrTimeoutUser(ctx, targetID, durationSec, reason)
		case "ban":
			return s.kickConnector.BanOrTimeoutUser(ctx, targetID, 0, reason)
		case "unban", "untimeout":
			return s.kickConnector.UnbanUser(ctx, targetID)
		default:
			return fmt.Errorf("unsupported kick moderation action %q", action)
		}
	default:
		return fmt.Errorf("unsupported moderation platform %q", platform)
	}
}

// UpdatePlatformRedemptionStatus fulfills or cancels a Channel Points redemption on the target platform.
func (s *Session) UpdatePlatformRedemptionStatus(ctx context.Context, platform, rewardID, redemptionID, status string) error {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		plat = "twitch"
	}
	switch plat {
	case "twitch":
		if s.twitchConnector == nil {
			return errors.New("twitch connector unavailable")
		}
		return s.twitchConnector.UpdateRedemptionStatus(ctx, rewardID, redemptionID, status)
	default:
		return fmt.Errorf("redemption status update is not supported on platform %q", platform)
	}
}

// PlatformPermissionNotice describes a connected platform account whose stored OAuth token lacks newly added Bot Action scopes.
type PlatformPermissionNotice struct {
	Platform      string
	DisplayName   string
	MissingScopes []string
	Summary       string
}

// MissingPlatformActionScopes returns any missing OAuth scopes on a connected broadcaster account for the specified platform action.
func (s *Session) MissingPlatformActionScopes(platform, operation string) []string {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		plat = "twitch"
	}
	switch plat {
	case "twitch":
		if s.twitchOAuth == nil || !s.twitchOAuth.HasToken() {
			return nil
		}
		return s.twitchOAuth.MissingScopes(twitch.RequiredScopesForAction(operation))
	case "kick":
		if s.kickOAuth == nil || !s.kickOAuth.HasToken() {
			return nil
		}
		return s.kickOAuth.MissingScopes(kick.RequiredScopesForAction(operation))
	default:
		return nil
	}
}

// PendingPlatformPermissionUpdates returns connected platform accounts that are missing newly required Bot Action scopes.
func (s *Session) PendingPlatformPermissionUpdates() []PlatformPermissionNotice {
	var out []PlatformPermissionNotice
	if s.twitchOAuth != nil && s.twitchOAuth.HasToken() {
		if missing := s.twitchOAuth.MissingScopes(twitch.BotWriteTwitchScopes); len(missing) > 0 {
			out = append(out, PlatformPermissionNotice{
				Platform:      "twitch",
				DisplayName:   "Twitch",
				MissingScopes: missing,
				Summary:       "New Twitch bot permissions available (Chat Modes, Shield Mode, Commercials, Raids, Announcements, Rewards).",
			})
		}
	}
	if s.twitchBotOAuth != nil && s.twitchBotOAuth.HasToken() {
		if missing := s.twitchBotOAuth.MissingScopes(twitch.BotAccountTwitchScopes); len(missing) > 0 {
			out = append(out, PlatformPermissionNotice{
				Platform:      "twitch",
				DisplayName:   "Twitch Bot",
				MissingScopes: missing,
				Summary:       "Secondary Twitch bot account is missing chat/moderation permissions (Chat Modes, Shield Mode, Clear Chat, Announcements, Shoutouts).",
			})
		}
	}
	if s.kickOAuth != nil && s.kickOAuth.HasToken() {
		if missing := s.kickOAuth.MissingScopes(kick.BotWriteKickScopes); len(missing) > 0 {
			out = append(out, PlatformPermissionNotice{
				Platform:      "kick",
				DisplayName:   "Kick",
				MissingScopes: missing,
				Summary:       "New Kick bot permissions available (Update Stream Title/Category, Toggle Channel Rewards, Run Ad Break).",
			})
		}
	}
	return out
}

// ExecutePlatformAction executes a validated platform-native bot sub-action across Twitch, YouTube, and Kick.
func (s *Session) ExecutePlatformAction(ctx context.Context, req bot.PlatformActionRequest) (bot.PlatformActionResult, error) {
	plat := strings.ToLower(strings.TrimSpace(req.Platform))
	if plat == "" {
		plat = "twitch"
	}
	op := strings.ToLower(strings.TrimSpace(req.Operation))

	if missing := s.MissingPlatformActionScopes(plat, op); len(missing) > 0 {
		disp := "Twitch"
		switch plat {
		case "kick":
			disp = "Kick"
		case "youtube":
			disp = "YouTube"
		}
		return bot.PlatformActionResult{}, fmt.Errorf(
			"missing %s OAuth permission (%s) — reconnect in Settings → Platforms → %s",
			disp, strings.Join(missing, ", "), disp,
		)
	}

	switch plat {
	case "twitch":
		return s.executeTwitchPlatformAction(ctx, op, req)
	case "youtube":
		return s.executeYouTubePlatformAction(ctx, op, req)
	case "kick":
		return s.executeKickPlatformAction(ctx, op, req)
	default:
		return bot.PlatformActionResult{}, fmt.Errorf("platform actions are not supported on %q", plat)
	}
}

func (s *Session) executeTwitchPlatformAction(ctx context.Context, op string, req bot.PlatformActionRequest) (bot.PlatformActionResult, error) {
	if s.twitchConnector == nil {
		return bot.PlatformActionResult{}, errors.New("twitch connector unavailable")
	}

	switch op {
	case "lookup_user", "lookup_user_by_id":
		target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Target), "@"))
		var (
			info   twitch.UserInfo
			exists bool
			err    error
		)
		if op == "lookup_user_by_id" || strings.EqualFold(strings.TrimSpace(req.Mode), "by_id") {
			info, exists, err = s.twitchConnector.LookupUserByID(ctx, target)
		} else {
			info, exists, err = s.twitchConnector.LookupUser(ctx, target)
		}
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		res := bot.PlatformActionResult{
			ResolvedUser:    info.Login,
			ResolvedDisplay: info.DisplayName,
			ResolvedID:      info.ID,
			ProfileImageURL: info.ProfileImageURL,
			Description:     info.Description,
			BroadcasterType: info.BroadcasterType,
			CreatedAt:       info.CreatedAt,
			UserExists:      &exists,
		}
		if exists && info.ID != "" {
			if chInfo, found, chErr := s.twitchConnector.GetChannelInfo(ctx, info.ID, info.Login); chErr == nil && found {
				res.StreamTitle = chInfo.Title
				res.Category = chInfo.Category
				res.CategoryID = chInfo.CategoryID
				res.Tags = chInfo.Tags
			}
		}
		return res, nil

	case "broadcaster_info":
		info, err := s.twitchConnector.GetBroadcasterInfo(ctx)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{
			ResolvedUser:    info.Login,
			ResolvedDisplay: info.DisplayName,
			ResolvedID:      info.ID,
			StreamTitle:     info.Title,
			Category:        info.Game,
		}, nil

	case "follow_age":
		info, err := s.twitchConnector.GetFollowAge(ctx, req.Target)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		following := info.Following
		return bot.PlatformActionResult{
			ResolvedUser:    info.UserLogin,
			ResolvedDisplay: info.UserName,
			ResolvedID:      info.UserID,
			IsFollowing:     &following,
			FollowedAt:      info.FollowedAt,
		}, nil

	case "shoutout":
		target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Target), "@"))
		if target == "" {
			return bot.PlatformActionResult{}, errors.New("shoutout target username or id is required")
		}
		targetID, targetLogin := "", target
		if strings.EqualFold(strings.TrimSpace(req.Mode), "by_id") {
			targetID, targetLogin = target, ""
		}
		resolvedUser, resolvedID, err := s.twitchConnector.SendShoutoutAs(ctx, targetID, targetLogin, req.SendAs)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{
			ResolvedUser: resolvedUser,
			ResolvedID:   resolvedID,
		}, nil

	case "announcement":
		msg := strings.TrimSpace(req.Text)
		if msg == "" {
			return bot.PlatformActionResult{}, errors.New("announcement message text is required")
		}
		if err := s.twitchConnector.SendAnnouncementAs(ctx, msg, req.Color, req.SendAs); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "toggle_reward":
		rewardKey := strings.TrimSpace(req.RewardID)
		if rewardKey == "" {
			rewardKey = strings.TrimSpace(req.Target)
		}
		resolvedTitle, err := s.twitchConnector.UpdateCustomRewardState(ctx, rewardKey, req.Mode)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{ResolvedTitle: resolvedTitle}, nil

	case "clear_chat":
		if err := s.twitchConnector.ClearChatAs(ctx, req.SendAs); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "chat_mode":
		if err := s.twitchConnector.UpdateChatSettingsAs(ctx, req.Mode, req.Duration, req.SendAs); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "shield_mode":
		active := !strings.EqualFold(strings.TrimSpace(req.Mode), "off")
		if err := s.twitchConnector.SetShieldModeAs(ctx, active, req.SendAs); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "commercial":
		if err := s.twitchConnector.StartCommercial(ctx, req.Duration); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "raid":
		if strings.EqualFold(strings.TrimSpace(req.Mode), "cancel") {
			if err := s.twitchConnector.CancelRaid(ctx); err != nil {
				return bot.PlatformActionResult{}, err
			}
			return bot.PlatformActionResult{}, nil
		}
		target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Target), "@"))
		targetID, targetLogin := "", target
		if strings.EqualFold(strings.TrimSpace(req.Mode), "by_id") {
			targetID, targetLogin = target, ""
		}
		resolvedUser, resolvedID, err := s.twitchConnector.StartRaid(ctx, targetID, targetLogin)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{
			ResolvedUser: resolvedUser,
			ResolvedID:   resolvedID,
		}, nil

	case "create_clip":
		clipURL, err := s.twitchConnector.CreateClip(ctx)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{ClipURL: clipURL}, nil

	case "stream_marker":
		desc := strings.TrimSpace(req.Text)
		if utf8.RuneCountInString(desc) > 140 {
			return bot.PlatformActionResult{}, fmt.Errorf("twitch stream marker description exceeds 140 characters (%d)", utf8.RuneCountInString(desc))
		}
		if err := s.twitchConnector.CreateStreamMarker(ctx, desc); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "update_channel_info":
		title := strings.TrimSpace(req.Text)
		catInput := strings.TrimSpace(req.Category)
		var tags []string
		for _, t := range req.Tags {
			if clean := strings.TrimSpace(t); clean != "" {
				tags = append(tags, clean)
			}
		}
		if title == "" && catInput == "" && len(tags) == 0 {
			return bot.PlatformActionResult{}, errors.New("update channel info requires a title, category, or tag")
		}
		catID := ""
		if catInput != "" {
			if strings.EqualFold(strings.TrimSpace(req.Mode), "game_id") {
				catID = catInput
			} else {
				var err error
				catID, err = s.twitchConnector.ResolveGameID(ctx, catInput)
				if err != nil {
					return bot.PlatformActionResult{}, err
				}
			}
		}
		if err := s.twitchConnector.ModifyChannelInfo(ctx, title, catID, tags); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "create_poll":
		pollID, err := s.twitchConnector.CreatePoll(ctx, req.Text, req.Choices, req.Duration, req.Cost)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{ResolvedID: pollID}, nil

	case "end_poll":
		pollID := strings.TrimSpace(req.ExtraID)
		if pollID == "" {
			pollID = strings.TrimSpace(req.Target)
		}
		if err := s.twitchConnector.EndPoll(ctx, pollID, req.Mode); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "create_prediction":
		predID, err := s.twitchConnector.CreatePrediction(ctx, req.Text, req.Choices, req.Duration)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{ResolvedID: predID}, nil

	case "end_prediction":
		predID := strings.TrimSpace(req.ExtraID)
		if predID == "" {
			predID = strings.TrimSpace(req.Target)
		}
		if err := s.twitchConnector.EndPrediction(ctx, predID, req.Mode, req.Prompt); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "whisper":
		if err := s.twitchConnector.SendWhisperAs(ctx, "", req.Target, req.Text, req.SendAs); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "warn_user":
		reason := strings.TrimSpace(req.Description)
		if reason == "" {
			reason = strings.TrimSpace(req.Text)
		}
		if err := s.twitchConnector.WarnUserAs(ctx, "", req.Target, reason, req.SendAs); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "add_moderator":
		if err := s.twitchConnector.AddModerator(ctx, "", req.Target); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "remove_moderator":
		if err := s.twitchConnector.RemoveModerator(ctx, "", req.Target); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "add_vip":
		if err := s.twitchConnector.AddVIP(ctx, "", req.Target); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "remove_vip":
		if err := s.twitchConnector.RemoveVIP(ctx, "", req.Target); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "list_vips":
		vips, err := s.twitchConnector.ListVIPs(ctx)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		raw, err := json.Marshal(vips)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{JSONResult: string(raw)}, nil

	case "get_clips":
		clipOpts := twitch.ClipQueryOptions{
			StartedAt: strings.TrimSpace(req.Description),
			EndedAt:   strings.TrimSpace(req.Color),
			First:     req.Cost,
		}
		if clipOpts.First <= 0 {
			clipOpts.First = req.Duration
		}
		switch strings.ToLower(strings.TrimSpace(req.Mode)) {
		case "game":
			gID := strings.TrimSpace(req.ExtraID)
			if gID == "" {
				gID = strings.TrimSpace(req.Target)
			}
			clipOpts.GameID = gID
		case "user":
			clipOpts.BroadcasterLogin = strings.TrimSpace(req.Target)
		case "user_id":
			clipOpts.BroadcasterID = strings.TrimSpace(req.Target)
		}
		switch strings.ToLower(strings.TrimSpace(req.ExtraID)) {
		case "featured_true":
			v := true
			clipOpts.IsFeatured = &v
		case "featured_false":
			v := false
			clipOpts.IsFeatured = &v
		}
		clips, err := s.twitchConnector.GetClips(ctx, clipOpts)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		raw, err := json.Marshal(clips)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{JSONResult: string(raw)}, nil

	case "update_reward":
		rewardKey := strings.TrimSpace(req.RewardID)
		if rewardKey == "" {
			rewardKey = strings.TrimSpace(req.Target)
		}
		valInt := req.Cost
		if valInt == 0 {
			valInt = req.Duration
		}
		promptVal := req.Prompt
		if promptVal == "" {
			promptVal = req.Description
		}
		var upd twitch.CustomRewardUpdate
		switch strings.ToLower(strings.TrimSpace(req.Mode)) {
		case "title":
			t := req.Text
			upd.Title = &t
		case "prompt":
			p := promptVal
			upd.Prompt = &p
		case "color":
			clr := strings.TrimSpace(req.Color)
			upd.BackgroundColor = &clr
		case "cost":
			cVal := valInt
			upd.Cost = &cVal
			upd.CostAdditive = req.Additive
		case "cooldown":
			cdVal := valInt
			upd.GlobalCooldownSec = &cdVal
			upd.CooldownAdditive = req.Additive
		case "max_per_stream":
			mps := valInt
			upd.MaxPerStream = &mps
			upd.MaxPerStreamAdditive = req.Additive
		case "max_per_user_per_stream":
			mpups := valInt
			upd.MaxPerUserPerStream = &mpups
			upd.MaxPerUserAdditive = req.Additive
		default: // "all"
			if req.Text != "" {
				t := req.Text
				upd.Title = &t
			}
			if promptVal != "" {
				p := promptVal
				upd.Prompt = &p
			}
			if strings.TrimSpace(req.Color) != "" {
				clr := strings.TrimSpace(req.Color)
				upd.BackgroundColor = &clr
			}
			if valInt > 0 {
				cVal := valInt
				upd.Cost = &cVal
			}
		}
		if err := s.twitchConnector.UpdateCustomReward(ctx, rewardKey, upd); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "automod_resolve":
		msgID := strings.TrimSpace(req.Target)
		if msgID == "" {
			return bot.PlatformActionResult{}, errors.New("held message id is required")
		}
		action := strings.ToUpper(strings.TrimSpace(req.Mode))
		if action == "" {
			action = "ALLOW"
		}
		if err := s.twitchConnector.ResolveAutoModMessage(ctx, msgID, action); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "viewer_count":
		cnt, live, err := s.twitchConnector.GetStreamViewerCount(ctx)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{IntResult: cnt, BoolResult: &live}, nil

	case "follower_count":
		cnt, err := s.twitchConnector.GetFollowerCount(ctx)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{IntResult: cnt}, nil

	case "team_info":
		teams, err := s.twitchConnector.GetChannelTeams(ctx, req.Target)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		raw, err := json.Marshal(teams)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{JSONResult: string(raw)}, nil

	case "random_users":
		chatters, err := s.twitchConnector.GetChatters(ctx, 100)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		want := max(1, req.Count)
		picked := make([]twitch.UserInfo, 0, min(want, len(chatters)))
		if len(chatters) > 0 {
			perm := rand.Perm(len(chatters))
			for i := range min(want, len(chatters)) {
				picked = append(picked, chatters[perm[i]])
			}
		}
		raw, err := json.Marshal(picked)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{JSONResult: string(raw)}, nil

	case "present_user":
		chatters, err := s.twitchConnector.GetChatters(ctx, 100)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		payload := struct {
			Total int              `json:"total"`
			User  *twitch.UserInfo `json:"user,omitempty"`
		}{Total: len(chatters)}
		if len(chatters) > 0 {
			idx := req.Count
			if idx < 0 || idx >= len(chatters) {
				idx = 0
			}
			u := chatters[idx]
			payload.User = &u
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{JSONResult: string(raw)}, nil

	case "toggle_reward_group":
		groupName := strings.TrimSpace(req.Target)
		if groupName == "" {
			return bot.PlatformActionResult{}, errors.New("reward group name is required")
		}
		rewards, err := s.twitchConnector.ListCustomRewards(ctx)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		var matched []twitch.CustomReward
		prefix := "[" + strings.ToLower(groupName) + "]"
		for _, r := range rewards {
			t := strings.TrimSpace(r.Title)
			if strings.EqualFold(t, groupName) || strings.HasPrefix(strings.ToLower(t), prefix) {
				matched = append(matched, r)
			}
		}
		if len(matched) == 0 {
			lowGroup := strings.ToLower(groupName)
			for _, r := range rewards {
				if strings.Contains(strings.ToLower(r.Title), lowGroup) {
					matched = append(matched, r)
				}
			}
		}
		for _, r := range matched {
			if _, updErr := s.twitchConnector.UpdateCustomRewardState(ctx, r.ID, req.Mode); updErr != nil {
				return bot.PlatformActionResult{}, updErr
			}
		}
		return bot.PlatformActionResult{IntResult: len(matched)}, nil

	case "add_channel_tag":
		if err := s.twitchConnector.AddChannelTag(ctx, req.Text); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "remove_channel_tag":
		if err := s.twitchConnector.RemoveChannelTag(ctx, req.Text); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "add_blocked_term":
		if err := s.twitchConnector.AddBlockedTerm(ctx, req.Text); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	default:
		return bot.PlatformActionResult{}, fmt.Errorf("unsupported twitch platform action %q", req.Operation)
	}
}

func (s *Session) executeYouTubePlatformAction(ctx context.Context, op string, req bot.PlatformActionRequest) (bot.PlatformActionResult, error) {
	if s.youtubeConnector == nil {
		return bot.PlatformActionResult{}, errors.New("youtube connector unavailable")
	}
	switch op {
	case "update_broadcast":
		if err := s.youtubeConnector.UpdateBroadcastMetadata(ctx, req.Text, req.Description); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil
	case "ad_break":
		if err := s.youtubeConnector.InsertCuepoint(ctx, req.Duration); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil
	default:
		return bot.PlatformActionResult{}, fmt.Errorf("unsupported youtube platform action %q", req.Operation)
	}
}

func (s *Session) executeKickPlatformAction(ctx context.Context, op string, req bot.PlatformActionRequest) (bot.PlatformActionResult, error) {
	if s.kickConnector == nil {
		return bot.PlatformActionResult{}, errors.New("kick connector unavailable")
	}
	switch op {
	case "lookup_user":
		target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Target), "@"))
		info, exists, err := s.kickConnector.LookupChannel(ctx, target)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		var idStr string
		if info.BroadcasterUserID > 0 {
			idStr = strconv.FormatInt(info.BroadcasterUserID, 10)
		}
		return bot.PlatformActionResult{
			ResolvedUser:    info.Slug,
			ResolvedDisplay: info.Username,
			ResolvedID:      idStr,
			StreamTitle:     info.StreamTitle,
			Category:        info.Category,
			UserExists:      &exists,
		}, nil
	case "update_channel_info":
		if err := s.kickConnector.UpdateChannelInfo(ctx, req.Text, req.Category, req.Tags); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil
	case "toggle_reward":
		rewardKey := strings.TrimSpace(req.RewardID)
		if rewardKey == "" {
			rewardKey = strings.TrimSpace(req.Target)
		}
		resolvedTitle, err := s.kickConnector.UpdateCustomRewardState(ctx, rewardKey, req.Mode)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{ResolvedTitle: resolvedTitle}, nil
	case "ad_break":
		if err := s.kickConnector.StartAdBreak(ctx, req.Duration); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil
	default:
		return bot.PlatformActionResult{}, fmt.Errorf("unsupported kick platform action %q", req.Operation)
	}
}

// LookupBotBroadcasterInfo returns cached broadcaster identity (without blocking network I/O)
// so Bot Automation events and commands expose broadcastUser, broadcastUserName, and broadcastUserId.
func (s *Session) LookupBotBroadcasterInfo(platform string) (id, login, displayName string) {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		plat = "twitch"
	}
	switch plat {
	case "twitch":
		if s.twitchOAuth != nil && s.twitchOAuth.HasToken() {
			uid, ulogin, udisp := s.twitchOAuth.StoredUser()
			if uid != "" || ulogin != "" || udisp != "" {
				return uid, ulogin, udisp
			}
		}
		if s.twitchConnector != nil {
			if ch := strings.TrimSpace(s.twitchConnector.Channel()); ch != "" {
				return "", strings.ToLower(ch), ch
			}
		}
	case "kick":
		if s.kickOAuth != nil && s.kickOAuth.HasToken() {
			if tok, err := s.kickOAuth.LoadToken(); err == nil && tok != nil {
				var idStr string
				if tok.BroadcasterUserID > 0 {
					idStr = strconv.FormatInt(tok.BroadcasterUserID, 10)
				}
				disp := strings.TrimSpace(tok.Username)
				slug := strings.TrimSpace(tok.Slug)
				if disp == "" {
					disp = slug
				}
				if idStr != "" || slug != "" || disp != "" {
					return idStr, slug, disp
				}
			}
		}
		if s.kickConnector != nil {
			if ch := strings.TrimSpace(s.kickConnector.Channel()); ch != "" {
				return "", strings.ToLower(ch), ch
			}
		}
	case "youtube":
		if cfg := s.ConfigSnapshot(); cfg != nil {
			if platCfg, ok := cfg.Platforms["youtube"]; ok {
				if ch := strings.TrimSpace(platCfg.AccountName); ch != "" {
					return "", ch, ch
				}
			}
		}
	}
	return "", "", ""
}

// LookupBotChannelInfo lazily fetches a broadcaster's current or most recent stream title and category
// for Bot Automation template tokens (%user.streamTitle%, %user.category%, %targetUser.streamTitle%, %targetUser.category%).
func (s *Session) LookupBotChannelInfo(ctx context.Context, platform, userID, userLogin string) (bot.ChannelInfo, error) {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		plat = "twitch"
	}
	if plat != "twitch" || s.twitchConnector == nil {
		return bot.ChannelInfo{}, nil
	}
	info, found, err := s.twitchConnector.GetChannelInfo(ctx, userID, userLogin)
	if err != nil {
		return bot.ChannelInfo{}, err
	}
	if !found {
		return bot.ChannelInfo{}, nil
	}
	return bot.ChannelInfo{
		Title:    info.Title,
		Category: info.Category,
	}, nil
}

// ListTwitchCustomRewards fetches the broadcaster's Twitch Channel Points custom rewards when connected via OAuth.
func (s *Session) ListTwitchCustomRewards(ctx context.Context) ([]twitch.CustomReward, error) {
	if s.twitchConnector == nil {
		return nil, errors.New("twitch connector unavailable")
	}
	return s.twitchConnector.ListCustomRewards(ctx)
}

// ListKickCustomRewards fetches Kick channel rewards when connected via OAuth.
func (s *Session) ListKickCustomRewards(ctx context.Context) ([]kick.CustomReward, error) {
	if s.kickConnector == nil {
		return nil, errors.New("kick connector unavailable")
	}
	return s.kickConnector.ListCustomRewards(ctx)
}

// ListTikTokGifts returns a sorted snapshot of known and live room TikTok gifts.
func (s *Session) ListTikTokGifts() []tiktok.GiftCatalogEntry {
	if s.tiktokConnector == nil || s.tiktokConnector.Catalog() == nil {
		return nil
	}
	return s.tiktokConnector.Catalog().List()
}

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
	"github.com/mrpoundsign/TownCrier/pkg/platform/youtube"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)
func (s *Session) getBotVarProto(req *pluginv1.GetVarRequest) (*pluginv1.ActionValue, bool, error) {
	if s.botEngine == nil || s.botEngine.Store() == nil || req == nil {
		return nil, false, errors.New("bot store unavailable")
	}
	st := s.botEngine.Store()
	switch req.GetScope() {
	case pluginv1.VarScope_VAR_SCOPE_USER_PERSISTENT:
		v, ok := st.GetUserVar(req.GetPlatform(), req.GetUserId(), req.GetKey())
		if !ok {
			return nil, false, nil
		}
		return botVarToActionValue(v.Kind, v.Value), true, nil
	case pluginv1.VarScope_VAR_SCOPE_GLOBAL_EPHEMERAL:
		v, ok := st.GetGlobalVar(req.GetKey(), true)
		if !ok {
			return nil, false, nil
		}
		return botVarToActionValue(v.Kind, v.Value), true, nil
	default:
		v, ok := st.GetGlobalVar(req.GetKey(), false)
		if !ok {
			return nil, false, nil
		}
		return botVarToActionValue(v.Kind, v.Value), true, nil
	}
}

func (s *Session) setBotVarProto(req *pluginv1.SetVarRequest) error {
	if s.botEngine == nil || s.botEngine.Store() == nil || req == nil {
		return errors.New("bot store unavailable")
	}
	st := s.botEngine.Store()
	if req.GetDelete() {
		switch req.GetScope() {
		case pluginv1.VarScope_VAR_SCOPE_USER_PERSISTENT:
			return st.DeleteUserVar(req.GetPlatform(), req.GetUserId(), req.GetKey())
		case pluginv1.VarScope_VAR_SCOPE_GLOBAL_EPHEMERAL:
			return st.DeleteGlobalVar(req.GetKey(), true)
		default:
			return st.DeleteGlobalVar(req.GetKey(), false)
		}
	}

	kind, val := botActionValueToKindAndString(req.GetValue())
	switch req.GetScope() {
	case pluginv1.VarScope_VAR_SCOPE_USER_PERSISTENT:
		return st.SetUserVar(req.GetPlatform(), req.GetUserId(), req.GetKey(), kind, val)
	case pluginv1.VarScope_VAR_SCOPE_GLOBAL_EPHEMERAL:
		return st.SetGlobalVar(req.GetKey(), kind, val, true)
	default:
		return st.SetGlobalVar(req.GetKey(), kind, val, false)
	}
}

func botActionValueToString(v *pluginv1.ActionValue) string {
	_, s := botActionValueToKindAndString(v)
	return s
}

func botActionValueToKindAndString(v *pluginv1.ActionValue) (string, string) {
	if v == nil || v.Kind == nil {
		return "string", ""
	}
	switch k := v.Kind.(type) {
	case *pluginv1.ActionValue_IntVal:
		return "int", strconv.FormatInt(k.IntVal, 10)
	case *pluginv1.ActionValue_DoubleVal:
		return "float", strconv.FormatFloat(k.DoubleVal, 'f', -1, 64)
	case *pluginv1.ActionValue_BoolVal:
		return "bool", strconv.FormatBool(k.BoolVal)
	case *pluginv1.ActionValue_StringVal:
		return "string", k.StringVal
	default:
		return "string", ""
	}
}

func botVarToActionValue(kind, val string) *pluginv1.ActionValue {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "int", "integer":
		if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil {
			return &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_IntVal{IntVal: n}}
		}
	case "float", "double", "number":
		if f, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil {
			return &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_DoubleVal{DoubleVal: f}}
		}
	case "bool", "boolean":
		if b, err := strconv.ParseBool(strings.TrimSpace(val)); err == nil {
			return &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_BoolVal{BoolVal: b}}
		}
	}
	return &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_StringVal{StringVal: val}}
}

func (s *Session) handlePluginOBS(ctx context.Context, req *pluginv1.OBSRequest) (*pluginv1.OBSResponse, error) {
	if s.botEngine == nil || s.botEngine.OBSClient() == nil {
		return nil, errors.New("obs client unavailable")
	}
	client := s.botEngine.OBSClient()
	op := strings.ToLower(strings.TrimSpace(req.GetOperation()))
	if op == "" {
		op = "raw"
	}
	switch op {
	case "status":
		return &pluginv1.OBSResponse{
			Connected:        client.IsConnected(),
			CurrentScene:     client.CurrentProgramScene(),
			ResponseDataJson: "{}",
		}, nil
	case "connect":
		if err := s.botEngine.ConnectOBS(ctx); err != nil {
			return nil, err
		}
		return &pluginv1.OBSResponse{
			Connected:        client.IsConnected(),
			CurrentScene:     client.CurrentProgramScene(),
			ResponseDataJson: "{}",
		}, nil
	case "disconnect":
		s.botEngine.DisconnectOBS()
		return &pluginv1.OBSResponse{
			Connected:        client.IsConnected(),
			CurrentScene:     client.CurrentProgramScene(),
			ResponseDataJson: "{}",
		}, nil
	case "raw":
		respData, err := client.CustomRequest(ctx, req.GetRequestType(), req.GetRequestDataJson())
		if err != nil {
			return nil, err
		}
		jsonStr := "{}"
		if len(respData) > 0 {
			if raw, mErr := json.Marshal(respData); mErr == nil {
				jsonStr = string(raw)
			}
		}
		return &pluginv1.OBSResponse{
			Connected:        client.IsConnected(),
			CurrentScene:     client.CurrentProgramScene(),
			ResponseDataJson: jsonStr,
		}, nil
	default:
		return nil, fmt.Errorf("unsupported obs operation %q", req.GetOperation())
	}
}

func (s *Session) handlePluginPlaySound(ctx context.Context, req *pluginv1.PlaySoundRequest) (*pluginv1.PlaySoundResponse, error) {
	dur, err := s.PlaySoundFileWithOptions(ctx, req.GetFilePath(), req.GetVolume(), req.GetFinishBeforeContinuing())
	if err != nil {
		return nil, err
	}
	return &pluginv1.PlaySoundResponse{DurationSeconds: dur}, nil
}

func (s *Session) handlePluginGroup(req *pluginv1.GroupRequest) (*pluginv1.GroupResponse, error) {
	if s.botEngine == nil || s.botEngine.Store() == nil {
		return nil, errors.New("bot store unavailable")
	}
	st := s.botEngine.Store()
	op := strings.ToLower(strings.TrimSpace(req.GetOperation()))
	grp := strings.TrimSpace(req.GetGroupName())
	plat := strings.ToLower(strings.TrimSpace(req.GetPlatform()))
	if plat == "" {
		plat = "twitch"
	}
	uid := strings.TrimSpace(req.GetUserId())
	uname := strings.TrimSpace(req.GetUserName())

	switch op {
	case "exists":
		return &pluginv1.GroupResponse{Result: st.GroupExists(grp)}, nil
	case "add_group":
		if err := st.AddGroup(grp); err != nil {
			return nil, err
		}
		return &pluginv1.GroupResponse{Result: true}, nil
	case "delete_group":
		if err := st.DeleteGroup(grp); err != nil {
			return nil, err
		}
		return &pluginv1.GroupResponse{Result: true}, nil
	case "clear_group":
		if err := st.ClearGroup(grp); err != nil {
			return nil, err
		}
		return &pluginv1.GroupResponse{Result: true}, nil
	case "list_groups":
		return &pluginv1.GroupResponse{Result: true, Groups: st.ListGroups()}, nil
	case "add_user":
		if uid == "" {
			uid = strings.ToLower(strings.TrimPrefix(uname, "@"))
		}
		if err := st.AddUserToGroup(grp, plat, uid, uname); err != nil {
			return nil, err
		}
		return &pluginv1.GroupResponse{Result: true}, nil
	case "remove_user":
		var err error
		if uid != "" {
			err = st.RemoveUserFromGroup(grp, plat, uid)
		} else {
			err = st.RemoveUserFromGroupByName(grp, plat, uname)
		}
		if err != nil {
			return nil, err
		}
		return &pluginv1.GroupResponse{Result: true}, nil
	case "in_group":
		var ok bool
		if uid != "" {
			ok = st.IsUserInGroup(grp, plat, uid)
			if !ok && uname != "" {
				ok = st.IsUserInGroupByName(grp, plat, uname)
			}
		} else {
			ok = st.IsUserInGroupByName(grp, plat, uname)
		}
		return &pluginv1.GroupResponse{Result: ok}, nil
	case "list_members":
		members := st.ListGroupMembers(grp)
		out := make([]*pluginv1.GroupMemberInfo, 0, len(members))
		for _, m := range members {
			out = append(out, &pluginv1.GroupMemberInfo{
				GroupName: m.GroupName,
				Platform:  m.Platform,
				UserId:    m.UserID,
				UserName:  m.UserName,
			})
		}
		return &pluginv1.GroupResponse{Result: true, Members: out}, nil
	default:
		return nil, fmt.Errorf("unsupported group operation %q", req.GetOperation())
	}
}

func (s *Session) handlePluginListVars(req *pluginv1.ListVarsRequest) (*pluginv1.ListVarsResponse, error) {
	if s.botEngine == nil || s.botEngine.Store() == nil {
		return nil, errors.New("bot store unavailable")
	}
	st := s.botEngine.Store()
	if req.GetDeleteAll() && req.GetScope() == pluginv1.VarScope_VAR_SCOPE_USER_PERSISTENT {
		if err := st.DeleteAllUserVarsByKey(req.GetPlatform(), req.GetKey()); err != nil {
			return nil, err
		}
		return &pluginv1.ListVarsResponse{}, nil
	}

	var items []*pluginv1.VarItem
	switch req.GetScope() {
	case pluginv1.VarScope_VAR_SCOPE_USER_PERSISTENT:
		entries := st.ListUserVarsByKey(req.GetPlatform(), req.GetKey())
		items = make([]*pluginv1.VarItem, 0, len(entries))
		for _, e := range entries {
			items = append(items, &pluginv1.VarItem{
				Platform:      e.Platform,
				UserId:        e.UserID,
				Key:           e.Key,
				Value:         botVarToActionValue(e.Kind, e.Value),
				UpdatedAtUnix: e.UpdatedAt,
			})
		}
	case pluginv1.VarScope_VAR_SCOPE_GLOBAL_EPHEMERAL:
		entries := st.ListGlobalVars(true)
		items = make([]*pluginv1.VarItem, 0, len(entries))
		for _, e := range entries {
			items = append(items, &pluginv1.VarItem{
				Key:           e.Key,
				Value:         botVarToActionValue(e.Kind, e.Value),
				UpdatedAtUnix: e.UpdatedAt,
			})
		}
	default:
		entries := st.ListGlobalVars(false)
		items = make([]*pluginv1.VarItem, 0, len(entries))
		for _, e := range entries {
			items = append(items, &pluginv1.VarItem{
				Key:           e.Key,
				Value:         botVarToActionValue(e.Kind, e.Value),
				UpdatedAtUnix: e.UpdatedAt,
			})
		}
	}
	return &pluginv1.ListVarsResponse{Items: items}, nil
}

func (s *Session) handlePluginPlatformAction(ctx context.Context, pluginUUID string, req *pluginv1.PlatformActionRequest) (*pluginv1.PlatformActionResponse, error) {
	plat := strings.ToLower(strings.TrimSpace(req.GetPlatform()))
	if plat == "" {
		plat = "twitch"
	}
	op, ok := pluginhost.NormalizePlatformActionOp(req.GetOperation())
	if !ok {
		return nil, errors.New("platform action operation must be ASCII")
	}
	switch op {
	case "broadcaster_cached":
		id, login, disp := s.LookupBotBroadcasterInfo(plat)
		return &pluginv1.PlatformActionResponse{
			ResolvedId:      id,
			ResolvedUser:    login,
			ResolvedDisplay: disp,
			UserExists:      id != "" || login != "" || disp != "",
		}, nil
	case "bot_info":
		if plat == "twitch" && s.twitchBotOAuth != nil && s.twitchBotOAuth.HasToken() {
			id, login, disp := s.twitchBotOAuth.StoredUser()
			if id != "" || login != "" || disp != "" {
				return &pluginv1.PlatformActionResponse{
					ResolvedId:      id,
					ResolvedUser:    login,
					ResolvedDisplay: disp,
					UserExists:      true,
				}, nil
			}
		}
		id, login, disp := s.LookupBotBroadcasterInfo(plat)
		return &pluginv1.PlatformActionResponse{
			ResolvedId:      id,
			ResolvedUser:    login,
			ResolvedDisplay: disp,
			UserExists:      id != "" || login != "" || disp != "",
		}, nil
	case "list_rewards":
		var out []*pluginv1.PlatformRewardInfo
		switch plat {
		case "twitch":
			rewards, err := s.ListTwitchCustomRewards(ctx)
			if err != nil {
				return nil, err
			}
			out = make([]*pluginv1.PlatformRewardInfo, 0, len(rewards))
			for _, r := range rewards {
				out = append(out, &pluginv1.PlatformRewardInfo{
					Id:            r.ID,
					Title:         r.Title,
					Prompt:        r.Prompt,
					Cost:          int32(r.Cost),
					InputRequired: r.IsUserInputRequired,
					Paused:        r.IsPaused,
					Enabled:       r.IsEnabled,
				})
			}
		case "kick":
			rewards, err := s.ListKickCustomRewards(ctx)
			if err != nil {
				return nil, err
			}
			out = make([]*pluginv1.PlatformRewardInfo, 0, len(rewards))
			for _, r := range rewards {
				out = append(out, &pluginv1.PlatformRewardInfo{
					Id:            r.ID,
					Title:         r.Title,
					Prompt:        r.Prompt,
					Cost:          int32(r.Cost),
					InputRequired: r.IsUserInputRequired,
					Paused:        r.IsPaused,
					Enabled:       r.IsEnabled,
				})
			}
		default:
			return nil, fmt.Errorf("list_rewards not supported on platform %q", plat)
		}
		return &pluginv1.PlatformActionResponse{Rewards: out}, nil
	case "redemption_status":
		if err := s.UpdatePlatformRedemptionStatus(ctx, plat, req.GetRewardId(), req.GetRedemptionId(), req.GetMode()); err != nil {
			return nil, err
		}
		return &pluginv1.PlatformActionResponse{UserExists: true}, nil
	case "oauth_credentials":
		if plat != "twitch" {
			return nil, fmt.Errorf("oauth_credentials not supported on platform %q", plat)
		}
		if strings.TrimSpace(pluginUUID) != StreamerBotCSharpDefaultUUID {
			return nil, errors.New("oauth_credentials is restricted to the Streamer.bot C# sidecar plugin")
		}
		cfg := s.ConfigSnapshot()
		if cfg == nil || !cfg.Bot.StreamerBot.AllowCSharpOAuthCredentials {
			return nil, errors.New("oauth_credentials is disabled; enable explicit opt-in in Bot → SB Compat settings")
		}
		if s.pluginMgr == nil {
			return nil, errors.New("oauth_credentials requires an active plugin manager")
		}
		if err := s.pluginMgr.AuthorizeRunningPluginOAuth(pluginUUID); err != nil {
			return nil, err
		}
		clientID := twitch.DefaultTwitchClientID
		var token string
		if s.twitchOAuth != nil {
			if cid := strings.TrimSpace(s.twitchOAuth.ClientID()); cid != "" {
				clientID = cid
			}
			if s.twitchOAuth.HasToken() {
				if tok, tokErr := s.twitchOAuth.GetValidAccessToken(ctx); tokErr == nil {
					token = tok
				}
			}
		}
		raw, mErr := json.Marshal(map[string]string{
			"token":    token,
			"clientId": clientID,
		})
		if mErr != nil {
			return nil, mErr
		}
		return &pluginv1.PlatformActionResponse{
			JsonResult: string(raw),
			UserExists: token != "",
		}, nil
	case "monitored_broadcasts":
		if plat != "youtube" {
			return nil, fmt.Errorf("monitored_broadcasts not supported on platform %q", plat)
		}
		var streams []youtube.StreamInfo
		if s.youtubeConnector != nil {
			streams = s.youtubeConnector.ActiveStreams()
		}
		channelID, _, _ := s.LookupBotBroadcasterInfo("youtube")
		if s.youtubeOAuth != nil && s.youtubeOAuth.HasToken() {
			if tok, tokErr := s.youtubeOAuth.LoadToken(); tokErr == nil && tok != nil && strings.TrimSpace(tok.ChannelID) != "" {
				channelID = strings.TrimSpace(tok.ChannelID)
			}
		}
		raw, mErr := marshalYouTubeMonitoredBroadcasts(streams, channelID)
		if mErr != nil {
			return nil, mErr
		}
		return &pluginv1.PlatformActionResponse{
			JsonResult: raw,
			UserExists: len(streams) > 0,
		}, nil
	case "send_notification":
		s.sendOSNotification(req.GetText(), req.GetDescription())
		return &pluginv1.PlatformActionResponse{UserExists: true}, nil
	case "discord_webhook":
		webhookURL := strings.TrimSpace(req.GetTarget())
		lowURL := strings.ToLower(webhookURL)
		if !strings.HasPrefix(lowURL, "https://") && !strings.HasPrefix(lowURL, "http://") {
			return &pluginv1.PlatformActionResponse{UserExists: false}, nil
		}
		payload := map[string]string{"content": req.GetText()}
		if uname := strings.TrimSpace(req.GetDescription()); uname != "" {
			payload["username"] = uname
		}
		if avatar := strings.TrimSpace(req.GetPrompt()); avatar != "" {
			payload["avatar_url"] = avatar
		}
		rawBody, mErr := json.Marshal(payload)
		if mErr != nil {
			return nil, mErr
		}
		httpReq, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(rawBody))
		if reqErr != nil {
			return &pluginv1.PlatformActionResponse{UserExists: false}, nil
		}
		httpReq.Header.Set("Content-Type", "application/json")
		client := &http.Client{Timeout: 10 * time.Second}
		resp, doErr := client.Do(httpReq)
		if doErr != nil {
			return &pluginv1.PlatformActionResponse{UserExists: false}, nil
		}
		_ = resp.Body.Close()
		return &pluginv1.PlatformActionResponse{
			UserExists: resp.StatusCode >= 200 && resp.StatusCode < 300,
		}, nil
	case "reward_user_counters":
		if s.botEngine == nil || s.botEngine.Store() == nil {
			return &pluginv1.PlatformActionResponse{JsonResult: "[]"}, nil
		}
		counters := s.botEngine.Store().GetRewardUserCounters(req.GetRewardId())
		raw, mErr := json.Marshal(counters)
		if mErr != nil {
			return nil, mErr
		}
		return &pluginv1.PlatformActionResponse{JsonResult: string(raw)}, nil
	case "increment_users_var":
		if s.botEngine == nil || s.botEngine.Store() == nil {
			return nil, errors.New("bot store unavailable")
		}
		delta, err := strconv.ParseFloat(strings.TrimSpace(req.GetText()), 64)
		if err != nil {
			return nil, fmt.Errorf("invalid increment delta %q: %w", req.GetText(), err)
		}
		if err := s.botEngine.Store().IncrementUsersVar(plat, req.GetChoices(), req.GetTarget(), delta); err != nil {
			return nil, err
		}
		return &pluginv1.PlatformActionResponse{UserExists: true}, nil
	case "increment_all_users_var":
		if s.botEngine == nil || s.botEngine.Store() == nil {
			return nil, errors.New("bot store unavailable")
		}
		delta, err := strconv.ParseFloat(strings.TrimSpace(req.GetText()), 64)
		if err != nil {
			return nil, fmt.Errorf("invalid increment delta %q: %w", req.GetText(), err)
		}
		if err := s.botEngine.Store().IncrementAllUsersVar(plat, req.GetTarget(), delta); err != nil {
			return nil, err
		}
		return &pluginv1.PlatformActionResponse{UserExists: true}, nil
	case "quote_add":
		if s.botEngine == nil || s.botEngine.Store() == nil {
			return nil, errors.New("bot store unavailable")
		}
		var userID, userName string
		if strings.EqualFold(strings.TrimSpace(req.GetMode()), "by_id") {
			userID = strings.TrimSpace(req.GetTarget())
		} else {
			userName = strings.TrimSpace(req.GetTarget())
		}
		id, err := s.botEngine.Store().AddQuote(plat, userID, userName, req.GetCategory(), req.GetText())
		if err != nil {
			return nil, err
		}
		return &pluginv1.PlatformActionResponse{
			ResolvedId: strconv.Itoa(id),
			UserExists: true,
		}, nil
	case "quote_get":
		if s.botEngine == nil || s.botEngine.Store() == nil {
			return &pluginv1.PlatformActionResponse{UserExists: false}, nil
		}
		entry, ok := s.botEngine.Store().GetQuote(int(req.GetCost()))
		if !ok {
			return &pluginv1.PlatformActionResponse{UserExists: false}, nil
		}
		raw, mErr := json.Marshal(entry)
		if mErr != nil {
			return nil, mErr
		}
		return &pluginv1.PlatformActionResponse{
			JsonResult: string(raw),
			UserExists: true,
		}, nil
	case "quote_count":
		if s.botEngine == nil || s.botEngine.Store() == nil {
			return &pluginv1.PlatformActionResponse{ResolvedId: "0", UserExists: true}, nil
		}
		return &pluginv1.PlatformActionResponse{
			ResolvedId: strconv.Itoa(s.botEngine.Store().QuoteCount()),
			UserExists: true,
		}, nil
	case "quote_delete":
		if s.botEngine == nil || s.botEngine.Store() == nil {
			return &pluginv1.PlatformActionResponse{UserExists: false}, nil
		}
		deleted, err := s.botEngine.Store().DeleteQuote(int(req.GetCost()))
		if err != nil {
			return nil, err
		}
		return &pluginv1.PlatformActionResponse{UserExists: deleted}, nil
	case "deck_visual_set":
		if s.botEngine == nil {
			return nil, errors.New("bot engine unavailable")
		}
		buttonID := strings.TrimSpace(req.GetTarget())
		if buttonID == "" {
			return nil, errors.New("buttonId is required")
		}
		var vis bot.ActionVisual
		if existing, ok := s.botEngine.ActionVisual(buttonID); ok {
			vis = existing
		} else {
			var foundAct *config.BotActionDef
			if cfg := s.ConfigSnapshot(); cfg != nil {
				for i := range cfg.Bot.Actions {
					if cfg.Bot.Actions[i].ID == buttonID || strings.EqualFold(cfg.Bot.Actions[i].Name, buttonID) {
						cp := cfg.Bot.Actions[i]
						foundAct = &cp
						buttonID = cp.ID
						break
					}
				}
			}
			if foundAct != nil {
				vis = bot.DefaultBotActionVisual(*foundAct)
			} else {
				vis = bot.ActionVisual{
					Title:           buttonID,
					Color:           bot.DefaultBotDeckColor,
					BackgroundColor: bot.DefaultBotDeckBg,
					Icon:            bot.DefaultBotDeckIcon,
				}
			}
		}
		switch strings.ToLower(strings.TrimSpace(req.GetMode())) {
		case "title":
			vis.Title = req.GetText()
		case "background_color":
			if clr := strings.TrimSpace(req.GetColor()); clr != "" {
				vis.BackgroundColor = clr
			}
		case "value":
			vis.Subtitle = req.GetText()
		}
		fb := vis.Subtitle
		if fb == "" {
			fb = vis.Title
		}
		vis.FeedbackValue = fb
		vis.Image = bot.RenderBotDeckTileSVG(vis.Icon, vis.Color, vis.BackgroundColor, vis.Title, vis.Subtitle, vis.State)
		s.botEngine.SetActionVisual(buttonID, vis)
		return &pluginv1.PlatformActionResponse{UserExists: true}, nil
	}

	res, err := s.ExecutePlatformAction(ctx, bot.PlatformActionRequest{
		Platform:    plat,
		Operation:   op,
		Mode:        req.GetMode(),
		Target:      req.GetTarget(),
		RewardID:    req.GetRewardId(),
		Text:        req.GetText(),
		Description: req.GetDescription(),
		Color:       req.GetColor(),
		SendAs:      req.GetSendAs(),
		Category:    req.GetCategory(),
		Tags:        req.GetTags(),
		Duration:    int(req.GetDuration()),
		Choices:     req.GetChoices(),
		Cost:        int(req.GetCost()),
		Prompt:      req.GetPrompt(),
		Additive:    req.GetAdditive(),
		ExtraID:     req.GetExtraId(),
	})
	if err != nil {
		return nil, err
	}
	out := &pluginv1.PlatformActionResponse{
		ClipUrl:         res.ClipURL,
		ResolvedUser:    res.ResolvedUser,
		ResolvedDisplay: res.ResolvedDisplay,
		ResolvedId:      res.ResolvedID,
		ResolvedTitle:   res.ResolvedTitle,
		StreamTitle:     res.StreamTitle,
		Category:        res.Category,
		CategoryId:      res.CategoryID,
		Tags:            res.Tags,
		ProfileImageUrl: res.ProfileImageURL,
		Description:     res.Description,
		BroadcasterType: res.BroadcasterType,
		CreatedAt:       res.CreatedAt,
		JsonResult:      res.JSONResult,
	}
	if res.UserExists != nil {
		out.UserExists = *res.UserExists
	}
	if res.IsFollowing != nil {
		out.IsFollowing = *res.IsFollowing
	}
	if !res.FollowedAt.IsZero() {
		out.FollowedAtUnix = res.FollowedAt.Unix()
	}
	return out, nil
}

type sbYouTubeBroadcast struct {
	ID         string `json:"id"`
	ChannelID  string `json:"channelId"`
	LiveChatID string `json:"liveChatId"`
	Title      string `json:"title"`
	Status     string `json:"status"`
}

func marshalYouTubeMonitoredBroadcasts(streams []youtube.StreamInfo, channelID string) (string, error) {
	items := make([]sbYouTubeBroadcast, 0, len(streams))
	for _, st := range streams {
		items = append(items, sbYouTubeBroadcast{
			ID:         st.VideoID,
			ChannelID:  channelID,
			LiveChatID: st.LiveChatID,
			Title:      st.Title,
			Status:     "live",
		})
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func resolveBotControlEnabled(mode string, current bool) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "enable", "enabled", "true", "on", "1":
		return true
	case "disable", "disabled", "false", "off", "0":
		return false
	case "toggle":
		return !current
	default:
		return current
	}
}

func (s *Session) handleBotControlSubAction(req bot.BotControlRequest) (bool, error) {
	if s.botEngine == nil {
		return false, errors.New("bot engine unavailable")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	return s.setBotTargetEnabled(req.Operation, req.Target, func(cur bool) bool {
		return resolveBotControlEnabled(mode, cur)
	})
}

func (s *Session) setBotTargetEnabled(op, target string, nextFn func(bool) bool) (bool, error) {
	if s.botEngine == nil {
		return false, errors.New("bot engine unavailable")
	}
	normOp := strings.ToLower(strings.TrimSpace(op))
	needle := strings.TrimSpace(target)
	if needle == "" {
		return false, nil
	}
	matched := false
	err := s.UpdateConfig(func(c *config.Config) {
		switch normOp {
		case "set_action_enabled":
			for i := range c.Bot.Actions {
				if c.Bot.Actions[i].ID == needle || strings.EqualFold(c.Bot.Actions[i].Name, needle) {
					c.Bot.Actions[i].Enabled = nextFn(c.Bot.Actions[i].Enabled)
					matched = true
				}
			}
		case "set_action_group_enabled":
			for i := range c.Bot.Actions {
				if strings.EqualFold(strings.TrimSpace(c.Bot.Actions[i].Group), needle) {
					c.Bot.Actions[i].Enabled = nextFn(c.Bot.Actions[i].Enabled)
					matched = true
				}
			}
		case "set_command_enabled":
			for i := range c.Bot.Commands {
				cmd := &c.Bot.Commands[i]
				if cmd.ID == needle || strings.EqualFold(cmd.Name, needle) || strings.EqualFold(cmd.Trigger, needle) {
					cmd.Enabled = nextFn(cmd.Enabled)
					matched = true
				}
			}
		case "set_timer_enabled":
			for i := range c.Bot.Timers {
				if c.Bot.Timers[i].ID == needle || strings.EqualFold(c.Bot.Timers[i].Name, needle) {
					c.Bot.Timers[i].Enabled = nextFn(c.Bot.Timers[i].Enabled)
					matched = true
				}
			}
		}
	})
	if err != nil {
		return false, err
	}
	if matched {
		s.botEngine.SyncConfig()
	}
	return matched, nil
}

func (s *Session) handlePluginBotControl(req *pluginv1.BotControlRequest) (*pluginv1.BotControlResponse, error) {
	if s.botEngine == nil {
		return nil, errors.New("bot engine unavailable")
	}
	op := strings.ToLower(strings.TrimSpace(req.GetOperation()))
	target := strings.TrimSpace(req.GetTarget())

	matchAction := func(a config.BotActionDef, needle string) bool {
		return a.ID == needle || strings.EqualFold(a.Name, needle)
	}
	matchCommand := func(c config.BotCommandDef, needle string) bool {
		return c.ID == needle || strings.EqualFold(c.Name, needle) || strings.EqualFold(c.Trigger, needle)
	}
	matchTimer := func(tm config.BotTimerDef, needle string) bool {
		return tm.ID == needle || strings.EqualFold(tm.Name, needle)
	}

	switch op {
	case "action_exists":
		cfg := s.ConfigSnapshot()
		if cfg == nil {
			return &pluginv1.BotControlResponse{}, nil
		}
		for _, a := range cfg.Bot.Actions {
			if matchAction(a, target) {
				return &pluginv1.BotControlResponse{Result: true}, nil
			}
		}
		return &pluginv1.BotControlResponse{Result: false}, nil

	case "list_actions":
		cfg := s.ConfigSnapshot()
		if cfg == nil {
			return &pluginv1.BotControlResponse{}, nil
		}
		out := make([]*pluginv1.BotActionInfo, 0, len(cfg.Bot.Actions))
		for _, a := range cfg.Bot.Actions {
			out = append(out, &pluginv1.BotActionInfo{
				Id:      a.ID,
				Name:    a.Name,
				Enabled: a.Enabled,
				Group:   a.Group,
				QueueId: a.QueueID,
			})
		}
		return &pluginv1.BotControlResponse{Result: true, Actions: out}, nil

	case "set_action_enabled", "set_action_group_enabled", "set_command_enabled", "set_timer_enabled":
		matched, err := s.setBotTargetEnabled(op, target, func(bool) bool { return req.GetEnabled() })
		if err != nil {
			return nil, err
		}
		return &pluginv1.BotControlResponse{Result: matched}, nil

	case "list_commands":
		cfg := s.ConfigSnapshot()
		if cfg == nil {
			return &pluginv1.BotControlResponse{}, nil
		}
		out := make([]*pluginv1.BotCommandInfo, 0, len(cfg.Bot.Commands))
		for _, cmd := range cfg.Bot.Commands {
			triggers := make([]string, 0, 1+len(cmd.Aliases))
			if strings.TrimSpace(cmd.Trigger) != "" {
				triggers = append(triggers, cmd.Trigger)
			}
			for _, al := range cmd.Aliases {
				if strings.TrimSpace(al) != "" {
					triggers = append(triggers, al)
				}
			}
			name := cmd.Name
			if strings.TrimSpace(name) == "" {
				name = cmd.Trigger
			}
			out = append(out, &pluginv1.BotCommandInfo{
				Id:            cmd.ID,
				Name:          name,
				Enabled:       cmd.Enabled,
				Group:         cmd.Group,
				MatchMode:     cmd.MatchMode,
				Triggers:      triggers,
				CaseSensitive: cmd.CaseSensitive,
			})
		}
		return &pluginv1.BotControlResponse{Result: true, Commands: out}, nil

	case "command_reset_global_cooldown":
		return &pluginv1.BotControlResponse{Result: s.botEngine.ResetCommandGlobalCooldown(target)}, nil

	case "command_add_global_cooldown":
		return &pluginv1.BotControlResponse{Result: s.botEngine.AddCommandGlobalCooldown(target, int(req.GetValue()))}, nil

	case "command_reset_user_cooldown":
		return &pluginv1.BotControlResponse{Result: s.botEngine.ResetCommandUserCooldown(target, req.GetPlatform(), req.GetUserId())}, nil

	case "command_add_user_cooldown":
		return &pluginv1.BotControlResponse{Result: s.botEngine.AddCommandUserCooldown(target, req.GetPlatform(), req.GetUserId(), int(req.GetValue()))}, nil

	case "command_reset_all_user_cooldowns":
		return &pluginv1.BotControlResponse{Result: s.botEngine.ResetCommandAllUserCooldowns(target)}, nil

	case "command_set_global_cooldown_duration":
		matched := false
		val := max(0, int(req.GetValue()))
		if err := s.UpdateConfig(func(c *config.Config) {
			for i := range c.Bot.Commands {
				if matchCommand(c.Bot.Commands[i], target) {
					c.Bot.Commands[i].GlobalCooldownSec = val
					matched = true
				}
			}
		}); err != nil {
			return nil, err
		}
		if matched {
			s.botEngine.SyncConfig()
		}
		return &pluginv1.BotControlResponse{Result: matched}, nil

	case "command_set_user_cooldown_duration":
		matched := false
		val := max(0, int(req.GetValue()))
		if err := s.UpdateConfig(func(c *config.Config) {
			for i := range c.Bot.Commands {
				if matchCommand(c.Bot.Commands[i], target) {
					c.Bot.Commands[i].UserCooldownSec = val
					matched = true
				}
			}
		}); err != nil {
			return nil, err
		}
		if matched {
			s.botEngine.SyncConfig()
		}
		return &pluginv1.BotControlResponse{Result: matched}, nil

	case "get_timer_state":
		cfg := s.ConfigSnapshot()
		if cfg == nil {
			return &pluginv1.BotControlResponse{}, nil
		}
		for _, tm := range cfg.Bot.Timers {
			if matchTimer(tm, target) {
				return &pluginv1.BotControlResponse{Result: tm.Enabled}, nil
			}
		}
		return &pluginv1.BotControlResponse{Result: false}, nil

	case "set_timer_interval":
		matched := false
		val := max(1, int(req.GetValue()))
		if err := s.UpdateConfig(func(c *config.Config) {
			for i := range c.Bot.Timers {
				if matchTimer(c.Bot.Timers[i], target) {
					c.Bot.Timers[i].IntervalSeconds = val
					matched = true
				}
			}
		}); err != nil {
			return nil, err
		}
		if matched {
			s.botEngine.SyncConfig()
		}
		return &pluginv1.BotControlResponse{Result: matched}, nil

	case "pause_queue":
		return &pluginv1.BotControlResponse{Result: s.botEngine.PauseQueue(target)}, nil

	case "resume_queue":
		return &pluginv1.BotControlResponse{Result: s.botEngine.ResumeQueue(target, req.GetClear())}, nil

	case "pause_all_queues":
		s.botEngine.PauseAllQueues()
		return &pluginv1.BotControlResponse{Result: true}, nil

	case "resume_all_queues":
		s.botEngine.ResumeAllQueues(req.GetClear())
		return &pluginv1.BotControlResponse{Result: true}, nil

	default:
		return nil, fmt.Errorf("unsupported bot_control operation %q", req.GetOperation())
	}
}

// SetNotificationHandler registers the desktop UI handler used by bot OS notification sub-actions.
func (s *Session) SetNotificationHandler(fn func(title, body string)) {
	s.notifyMu.Lock()
	s.notifyHandler = fn
	s.notifyMu.Unlock()
}

func (s *Session) sendOSNotification(title, body string) {
	s.notifyMu.RLock()
	fn := s.notifyHandler
	s.notifyMu.RUnlock()
	if fn != nil {
		fn(title, body)
	}
}

// SetPromptInputHandler registers the desktop UI handler used by interactive bot Input Dialog sub-actions.
func (s *Session) SetPromptInputHandler(fn func(ctx context.Context, title, prompt, defaultVal string) (string, bool)) {
	s.promptMu.Lock()
	s.promptHandler = fn
	s.promptMu.Unlock()
}

func (s *Session) promptInput(ctx context.Context, title, prompt, defaultVal string) (string, bool) {
	s.promptMu.RLock()
	fn := s.promptHandler
	s.promptMu.RUnlock()
	if fn == nil {
		return defaultVal, true
	}
	return fn(ctx, title, prompt, defaultVal)
}

// BotDataDir returns the persistent directory used for relative bot File I/O and C# sidecar script configs.
func (s *Session) BotDataDir() string {
	return s.botDataDir
}

func (s *Session) handlePluginQueryEventLogs(ctx context.Context, req *pluginv1.QueryEventLogsRequest) (*pluginv1.QueryEventLogsResponse, error) {
	elog := s.EventLogger()
	if elog == nil {
		return nil, errors.New("event log unavailable")
	}
	filter := eventlog.QueryFilter{
		SessionID:   req.GetSessionId(),
		Platform:    strings.TrimSpace(req.GetPlatform()),
		Channel:     strings.TrimSpace(req.GetChannel()),
		KindFilter:  strings.TrimSpace(req.GetKindFilter()),
		UserQuery:   strings.TrimSpace(req.GetUserQuery()),
		TextQuery:   strings.TrimSpace(req.GetTextQuery()),
		HideBots:    req.GetHideBots(),
		ShowSTT:     req.GetShowStt(),
		Limit:       int(req.GetLimit()),
		Offset:      int(req.GetOffset()),
		SkipSummary: true,
	}
	if req.GetFromUnixMs() > 0 {
		t := time.UnixMilli(req.GetFromUnixMs()).UTC()
		filter.From = &t
	}
	if req.GetToUnixMs() > 0 {
		t := time.UnixMilli(req.GetToUnixMs()).UTC()
		filter.To = &t
	}
	res, err := elog.Query(ctx, filter)
	if err != nil {
		return nil, err
	}
	nextOffset := uint32(filter.Offset + len(res.Entries))
	hasMore := len(res.Entries) > 0 && int(nextOffset) < res.TotalCount
	out := &pluginv1.QueryEventLogsResponse{
		TotalCount: int32(res.TotalCount),
		HasMore:    hasMore,
		NextOffset: nextOffset,
		Entries:    make([]*pluginv1.EventLogEntry, 0, len(res.Entries)),
	}
	for _, e := range res.Entries {
		var spans []*pluginv1.EmoteSpan
		if len(e.Emotes) > 0 {
			spans = make([]*pluginv1.EmoteSpan, 0, len(e.Emotes))
			for _, sp := range e.Emotes {
				spans = append(spans, &pluginv1.EmoteSpan{
					Start: int32(sp.Start),
					End:   int32(sp.End),
					Id:    sp.ID,
					Name:  sp.Name,
					Url:   sp.URL,
				})
			}
		}
		liveURL := strings.TrimSpace(e.AvatarURL)
		if liveURL != "" && s.avatarStore != nil {
			s.avatarStore.RememberIfMissing(e.Platform, e.UserName, liveURL)
		}
		out.Entries = append(out.Entries, &pluginv1.EventLogEntry{
			Id:              e.ID,
			SessionId:       e.SessionID,
			CreatedAtUnixMs: e.CreatedAt.UnixMilli(),
			Platform:        e.Platform,
			Channel:         e.Channel,
			Kind:            e.Kind,
			UserId:          e.UserID,
			UserName:        e.UserName,
			DisplayName:     e.DisplayName,
			RawText:         e.RawText,
			SpokenText:      e.SpokenText,
			Outcome:         string(e.Outcome),
			Spoken:          e.Spoken,
			IsPaidOrEvent:   e.IsPaidOrEvent,
			EmoteSpans:      spans,
			AvatarUrl:       s.localOverlayAvatarURL(e.Platform, e.Channel, e.UserName, liveURL),
			LiveAvatarUrl:   liveURL,
		})
	}
	return out, nil
}

func (s *Session) handlePluginGetChatFilterConfig() (*pluginv1.GetChatFilterConfigResponse, error) {
	cfg := s.ConfigSnapshot()
	if cfg == nil {
		return &pluginv1.GetChatFilterConfigResponse{}, nil
	}
	addUnique := func(seen map[string]struct{}, dst *[]string, raw string) {
		val := strings.TrimSpace(raw)
		if val == "" {
			return
		}
		key := strings.ToLower(val)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		*dst = append(*dst, val)
	}

	var prefixes, triggers, bots, broadcasters []string
	seenPrefixes := make(map[string]struct{})
	seenTriggers := make(map[string]struct{})
	seenBots := make(map[string]struct{})
	seenBroadcasters := make(map[string]struct{})

	for _, p := range cfg.Platforms {
		if p.ReadRules.IgnorePrefixes {
			for _, pref := range p.ReadRules.IgnoredPrefixes {
				addUnique(seenPrefixes, &prefixes, pref)
			}
		}
		addUnique(seenPrefixes, &prefixes, p.ReadRules.Prefix)
		addUnique(seenBroadcasters, &broadcasters, p.AccountName)
	}
	for _, cmd := range cfg.Bot.Commands {
		addUnique(seenTriggers, &triggers, cmd.Trigger)
		for _, al := range cmd.Aliases {
			addUnique(seenTriggers, &triggers, al)
		}
	}
	for _, b := range cfg.Bots.CustomBots {
		addUnique(seenBots, &bots, b)
	}

	var viewerNicknames map[string]string
	if len(cfg.Viewers) > 0 {
		keys := make([]string, 0, len(cfg.Viewers))
		for k := range cfg.Viewers {
			keys = append(keys, k)
		}
		slices.Sort(keys)

		bareNick := make(map[string]string)
		bareConflict := make(map[string]bool)
		recordNick := func(platform, rawHandle, nick string) {
			plat := strings.ToLower(strings.TrimSpace(platform))
			handle := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(rawHandle), "@"))
			if handle == "" {
				return
			}
			if viewerNicknames == nil {
				viewerNicknames = make(map[string]string)
			}
			if plat != "" {
				qual := plat + ":" + handle
				if _, exists := viewerNicknames[qual]; !exists {
					viewerNicknames[qual] = nick
				}
			}
			if prev, seen := bareNick[handle]; !seen {
				bareNick[handle] = nick
			} else if prev != nick {
				bareConflict[handle] = true
			}
		}

		// Two passes: record each profile's primary mapKey before scanning linked accounts
		// so a direct profile always takes precedence over a linked-account alias.
		for _, mapKey := range keys {
			viewer := cfg.Viewers[mapKey]
			nick := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(viewer.Nickname), "@"))
			if nick == "" {
				continue
			}
			if p, h, ok := strings.Cut(mapKey, ":"); ok {
				recordNick(p, h, nick)
			} else {
				recordNick(viewer.Platform, mapKey, nick)
			}
		}
		for _, mapKey := range keys {
			viewer := cfg.Viewers[mapKey]
			nick := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(viewer.Nickname), "@"))
			if nick == "" {
				continue
			}
			for _, acc := range viewer.EffectiveAccounts() {
				recordNick(acc.Platform, acc.UserID, nick)
			}
		}

		for handle, nick := range bareNick {
			if !bareConflict[handle] {
				viewerNicknames[handle] = nick
			}
		}
	}

	return &pluginv1.GetChatFilterConfigResponse{
		IgnoredPrefixes:     prefixes,
		BotCommandTriggers:  triggers,
		CustomBots:          bots,
		BroadcasterAccounts: broadcasters,
		ViewerNicknames:     viewerNicknames,
	}, nil
}

func (s *Session) handlePluginListSessions(ctx context.Context, req *pluginv1.ListSessionsRequest) (*pluginv1.ListSessionsResponse, error) {
	elog := s.EventLogger()
	if elog == nil {
		return nil, errors.New("event log unavailable")
	}
	sessions, err := elog.ListSessions(ctx, int(req.GetLimit()))
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ListSessionsResponse{
		Sessions: make([]*pluginv1.StreamSessionInfo, 0, len(sessions)),
	}
	for _, sess := range sessions {
		var endedMs int64
		if !sess.EndedAt.IsZero() {
			endedMs = sess.EndedAt.UnixMilli()
		}
		out.Sessions = append(out.Sessions, &pluginv1.StreamSessionInfo{
			Id:               sess.ID,
			StartedAtUnixMs:  sess.StartedAt.UnixMilli(),
			EndedAtUnixMs:    endedMs,
			Platforms:        sess.Platforms,
			Channels:         sess.Channels,
		})
	}
	return out, nil
}

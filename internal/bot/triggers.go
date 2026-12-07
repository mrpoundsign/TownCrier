package bot

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/phrase"
)

type cooldownTracker struct {
	mu      sync.Mutex
	global  map[string]time.Time
	perUser map[string]time.Time
}

func newCooldownTracker() *cooldownTracker {
	return &cooldownTracker{
		global:  make(map[string]time.Time),
		perUser: make(map[string]time.Time),
	}
}

func (ct *cooldownTracker) allowAndStamp(key, userKey string, globalSec, userSec int, now time.Time) bool {
	ct.mu.Lock()
	defer ct.mu.Unlock()

	if exp, ok := ct.global[key]; ok && now.Before(exp) {
		return false
	}
	if userKey != "" {
		uk := key + "|" + userKey
		if exp, ok := ct.perUser[uk]; ok && now.Before(exp) {
			return false
		}
		if wKey := wildcardUserKey(userKey); wKey != "" {
			if exp, ok := ct.perUser[key+"|"+wKey]; ok && now.Before(exp) {
				return false
			}
		}
	}

	if globalSec > 0 {
		ct.global[key] = now.Add(time.Duration(globalSec) * time.Second)
	}
	if userSec > 0 && userKey != "" {
		ct.perUser[key+"|"+userKey] = now.Add(time.Duration(userSec) * time.Second)
	}
	return true
}

func wildcardUserKey(userKey string) string {
	parts := strings.SplitN(strings.ToLower(strings.TrimSpace(userKey)), ":", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return parts[0] + ":" + parts[1] + ":*"
}

func (ct *cooldownTracker) resetGlobal(key string) {
	ct.mu.Lock()
	delete(ct.global, key)
	ct.mu.Unlock()
}

func (ct *cooldownTracker) addGlobal(key string, seconds int, now time.Time) {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	if seconds <= 0 {
		delete(ct.global, key)
		return
	}
	base := now
	if existing, ok := ct.global[key]; ok && existing.After(base) {
		base = existing
	}
	ct.global[key] = base.Add(time.Duration(seconds) * time.Second)
}

func (ct *cooldownTracker) resetUser(key, platform, userID string) {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	p := strings.ToLower(strings.TrimSpace(platform))
	uid := strings.ToLower(strings.TrimSpace(userID))
	if uid == "" {
		return
	}
	prefix := key + "|"
	for k := range ct.perUser {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		rest := strings.TrimPrefix(k, prefix)
		parts := strings.SplitN(rest, ":", 3)
		if len(parts) >= 2 && (p == "" || parts[0] == p) && (parts[1] == uid || (len(parts) == 3 && parts[2] == uid)) {
			delete(ct.perUser, k)
		}
	}
}

func (ct *cooldownTracker) addUser(key, platform, userID string, seconds int, now time.Time) {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	if seconds <= 0 {
		return
	}
	p := strings.ToLower(strings.TrimSpace(platform))
	if p == "" {
		p = "twitch"
	}
	uid := strings.ToLower(strings.TrimSpace(userID))
	if uid == "" {
		return
	}
	wk := key + "|" + p + ":" + uid + ":*"
	base := now
	if existing, ok := ct.perUser[wk]; ok && existing.After(base) {
		base = existing
	}
	ct.perUser[wk] = base.Add(time.Duration(seconds) * time.Second)
}

func (ct *cooldownTracker) resetAllUsers(key string) {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	prefix := key + "|"
	for k := range ct.perUser {
		if strings.HasPrefix(k, prefix) {
			delete(ct.perUser, k)
		}
	}
}

func stripReplyMentionForCommand(ev *chat.Event) string {
	if ev == nil {
		return ""
	}
	text := strings.TrimSpace(ev.Text)
	if !ev.IsReply || !strings.HasPrefix(text, "@") {
		return text
	}
	sp := strings.IndexFunc(text, unicode.IsSpace)
	if sp < 0 {
		return text
	}
	mention := strings.TrimRight(strings.TrimPrefix(text[:sp], "@"), ",:")
	replyUser := strings.TrimSpace(ev.ReplyToUser)
	if replyUser == "" || strings.EqualFold(mention, replyUser) {
		return strings.TrimSpace(text[sp+1:])
	}
	return text
}

func matchCommandPattern(cmd config.BotCommandDef, text string) (matched bool, rawInput string, positional []string, captures map[string]string) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false, "", nil, nil
	}

	mode := strings.ToLower(strings.TrimSpace(cmd.MatchMode))
	if mode == "" {
		mode = "prefix"
	}

	candidates := make([]string, 0, 1+len(cmd.Aliases))
	if strings.TrimSpace(cmd.Trigger) != "" {
		candidates = append(candidates, strings.TrimSpace(cmd.Trigger))
	}
	for _, a := range cmd.Aliases {
		if ca := strings.TrimSpace(a); ca != "" {
			candidates = append(candidates, ca)
		}
	}
	if len(candidates) == 0 {
		return false, "", nil, nil
	}

	for _, pat := range candidates {
		switch mode {
		case "regex":
			expr := translateDotNetRegex(pat)
			if !cmd.CaseSensitive && !strings.HasPrefix(expr, "(?i)") && !strings.HasPrefix(expr, "(?-i)") {
				expr = "(?i)" + expr
			}
			re, err := regexp.Compile(expr)
			if err != nil {
				continue
			}
			locs := re.FindStringSubmatch(trimmed)
			if locs != nil {
				captures := make(map[string]string, len(locs)*2)
				names := re.SubexpNames()
				for i, val := range locs {
					captures[fmt.Sprintf("match[%d]", i)] = val
					if i < len(names) && names[i] != "" {
						captures[names[i]] = val
					}
				}
				var rest string
				if len(locs) > 1 {
					rest = strings.TrimSpace(locs[1])
				} else {
					locIdx := re.FindStringIndex(trimmed)
					if locIdx != nil {
						rest = strings.TrimSpace(trimmed[locIdx[1]:])
					}
				}
				return true, rest, strings.Fields(rest), captures
			}

		case "exact":
			ok := trimmed == pat
			if !cmd.CaseSensitive {
				ok = strings.EqualFold(trimmed, pat)
			}
			if ok {
				return true, "", nil, nil
			}

		default: // "prefix": exact token match followed by optional arguments
			fields := strings.Fields(trimmed)
			if len(fields) == 0 {
				continue
			}
			head := fields[0]
			ok := head == pat
			if !cmd.CaseSensitive {
				ok = strings.EqualFold(head, pat)
			}
			if ok {
				rest := strings.TrimSpace(trimmed[len(head):])
				return true, rest, fields[1:], nil
			}
		}
	}
	return false, "", nil, nil
}

func userAuthorizedForCommand(cmd config.BotCommandDef, ev *chat.Event, store *Store) bool {
	if len(cmd.Platforms) > 0 {
		foundPlat := false
		for _, p := range cmd.Platforms {
			if strings.EqualFold(strings.TrimSpace(p), ev.Platform) {
				foundPlat = true
				break
			}
		}
		if !foundPlat {
			return false
		}
	}

	if len(cmd.AllowedRoles) == 0 && len(cmd.AllowedGroups) == 0 {
		return true
	}

	if len(cmd.AllowedRoles) > 0 {
		for _, r := range cmd.AllowedRoles {
			cr := strings.ToLower(strings.TrimSpace(r))
			if cr == "everyone" {
				return true
			}
			for _, userRole := range ev.Roles {
				ur := strings.ToLower(strings.TrimSpace(userRole))
				if ur == cr || (cr == "mod" && ur == "moderator") || (cr == "moderator" && ur == "mod") {
					return true
				}
			}
		}
	}

	if len(cmd.AllowedGroups) > 0 && store != nil {
		uid := strings.TrimSpace(ev.UserID)
		if uid == "" {
			uid = strings.TrimSpace(ev.UserName)
		}
		for _, g := range cmd.AllowedGroups {
			if store.IsUserInGroup(g, ev.Platform, uid) {
				return true
			}
		}
	}

	return false
}

func matchVoicePhrase(vc config.BotVoiceCommandDef, transcript string) (bool, string) {
	trimmed := strings.TrimSpace(transcript)
	phraseText := strings.TrimSpace(vc.Phrase)
	if trimmed == "" || phraseText == "" {
		return false, ""
	}
	mode := strings.ToLower(strings.TrimSpace(vc.MatchMode))
	if mode == "regex" {
		// Regex mode keeps the raw phrase: parens and commas are regex syntax, not choice groups.
		expr := phraseText
		if !strings.HasPrefix(expr, "(?i)") {
			expr = "(?i)" + expr
		}
		re, err := regexp.Compile(expr)
		if err != nil {
			return false, ""
		}
		if re.MatchString(trimmed) {
			return true, trimmed
		}
		return false, ""
	}
	// All other modes expand "(a, b)" choice groups and match any expansion.
	for _, candidate := range phrase.Expand(phraseText) {
		if ok, matched := matchVoicePhraseCandidate(candidate, trimmed, mode); ok {
			return true, matched
		}
	}
	return false, ""
}

func matchVoicePhraseCandidate(candidate, trimmed, mode string) (bool, string) {
	switch mode {
	case "exact":
		normTranscript := NormalizeVoiceText(trimmed)
		normPhrase := NormalizeVoiceText(candidate)
		if normPhrase == "" {
			if strings.EqualFold(trimmed, candidate) {
				return true, trimmed
			}
			return false, ""
		}
		if normTranscript == normPhrase {
			return true, trimmed
		}
	case "phonetic":
		spoken := voiceTokens(trimmed)
		target := voiceTokens(candidate)
		if len(target) == 0 {
			if strings.Contains(strings.ToLower(trimmed), strings.ToLower(candidate)) {
				return true, trimmed
			}
			return false, ""
		}
		if ok, _ := matchTokensPhonetic(spoken, target); ok {
			return true, trimmed
		}
	default: // "contains"
		spoken := voiceTokens(trimmed)
		target := voiceTokens(candidate)
		if len(target) == 0 {
			if strings.Contains(strings.ToLower(trimmed), strings.ToLower(candidate)) {
				return true, trimmed
			}
			return false, ""
		}
		if ok, _ := matchTokensContains(spoken, target); ok {
			return true, trimmed
		}
	}
	return false, ""
}

func isAnyPaidEventKind(k chat.EventKind) bool {
	switch k {
	case chat.EventKindCheer,
		chat.EventKindSuperChat,
		chat.EventKindSuperSticker,
		chat.EventKindGift,
		chat.EventKindCharityDonation,
		chat.EventKind("donation"):
		return true
	default:
		return false
	}
}

func triggerEventNumericValue(ev *chat.Event) float64 {
	if ev == nil {
		return 0
	}
	switch ev.Kind {
	case chat.EventKindRaid, chat.EventKindOutgoingRaid, chat.EventKindGiftSub, chat.EventKindWatchStreak, chat.EventKindLike:
		if ev.Count > 0 {
			return float64(ev.Count)
		}
		return ev.Amount
	case chat.EventKindGift, chat.EventKindBitsBadgeTier:
		if ev.Amount > 0 {
			return ev.Amount
		}
		return float64(ev.Count)
	case chat.EventKindResub:
		if ev.Amount > 0 {
			return ev.Amount
		}
		return float64(ev.Months)
	default:
		return ev.Amount
	}
}

func itemFilterAppliesToKind(k chat.EventKind) bool {
	switch k {
	case chat.EventKindRedemption,
		chat.EventKindGift,
		chat.EventKindSuperSticker,
		chat.EventKindCheer:
		return true
	default:
		return false
	}
}

func matchItemFilter(filter, candidate, mode string) bool {
	f := strings.TrimSpace(filter)
	c := strings.TrimSpace(candidate)
	if f == "" || c == "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "contains":
		return strings.Contains(strings.ToLower(c), strings.ToLower(f))
	case "regex":
		expr := f
		if !strings.HasPrefix(expr, "(?i)") && !strings.HasPrefix(expr, "(?-i)") {
			expr = "(?i)" + expr
		}
		re, err := regexp.Compile(expr)
		if err != nil {
			return false
		}
		return re.MatchString(c)
	default: // "exact"
		return strings.EqualFold(f, c)
	}
}

func matchPlatformTrigger(tr config.BotTriggerDef, ev *chat.Event) bool {
	if ev == nil || !tr.Enabled || !strings.EqualFold(strings.TrimSpace(tr.Source), "platform_event") {
		return false
	}
	if p := strings.TrimSpace(tr.Platform); p != "" && !strings.EqualFold(p, ev.Platform) {
		return false
	}
	if k := strings.TrimSpace(tr.EventKind); k != "" {
		if strings.EqualFold(k, "first_words") {
			return false
		}
		if strings.EqualFold(k, "any_paid") {
			if !isAnyPaidEventKind(ev.Kind) {
				return false
			}
		} else if !strings.EqualFold(k, string(ev.Kind)) {
			return false
		}
	}
	if tr.MinAmount > 0 || tr.MaxAmount > 0 {
		val := triggerEventNumericValue(ev)
		if tr.MinAmount > 0 && val < tr.MinAmount {
			return false
		}
		if tr.MaxAmount > 0 && val > tr.MaxAmount {
			return false
		}
	}
	if rf := strings.TrimSpace(tr.RewardFilter); rf != "" && itemFilterAppliesToKind(ev.Kind) {
		matched := matchItemFilter(rf, ev.RewardTitle, tr.ItemFilterMode) ||
			matchItemFilter(rf, ev.RewardID, tr.ItemFilterMode) ||
			matchItemFilter(rf, ev.ItemName, tr.ItemFilterMode)
		if !matched {
			return false
		}
	}
	return true
}

func buildEventArgs(ev *chat.Event, rawInput string, positional []string) map[string]string {
	user := strings.TrimSpace(ev.UserName)
	disp := strings.TrimSpace(ev.DisplayName)
	if disp == "" {
		disp = user
	}
	if user == "" {
		user = disp
	}
	targetUser := ""
	switch {
	case len(positional) > 0:
		targetUser = strings.TrimPrefix(strings.TrimSpace(positional[0]), "@")
	case ev.Recipient != "":
		targetUser = strings.TrimPrefix(strings.TrimSpace(ev.Recipient), "@")
	case ev.Kind == chat.EventKindRaid:
		targetUser = user
	}

	amountStr := ""
	switch {
	case ev.Amount > 0:
		amountStr = strconv.FormatFloat(ev.Amount, 'f', -1, 64)
	case ev.Count > 0:
		amountStr = strconv.Itoa(ev.Count)
	case ev.Months > 0:
		amountStr = strconv.Itoa(ev.Months)
	}

	reward := strings.TrimSpace(ev.RewardTitle)
	item := strings.TrimSpace(ev.ItemName)
	if item == "" {
		item = reward
	}
	if reward == "" {
		reward = item
	}

	countStr := ""
	if ev.Count > 0 {
		countStr = strconv.Itoa(ev.Count)
	}
	unitAmountStr := ""
	if ev.UnitAmount > 0 {
		unitAmountStr = strconv.FormatFloat(ev.UnitAmount, 'f', -1, 64)
	}
	monthsStr := ""
	if ev.Months > 0 {
		monthsStr = strconv.Itoa(ev.Months)
	}
	redemptionID := ""
	if ev.Kind == chat.EventKindRedemption {
		redemptionID = ev.ID
	}

	var (
		isBroadcaster bool
		isModerator   bool
		isVIP         bool
		isSubscribed  bool
		isFounder     bool
	)
	for _, r := range ev.Roles {
		switch strings.ToLower(strings.TrimSpace(r)) {
		case "broadcaster", "streamer", "owner":
			isBroadcaster = true
		case "mod", "moderator":
			isModerator = true
		case "vip":
			isVIP = true
		case "subscriber", "sub":
			isSubscribed = true
		case "founder":
			isFounder = true
			isSubscribed = true
		}
	}
	roleRank := "0"
	switch {
	case isBroadcaster:
		roleRank = "4"
	case isModerator:
		roleRank = "3"
	case isVIP:
		roleRank = "2"
	case isSubscribed:
		roleRank = "1"
	}

	args := map[string]string{
		"user":               user,
		"userName":           strings.ToLower(user),
		"userId":             ev.UserID,
		"userType":           strings.ToLower(strings.TrimSpace(ev.Platform)),
		"displayName":        disp,
		"platform":           ev.Platform,
		"channel":            ev.Channel,
		"kind":               string(ev.Kind),
		"message":            ev.Text,
		"messageId":          ev.ID,
		"msgId":              ev.ID,
		"color":              ev.UserColor,
		"rawInput":           rawInput,
		"rawInputEscaped":    escapeSBArgString(rawInput),
		"rawInputUrlEncoded": url.QueryEscape(rawInput),
		"targetUser":         targetUser,
		"amount":             amountStr,
		"currency":           ev.Currency,
		"item":               item,
		"count":              countStr,
		"unitAmount":         unitAmountStr,
		"months":             monthsStr,
		"subTier":            ev.SubTier,
		"reward":             reward,
		"rewardId":           ev.RewardID,
		"redemptionId":       redemptionID,
		"roles":              strings.Join(slices.Clone(ev.Roles), ","),
		"role":               roleRank,
		"isBroadcaster":      strconv.FormatBool(isBroadcaster),
		"isModerator":        strconv.FormatBool(isModerator),
		"isVip":              strconv.FormatBool(isVIP),
		"isSubscribed":       strconv.FormatBool(isSubscribed),
		"isSubscriber":       strconv.FormatBool(isSubscribed),
		"isFounder":          strconv.FormatBool(isFounder),
		"isReply":            strconv.FormatBool(ev.IsReply),
		"replyUser":          ev.ReplyToUser,
		"reply.userName":     "",
		"reply.msgBody":      "",
		"userGroups":         "",
	}
	if ev.IsReply {
		args["reply.userName"] = ev.ReplyToUser
		if body := strings.TrimSpace(ev.ReplyToText); body != "" {
			args["reply.msgBody"] = body
		}
	}
	switch ev.Kind {
	case chat.EventKindCheer:
		args["bits"] = strconv.Itoa(int(ev.Amount))
	case chat.EventKindSub, chat.EventKindResub, chat.EventKindGiftSub, chat.EventKindGiftRedemption:
		args["tier"] = ev.SubTier
		args["cumulative"] = monthsStr
		args["cumulativeMonths"] = monthsStr
		args["monthsSubscribed"] = monthsStr
		args["streakMonths"] = monthsStr
		args["recipientUser"] = ev.Recipient
		args["recipientUserName"] = strings.ToLower(strings.TrimSpace(ev.Recipient))
		args["gifts"] = countStr
	case chat.EventKindRaid, chat.EventKindOutgoingRaid:
		args["viewers"] = countStr
	case chat.EventKindRedemption:
		args["rewardName"] = reward
		args["rewardTitle"] = reward
		args["rewardCost"] = amountStr
		args["input"] = ev.Text
	}
	for i, p := range positional {
		args[fmt.Sprintf("arg%d", i)] = p
		args[fmt.Sprintf("input%d", i)] = p
		args[fmt.Sprintf("inputUrlEncoded%d", i)] = url.QueryEscape(p)
	}
	return args
}

func escapeSBArgString(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\r':
			b.WriteString(`\r`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

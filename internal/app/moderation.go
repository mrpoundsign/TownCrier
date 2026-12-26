package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
)

const (
	maxDeletedMessageTombstones = 2048
	maxBannedUserCutoffs        = 512
)

type userModerationCutoff struct {
	cutoff         time.Time // ID-qualified fallback cutoff (matches only when incoming UserID == "")
	nameOnlyCutoff time.Time // Wildcard name-only ban cutoff (matches regardless of incoming UserID)
}

func deletedMessageKey(platform, msgID string) string {
	cleanID := strings.TrimSpace(msgID)
	if cleanID == "" {
		return ""
	}
	plat := strings.ToLower(strings.TrimSpace(platform))
	return plat + ":" + cleanID
}

func normalizeModerationUser(userID, userName string) (cleanID, cleanName string) {
	cleanID = strings.TrimSpace(userID)
	cleanName = strings.ToLower(strings.TrimLeft(strings.TrimSpace(userName), "@"))
	return cleanID, cleanName
}

func matchesModeratedUser(targetID, targetName, candidateID, candidateName string) bool {
	tid, tname := normalizeModerationUser(targetID, targetName)
	cid, cname := normalizeModerationUser(candidateID, candidateName)
	if tid != "" && tname != "" {
		return (cid != "" && cid == tid) || (cid == "" && cname == tname)
	}
	if tid != "" {
		return cid == tid
	}
	return tname != "" && cname == tname
}

func bannedUserKeys(platform, userID, userName string) (idKey, nameKey string) {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		return "", ""
	}
	cleanID, cleanName := normalizeModerationUser(userID, userName)
	if cleanID != "" {
		idKey = plat + ":id:" + cleanID
	}
	if cleanName != "" {
		nameKey = plat + ":name:" + cleanName
	}
	return idKey, nameKey
}

func (s *Session) recordDeletedMessageIDLocked(platform, msgID string) {
	key := deletedMessageKey(platform, msgID)
	if key == "" {
		return
	}
	if s.deletedMsgIDs == nil {
		s.deletedMsgIDs = make(map[string]struct{}, maxDeletedMessageTombstones)
		s.deletedMsgRing = make([]string, maxDeletedMessageTombstones)
	}
	if _, exists := s.deletedMsgIDs[key]; exists {
		return
	}
	if prev := s.deletedMsgRing[s.deletedMsgPos]; prev != "" {
		delete(s.deletedMsgIDs, prev)
	}
	s.deletedMsgRing[s.deletedMsgPos] = key
	s.deletedMsgPos = (s.deletedMsgPos + 1) % maxDeletedMessageTombstones
	s.deletedMsgIDs[key] = struct{}{}
}

func (s *Session) recordDeletedMessageID(platform, msgID string) {
	if deletedMessageKey(platform, msgID) == "" {
		return
	}
	s.heldMu.Lock()
	s.recordDeletedMessageIDLocked(platform, msgID)
	s.heldMu.Unlock()
}

func (s *Session) recordBannedUserCutoffLocked(key string, cutoff time.Time, nameOnly bool) {
	if key == "" || cutoff.IsZero() {
		return
	}
	if s.bannedUserCutoffs == nil {
		s.bannedUserCutoffs = make(map[string]userModerationCutoff, maxBannedUserCutoffs)
		s.bannedUserRing = make([]string, maxBannedUserCutoffs)
	}
	if existing, exists := s.bannedUserCutoffs[key]; exists {
		if nameOnly {
			if cutoff.After(existing.nameOnlyCutoff) {
				existing.nameOnlyCutoff = cutoff
			}
		} else if cutoff.After(existing.cutoff) {
			existing.cutoff = cutoff
		}
		s.bannedUserCutoffs[key] = existing
		return
	}
	if prev := s.bannedUserRing[s.bannedUserPos]; prev != "" {
		delete(s.bannedUserCutoffs, prev)
	}
	s.bannedUserRing[s.bannedUserPos] = key
	s.bannedUserPos = (s.bannedUserPos + 1) % maxBannedUserCutoffs
	if nameOnly {
		s.bannedUserCutoffs[key] = userModerationCutoff{nameOnlyCutoff: cutoff}
	} else {
		s.bannedUserCutoffs[key] = userModerationCutoff{cutoff: cutoff}
	}
}

func (s *Session) recordBannedUserCutoff(platform, userID, userName string, cutoff time.Time) {
	idKey, nameKey := bannedUserKeys(platform, userID, userName)
	if (idKey == "" && nameKey == "") || cutoff.IsZero() {
		return
	}
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	s.recordBannedUserCutoffLocked(idKey, cutoff, false)
	s.recordBannedUserCutoffLocked(nameKey, cutoff, idKey == "")
}

func (s *Session) recordClearedPlatformCutoff(platform string, cutoff time.Time) {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" || cutoff.IsZero() {
		return
	}
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	if s.clearedPlatformCutoffs == nil {
		s.clearedPlatformCutoffs = make(map[string]time.Time)
	}
	if cutoff.After(s.clearedPlatformCutoffs[plat]) {
		s.clearedPlatformCutoffs[plat] = cutoff
	}
}

func (s *Session) isMessageTombstoned(platform, msgID string) bool {
	key := deletedMessageKey(platform, msgID)
	if key == "" {
		return false
	}
	s.heldMu.Lock()
	_, ok := s.deletedMsgIDs[key]
	s.heldMu.Unlock()
	return ok
}

func (s *Session) isModerationBlocked(platform, msgID, userID, userName string, ts time.Time, checkCutoffs, failClosedUserBanOnZeroTime bool) bool {
	delKey := deletedMessageKey(platform, msgID)
	plat := strings.ToLower(strings.TrimSpace(platform))
	var idKey, nameKey string
	if checkCutoffs {
		idKey, nameKey = bannedUserKeys(platform, userID, userName)
	}
	matchesPlatformCutoff := func(cutoff time.Time) bool {
		return !cutoff.IsZero() && !ts.IsZero() && !ts.After(cutoff)
	}
	matchesUserCutoff := func(cutoff time.Time) bool {
		if cutoff.IsZero() {
			return false
		}
		return failClosedUserBanOnZeroTime || (!ts.IsZero() && !ts.After(cutoff))
	}

	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	if delKey != "" {
		if _, ok := s.deletedMsgIDs[delKey]; ok {
			return true
		}
	}
	if !checkCutoffs || (!failClosedUserBanOnZeroTime && ts.IsZero()) {
		return false
	}
	if plat != "" && matchesPlatformCutoff(s.clearedPlatformCutoffs[plat]) {
		return true
	}
	if idKey != "" {
		if c, ok := s.bannedUserCutoffs[idKey]; ok && matchesUserCutoff(c.cutoff) {
			return true
		}
	}
	if nameKey != "" {
		if c, ok := s.bannedUserCutoffs[nameKey]; ok {
			if matchesUserCutoff(c.nameOnlyCutoff) {
				return true
			}
			if idKey == "" && matchesUserCutoff(c.cutoff) {
				return true
			}
		}
	}
	return false
}

func (s *Session) isEventModerated(ev *chat.Event) bool {
	if ev == nil {
		return false
	}
	return s.isModerationBlocked(ev.Platform, ev.ID, ev.UserID, ev.UserName, ev.Timestamp, ev.Kind == chat.EventKindMessage, false)
}

func (s *Session) isHeldMessageModerated(ctx context.Context, platform, msgID, userID, userName string, heldAt time.Time) bool {
	if s.isModerationBlocked(platform, msgID, userID, userName, heldAt, true, heldAt.IsZero()) {
		return true
	}
	if elog := s.EventLogger(); elog != nil {
		return elog.IsModerated(ctx, msgID, "held-"+msgID)
	}
	return false
}

func (s *Session) terminateHeldMessages(ctx context.Context, match func(twitch.AutoModHoldEvent) bool, detail string) {
	s.heldMu.Lock()
	var removed []string
	kept := s.heldMessages[:0]
	for _, h := range s.heldMessages {
		if match(h) {
			removed = append(removed, h.MessageID)
			s.recordDeletedMessageIDLocked("twitch", h.MessageID)
			continue
		}
		kept = append(kept, h)
	}
	if len(removed) > 0 {
		s.heldMessages = kept
	}
	s.heldMu.Unlock()

	if len(removed) == 0 {
		return
	}
	if elog := s.EventLogger(); elog != nil {
		now := time.Now().UTC()
		for _, id := range removed {
			_ = elog.UpdateOutcome(ctx, "held-"+id, eventlog.OutcomeUpdate{
				Spoken:        false,
				Outcome:       eventlog.OutcomeDroppedModeration,
				OutcomeDetail: detail,
				UpdatedAt:     now,
			})
		}
	}
	s.notifyHeldListeners()
}

func (s *Session) moderationTimeFloor() time.Time {
	s.mu.RLock()
	floor := s.startedAt
	s.mu.RUnlock()
	s.streamMu.Lock()
	ended := s.lastSessionEndedAt
	s.streamMu.Unlock()
	if ended.After(floor) {
		return ended
	}
	return floor
}

func (s *Session) lastEndedSession() (int64, time.Time) {
	s.mu.RLock()
	startedAt := s.startedAt
	s.mu.RUnlock()
	s.streamMu.Lock()
	endedSID := s.lastEndedSessionID
	s.streamMu.Unlock()
	return endedSID, startedAt
}

func (s *Session) moderationScope(entrySessionID int64, allowActiveFallback bool, cutoff time.Time) (sessionID int64, sinceFloor, untilFloor time.Time) {
	now := time.Now().UTC()
	if cutoff.IsZero() || cutoff.After(now) {
		cutoff = now
	}
	untilFloor = cutoff.UTC()

	activeSession := s.ActiveSessionID()
	switch {
	case entrySessionID > 0:
		sessionID = entrySessionID
		if entrySessionID == activeSession {
			sinceFloor = s.moderationTimeFloor()
		}
	case allowActiveFallback && activeSession > 0:
		sessionID = activeSession
		sinceFloor = s.moderationTimeFloor()
	case allowActiveFallback:
		if endedSID, startedAt := s.lastEndedSession(); endedSID > 0 {
			sessionID = endedSID
			sinceFloor = startedAt
		} else {
			sinceFloor = s.moderationTimeFloor()
		}
	default:
		sinceFloor = s.moderationTimeFloor()
	}
	return sessionID, sinceFloor, untilFloor
}

func (s *Session) persistAndBroadcastDeleteMessage(ctx context.Context, platform, msgID, detail string) error {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return nil
	}
	if detail == "" {
		detail = "Deleted by moderator"
	}
	s.recordDeletedMessageID(platform, msgID)
	_ = s.removeHeldMessageByID(msgID)
	if s.queue != nil {
		s.queue.CancelMessage(msgID)
	}
	var persistErr error
	if elog := s.EventLogger(); elog != nil {
		now := time.Now().UTC()
		_ = elog.UpdateOutcome(ctx, "held-"+msgID, eventlog.OutcomeUpdate{
			Spoken:        false,
			Outcome:       eventlog.OutcomeDroppedModeration,
			OutcomeDetail: detail,
			UpdatedAt:     now,
		})
		if err := elog.UpdateOutcome(ctx, msgID, eventlog.OutcomeUpdate{
			Spoken:        false,
			Outcome:       eventlog.OutcomeDroppedModeration,
			OutcomeDetail: detail,
			UpdatedAt:     now,
		}); err != nil {
			persistErr = err
			log.Printf("[Moderation] Failed to persist delete_message (platform=%s, msg=%s): %v", platform, msgID, err)
		}
	}
	if srv := s.WSServer(); srv != nil {
		srv.BroadcastOverlayModeration(ws.OverlayModerationEvent{
			Action:          string(chat.ModActionDeleteMessage),
			Platform:        platform,
			TargetMessageID: msgID,
		})
	}
	return persistErr
}

func (s *Session) persistAndBroadcastUserModeration(ctx context.Context, entrySessionID int64, allowActiveFallback bool, cutoff time.Time, platform, userID, userName, detail string) error {
	plat := strings.TrimSpace(platform)
	targetID := strings.TrimSpace(userID)
	targetName := strings.TrimSpace(userName)
	if plat == "" || (targetID == "" && targetName == "") {
		return nil
	}
	targetSessionID, sinceFloor, untilFloor := s.moderationScope(entrySessionID, allowActiveFallback, cutoff)
	var sinceUnixMs, untilUnixMs int64
	if !sinceFloor.IsZero() {
		sinceUnixMs = sinceFloor.UTC().UnixMilli()
	}
	if !untilFloor.IsZero() {
		untilUnixMs = untilFloor.UTC().UnixMilli()
	}
	s.recordBannedUserCutoff(plat, targetID, targetName, untilFloor)
	s.purgeUserSpeech(plat, targetID, targetName)
	if strings.EqualFold(plat, "twitch") {
		s.terminateHeldMessages(ctx, func(h twitch.AutoModHoldEvent) bool {
			if !h.HeldAt.IsZero() && h.HeldAt.After(untilFloor) {
				return false
			}
			return matchesModeratedUser(targetID, targetName, h.UserID, h.UserLogin)
		}, detail)
	}
	var persistErr error
	if elog := s.EventLogger(); elog != nil {
		if _, err := elog.MarkUserModerated(ctx, targetSessionID, sinceFloor, untilFloor, plat, targetID, targetName, detail); err != nil {
			persistErr = err
			log.Printf("[Moderation] Failed to persist user moderation (platform=%s, user_id=%s, user=%s): %v", plat, targetID, targetName, err)
		}
	}
	if srv := s.WSServer(); srv != nil && (targetSessionID > 0 || sinceUnixMs > 0) {
		srv.BroadcastOverlayModeration(ws.OverlayModerationEvent{
			Action:         string(chat.ModActionBanUser),
			Platform:       plat,
			SessionID:      targetSessionID,
			SinceUnixMs:    sinceUnixMs,
			UntilUnixMs:    untilUnixMs,
			TargetUserID:   targetID,
			TargetUserName: targetName,
		})
	}
	return persistErr
}

func (s *Session) persistAndBroadcastClearChat(ctx context.Context, cutoff time.Time, platform, detail string) error {
	plat := strings.TrimSpace(platform)
	if plat == "" {
		return nil
	}
	sid, sinceFloor, untilFloor := s.moderationScope(0, true, cutoff)
	var sinceUnixMs, untilUnixMs int64
	if !sinceFloor.IsZero() {
		sinceUnixMs = sinceFloor.UTC().UnixMilli()
	}
	if !untilFloor.IsZero() {
		untilUnixMs = untilFloor.UTC().UnixMilli()
	}
	s.recordClearedPlatformCutoff(plat, untilFloor)
	if s.queue != nil {
		s.queue.CancelAllForPlatform(plat)
	}
	if strings.EqualFold(plat, "twitch") {
		s.terminateHeldMessages(ctx, func(h twitch.AutoModHoldEvent) bool {
			return h.HeldAt.IsZero() || !h.HeldAt.After(untilFloor)
		}, detail)
	}
	var persistErr error
	if elog := s.EventLogger(); elog != nil {
		if _, err := elog.MarkPlatformModerated(ctx, sid, sinceFloor, untilFloor, plat, detail); err != nil {
			persistErr = err
			log.Printf("[Moderation] Failed to persist clear_chat (platform=%s): %v", plat, err)
		}
	}
	if srv := s.WSServer(); srv != nil && (sid > 0 || sinceUnixMs > 0) {
		srv.BroadcastOverlayModeration(ws.OverlayModerationEvent{
			Action:      string(chat.ModActionClearChat),
			Platform:    plat,
			SessionID:   sid,
			SinceUnixMs: sinceUnixMs,
			UntilUnixMs: untilUnixMs,
		})
	}
	return persistErr
}

// HeldMessages returns a snapshot of all currently pending AutoMod/Blocked-Term held messages
// in strict FIFO order (oldest at index 0, newest at the end).
func (s *Session) HeldMessages() []twitch.AutoModHoldEvent {
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	if len(s.heldMessages) == 0 {
		return nil
	}
	out := make([]twitch.AutoModHoldEvent, len(s.heldMessages))
	copy(out, s.heldMessages)
	return out
}

// SubscribeHeldMessages registers a listener invoked whenever the pending Held-for-Review queue changes.
func (s *Session) SubscribeHeldMessages(fn func()) func() {
	if fn == nil {
		return func() {}
	}
	id := s.heldSubSeq.Add(1)
	s.heldMu.Lock()
	if s.heldListeners == nil {
		s.heldListeners = make(map[uint64]func())
	}
	s.heldListeners[id] = fn
	s.heldMu.Unlock()

	return func() {
		s.heldMu.Lock()
		delete(s.heldListeners, id)
		s.heldMu.Unlock()
	}
}

func (s *Session) notifyHeldListeners() {
	s.heldMu.Lock()
	listeners := make([]func(), 0, len(s.heldListeners))
	for _, fn := range s.heldListeners {
		if fn != nil {
			listeners = append(listeners, fn)
		}
	}
	s.heldMu.Unlock()

	for _, fn := range listeners {
		fn()
	}
}

// HandleAutoModHold processes an inbound Twitch EventSub automod.message.hold or automod.message.update event.
func (s *Session) HandleAutoModHold(ev *twitch.AutoModHoldEvent) {
	if ev == nil || strings.TrimSpace(ev.MessageID) == "" {
		return
	}

	status := strings.ToUpper(strings.TrimSpace(ev.Status))
	logStatus := status
	if logStatus == "" {
		logStatus = "PENDING"
	}
	log.Printf("[Moderation] Twitch AutoMod event (status=%s, id=%s, user=%s, reason=%q)", logStatus, ev.MessageID, ev.UserLogin, ev.Reason)
	if status == "" || status == "PENDING" {
		now := time.Now().UTC()
		heldEv := *ev
		if heldEv.HeldAt.IsZero() || heldEv.HeldAt.After(now) {
			heldEv.HeldAt = now
		}
		s.heldMu.Lock()
		exists := false
		for i := range s.heldMessages {
			if s.heldMessages[i].MessageID == heldEv.MessageID {
				s.heldMessages[i] = heldEv
				exists = true
				break
			}
		}
		if !exists {
			// Append at the end (FIFO: oldest at top, newest at bottom)
			s.heldMessages = append(s.heldMessages, heldEv)
		}
		s.heldMu.Unlock()

		if !exists {
			s.recordEventLog(&eventlog.Entry{
				ID:            "held-" + heldEv.MessageID,
				SessionID:     s.ActiveSessionID(),
				CreatedAt:     heldEv.HeldAt,
				UpdatedAt:     now,
				Platform:      "twitch",
				Channel:       heldEv.Channel,
				Kind:          string(chat.EventKindMessage),
				UserID:        heldEv.UserID,
				UserName:      heldEv.UserLogin,
				DisplayName:   heldEv.UserName,
				RawText:       heldEv.Text,
				PassedFilters: false,
				Spoken:        false,
				Outcome:       eventlog.OutcomeHeldForReview,
				OutcomeDetail: heldEv.Reason,
			})
		}
		s.notifyHeldListeners()
		return
	}

	// Resolved (APPROVED, DENIED, EXPIRED)
	removed := s.removeHeldMessageByID(ev.MessageID)
	target := ev
	if removed != nil && target.Text == "" {
		target = removed
	}
	heldAt := target.HeldAt
	if removed != nil && !removed.HeldAt.IsZero() && (heldAt.IsZero() || removed.HeldAt.Before(heldAt)) {
		heldAt = removed.HeldAt
	}
	if !heldAt.IsZero() && heldAt.After(time.Now().UTC()) {
		// A future HeldAt on an already-resolved event cannot be trusted as post-ban;
		// clear it so user-ban cutoffs fail closed without blocking on unrelated platform clears.
		heldAt = time.Time{}
	}

	isApproved := status == "APPROVED" || status == "ALLOW"
	if isApproved && s.isHeldMessageModerated(context.Background(), "twitch", target.MessageID, target.UserID, target.UserLogin, heldAt) {
		log.Printf("[Moderation] Skipping approved AutoMod message %s because it was already resolved or moderated", target.MessageID)
		return
	}

	if elog := s.EventLogger(); elog != nil {
		outcome := eventlog.OutcomeDroppedModeration
		detail := "AutoMod Denied (" + status + ")"
		if isApproved {
			detail = "AutoMod Approved"
		}
		_ = elog.UpdateOutcome(context.Background(), "held-"+ev.MessageID, eventlog.OutcomeUpdate{
			Spoken:        false,
			Outcome:       outcome,
			OutcomeDetail: detail,
			UpdatedAt:     time.Now().UTC(),
		})
	}

	if isApproved {
		_ = s.DispatchEvent(&chat.Event{
			ID:          target.MessageID,
			Platform:    "twitch",
			Channel:     target.Channel,
			Kind:        chat.EventKindMessage,
			Timestamp:   time.Now().UTC(),
			UserID:      target.UserID,
			UserName:    target.UserLogin,
			DisplayName: target.UserName,
			Text:        target.Text,
		})
	}
}

func (s *Session) removeHeldMessageByID(msgID string) *twitch.AutoModHoldEvent {
	cleanID := strings.TrimSpace(msgID)
	if cleanID == "" {
		return nil
	}
	s.heldMu.Lock()
	var removed *twitch.AutoModHoldEvent
	for i := range s.heldMessages {
		if s.heldMessages[i].MessageID == cleanID {
			cp := s.heldMessages[i]
			removed = &cp
			s.heldMessages = append(s.heldMessages[:i], s.heldMessages[i+1:]...)
			break
		}
	}
	s.heldMu.Unlock()
	if removed != nil {
		s.notifyHeldListeners()
	}
	return removed
}

// ResolveHeldMessage calls Twitch Helix POST /moderation/automod/message ("ALLOW" or "DENY")
// and updates the local Held-for-Review queue and TTS pipeline.
func (s *Session) ResolveHeldMessage(ctx context.Context, msgID string, action string) error {
	cleanMsgID := strings.TrimSpace(msgID)
	if cleanMsgID == "" {
		return errors.New("empty held message ID")
	}
	cleanAction := strings.ToUpper(strings.TrimSpace(action))
	if cleanAction != "ALLOW" && cleanAction != "DENY" {
		return fmt.Errorf("invalid action %q", action)
	}

	s.heldMu.Lock()
	if s.heldResolving == nil {
		s.heldResolving = make(map[string]struct{})
	}
	if _, busy := s.heldResolving[cleanMsgID]; busy {
		s.heldMu.Unlock()
		return fmt.Errorf("held message %s resolution already in progress", cleanMsgID)
	}
	s.heldResolving[cleanMsgID] = struct{}{}
	s.heldMu.Unlock()
	defer func() {
		s.heldMu.Lock()
		delete(s.heldResolving, cleanMsgID)
		s.heldMu.Unlock()
	}()

	// Pre-check moderation state before calling Twitch Helix ALLOW so an already-deleted/banned
	// held message is never released into live public chat. Only skip Helix for absent holds when
	// explicitly tombstoned as deleted (so already-approved holds still surface Helix 404).
	if cleanAction == "ALLOW" {
		var (
			found      bool
			peekUID    string
			peekLogin  string
			peekHeldAt time.Time
		)
		s.heldMu.Lock()
		for i := range s.heldMessages {
			if s.heldMessages[i].MessageID == cleanMsgID {
				found = true
				peekUID = s.heldMessages[i].UserID
				peekLogin = s.heldMessages[i].UserLogin
				peekHeldAt = s.heldMessages[i].HeldAt
				break
			}
		}
		s.heldMu.Unlock()
		blocked := (found && s.isHeldMessageModerated(ctx, "twitch", cleanMsgID, peekUID, peekLogin, peekHeldAt)) ||
			(!found && s.isMessageTombstoned("twitch", cleanMsgID))
		if blocked {
			_ = s.removeHeldMessageByID(cleanMsgID)
			log.Printf("[Moderation] Skipping ALLOW for AutoMod message %s because it was already resolved or moderated", cleanMsgID)
			return nil
		}
	}

	if s.twitchConnector != nil && s.twitchOAuth != nil && s.twitchOAuth.HasToken() {
		if err := s.twitchConnector.ResolveAutoModMessage(ctx, cleanMsgID, cleanAction); err != nil {
			log.Printf("[Moderation] Twitch AutoMod %s failed (id=%s): %v", cleanAction, cleanMsgID, err)
			if errors.Is(err, twitch.ErrAutoModMessageNotFound) {
				if removed := s.removeHeldMessageByID(cleanMsgID); removed != nil {
					if elog := s.EventLogger(); elog != nil {
						_ = elog.UpdateOutcome(ctx, "held-"+cleanMsgID, eventlog.OutcomeUpdate{
							Spoken:        false,
							Outcome:       eventlog.OutcomeDroppedModeration,
							OutcomeDetail: "AutoMod Expired / Already Resolved",
							UpdatedAt:     time.Now().UTC(),
						})
					}
				}
			}
			return err
		}
	}
	log.Printf("[Moderation] Twitch AutoMod %s succeeded (id=%s)", cleanAction, cleanMsgID)

	removed := s.removeHeldMessageByID(cleanMsgID)
	if cleanAction == "ALLOW" {
		var userID, userLogin string
		var heldAt time.Time
		if removed != nil {
			userID = removed.UserID
			userLogin = removed.UserLogin
			heldAt = removed.HeldAt
		}
		if s.isHeldMessageModerated(ctx, "twitch", cleanMsgID, userID, userLogin, heldAt) {
			log.Printf("[Moderation] Skipping resolved AutoMod message %s because it was already resolved or moderated", cleanMsgID)
			return nil
		}
	}
	if elog := s.EventLogger(); elog != nil {
		detail := "AutoMod Denied by moderator"
		if cleanAction == "ALLOW" {
			detail = "AutoMod Approved by moderator"
		}
		_ = elog.UpdateOutcome(ctx, "held-"+cleanMsgID, eventlog.OutcomeUpdate{
			Spoken:        false,
			Outcome:       eventlog.OutcomeDroppedModeration,
			OutcomeDetail: detail,
			UpdatedAt:     time.Now().UTC(),
		})
	}

	if cleanAction == "ALLOW" && removed != nil {
		_ = s.DispatchEvent(&chat.Event{
			ID:          removed.MessageID,
			Platform:    "twitch",
			Channel:     removed.Channel,
			Kind:        chat.EventKindMessage,
			Timestamp:   time.Now().UTC(),
			UserID:      removed.UserID,
			UserName:    removed.UserLogin,
			DisplayName: removed.UserName,
			Text:        removed.Text,
		})
	}
	return nil
}

// ModerateDeleteMessage deletes a chat message on the source platform (if OAuth is connected) and immediately purges it from the TTS speech queue.
func (s *Session) ModerateDeleteMessage(ctx context.Context, entry eventlog.Entry) error {
	msgID := strings.TrimSpace(entry.ID)
	if msgID == "" {
		return errors.New("empty message ID")
	}

	switch strings.ToLower(strings.TrimSpace(entry.Platform)) {
	case "twitch":
		if s.twitchConnector != nil && s.twitchOAuth != nil && s.twitchOAuth.HasToken() {
			if err := s.twitchConnector.DeleteChatMessage(ctx, msgID); err != nil {
				log.Printf("[Moderation] Twitch delete message failed (id=%s, user=%s): %v", msgID, entry.UserName, err)
				return err
			}
		}
	case "youtube":
		if s.youtubeConnector != nil && s.youtubeOAuth != nil && s.youtubeOAuth.HasToken() {
			if err := s.youtubeConnector.DeleteChatMessage(ctx, msgID); err != nil {
				log.Printf("[Moderation] YouTube delete message failed (id=%s, user=%s): %v", msgID, entry.UserName, err)
				return err
			}
		}
	case "kick":
		if s.kickConnector != nil && s.kickOAuth != nil && s.kickOAuth.HasToken() {
			if err := s.kickConnector.DeleteChatMessage(ctx, msgID); err != nil {
				log.Printf("[Moderation] Kick delete message failed (id=%s, user=%s): %v", msgID, entry.UserName, err)
				return err
			}
		}
	}

	return s.persistAndBroadcastDeleteMessage(ctx, entry.Platform, msgID, "Deleted by moderator")
}

// ModerateTimeoutUser times out a user on the source platform (for durationSec seconds), purges their queued TTS speech, and updates the log outcome.
func (s *Session) ModerateTimeoutUser(ctx context.Context, entry eventlog.Entry, durationSec int, reason string) error {
	if durationSec <= 0 {
		durationSec = 600
	}
	switch strings.ToLower(strings.TrimSpace(entry.Platform)) {
	case "twitch":
		if s.twitchConnector != nil && s.twitchOAuth != nil && s.twitchOAuth.HasToken() {
			if err := s.twitchConnector.BanOrTimeoutUser(ctx, entry.UserID, entry.UserName, durationSec, reason); err != nil {
				log.Printf("[Moderation] Twitch timeout failed (user=%s, id=%s): %v", entry.UserName, entry.UserID, err)
				return err
			}
		}
	case "youtube":
		if s.youtubeConnector != nil && s.youtubeOAuth != nil && s.youtubeOAuth.HasToken() {
			if err := s.youtubeConnector.BanOrTimeoutUser(ctx, entry.UserID, durationSec); err != nil {
				log.Printf("[Moderation] YouTube timeout failed (user=%s, id=%s): %v", entry.UserName, entry.UserID, err)
				return err
			}
		}
	case "kick":
		if s.kickConnector != nil && s.kickOAuth != nil && s.kickOAuth.HasToken() {
			if err := s.kickConnector.BanOrTimeoutUser(ctx, entry.UserID, durationSec, reason); err != nil {
				log.Printf("[Moderation] Kick timeout failed (user=%s, id=%s): %v", entry.UserName, entry.UserID, err)
				return err
			}
		}
	}

	detail := fmt.Sprintf("Timed out (%ds)", durationSec)
	var firstErr error
	if strings.TrimSpace(entry.ID) != "" {
		firstErr = s.persistAndBroadcastDeleteMessage(ctx, entry.Platform, entry.ID, detail)
	}
	if err := s.persistAndBroadcastUserModeration(ctx, entry.SessionID, false, time.Now().UTC(), entry.Platform, entry.UserID, entry.UserName, detail); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// ModerateBanUser permanently bans a user on the source platform, purges their queued TTS speech, and marks them Ignored in TownCrier.
func (s *Session) ModerateBanUser(ctx context.Context, entry eventlog.Entry, reason string) error {
	switch strings.ToLower(strings.TrimSpace(entry.Platform)) {
	case "twitch":
		if s.twitchConnector != nil && s.twitchOAuth != nil && s.twitchOAuth.HasToken() {
			if err := s.twitchConnector.BanOrTimeoutUser(ctx, entry.UserID, entry.UserName, 0, reason); err != nil {
				log.Printf("[Moderation] Twitch ban failed (user=%s, id=%s): %v", entry.UserName, entry.UserID, err)
				return err
			}
		}
	case "youtube":
		if s.youtubeConnector != nil && s.youtubeOAuth != nil && s.youtubeOAuth.HasToken() {
			if err := s.youtubeConnector.BanOrTimeoutUser(ctx, entry.UserID, 0); err != nil {
				log.Printf("[Moderation] YouTube ban failed (user=%s, id=%s): %v", entry.UserName, entry.UserID, err)
				return err
			}
		}
	case "kick":
		if s.kickConnector != nil && s.kickOAuth != nil && s.kickOAuth.HasToken() {
			if err := s.kickConnector.BanOrTimeoutUser(ctx, entry.UserID, 0, reason); err != nil {
				log.Printf("[Moderation] Kick ban failed (user=%s, id=%s): %v", entry.UserName, entry.UserID, err)
				return err
			}
		}
	}

	_, _ = s.setUserLocallyMutedTTS(entry.Platform, entry.UserID, entry.UserName, true)
	const detail = "Permanently banned by moderator"
	var firstErr error
	if strings.TrimSpace(entry.ID) != "" {
		firstErr = s.persistAndBroadcastDeleteMessage(ctx, entry.Platform, entry.ID, detail)
	}
	if err := s.persistAndBroadcastUserModeration(ctx, entry.SessionID, false, time.Now().UTC(), entry.Platform, entry.UserID, entry.UserName, detail); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// ToggleLocalMuteUserTTS toggles a user's local TTS mute (Ignored) state in TownCrier's viewer config
// and immediately aborts/purges their queued speech when muted. Works across all platforms.
func (s *Session) ToggleLocalMuteUserTTS(platform, userID, userName string) (bool, error) {
	currentlyMuted := s.IsUserLocallyMutedTTS(platform, userID, userName)
	nextMuted := !currentlyMuted
	if nextMuted {
		s.purgeUserSpeech(platform, userID, userName)
	}
	return s.setUserLocallyMutedTTS(platform, userID, userName, nextMuted)
}

// IsUserLocallyMutedTTS reports whether the given user is marked Ignored in TownCrier's ViewerConfig.
func (s *Session) IsUserLocallyMutedTTS(platform, userID, userName string) bool {
	cfg := s.ConfigSnapshot()
	if cfg == nil || len(cfg.Viewers) == 0 {
		return false
	}
	_, vc, ok := config.LookupViewerWithKey(cfg.Viewers, platform, userID, userName)
	return ok && vc.Ignored
}

func (s *Session) setUserLocallyMutedTTS(platform, userID, userName string, muted bool) (bool, error) {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		plat = "twitch"
	}
	handle := strings.TrimSpace(userName)
	if handle == "" {
		handle = strings.TrimSpace(userID)
	}
	if handle == "" {
		return false, errors.New("empty username")
	}

	err := s.UpdateConfig(func(c *config.Config) {
		if c.Viewers == nil {
			c.Viewers = make(map[string]config.ViewerConfig)
		}
		key, vc, found := config.LookupViewerWithKey(c.Viewers, plat, userID, userName)
		if !found {
			key = config.ViewerKey(plat, handle)
			vc = config.ViewerConfig{
				Platform: plat,
				UserID:   handle,
				Accounts: []config.ViewerAccount{{Platform: plat, UserID: handle}},
			}
		}
		vc.Ignored = muted
		if muted {
			vc.Allowed = false
		}
		c.Viewers[key] = vc
	})
	return muted, err
}

func (s *Session) purgeUserSpeech(platform, userID, userName string) {
	if s.queue == nil {
		return
	}
	id := strings.TrimSpace(userID)
	name := strings.TrimSpace(userName)
	if id != "" {
		s.queue.CancelUser(platform, id)
	}
	if name != "" && !strings.EqualFold(id, name) {
		s.queue.CancelUser(platform, name)
	}
}

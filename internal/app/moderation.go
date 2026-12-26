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

const maxDeletedMessageTombstones = 256

func deletedMessageKey(platform, msgID string) string {
	cleanID := strings.TrimSpace(msgID)
	if cleanID == "" {
		return ""
	}
	plat := strings.ToLower(strings.TrimSpace(platform))
	return plat + ":" + cleanID
}

func (s *Session) recordDeletedMessageID(platform, msgID string) {
	key := deletedMessageKey(platform, msgID)
	if key == "" {
		return
	}
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	if s.deletedMsgIDs == nil {
		s.deletedMsgIDs = make(map[string]struct{}, maxDeletedMessageTombstones)
	}
	if _, exists := s.deletedMsgIDs[key]; exists {
		return
	}
	if len(s.deletedMsgOrder) >= maxDeletedMessageTombstones {
		evict := s.deletedMsgOrder[0]
		s.deletedMsgOrder = s.deletedMsgOrder[1:]
		delete(s.deletedMsgIDs, evict)
	}
	s.deletedMsgIDs[key] = struct{}{}
	s.deletedMsgOrder = append(s.deletedMsgOrder, key)
}

func (s *Session) isDeletedMessageID(platform, msgID string) bool {
	key := deletedMessageKey(platform, msgID)
	if key == "" {
		return false
	}
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	_, ok := s.deletedMsgIDs[key]
	return ok
}

func (s *Session) moderationTimeFloor() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.startedAt
}

func (s *Session) persistAndBroadcastUserModeration(ctx context.Context, entry eventlog.Entry, detail string) {
	targetSessionID := entry.SessionID
	if targetSessionID <= 0 {
		targetSessionID = s.ActiveSessionID()
	}
	var sinceFloor time.Time
	var sinceUnixMs int64
	if targetSessionID <= 0 {
		sinceFloor = s.moderationTimeFloor()
		if !sinceFloor.IsZero() {
			sinceUnixMs = sinceFloor.UTC().UnixMilli()
		}
	}
	if elog := s.EventLogger(); elog != nil {
		if _, err := elog.MarkUserModerated(ctx, targetSessionID, sinceFloor, entry.Platform, entry.UserID, entry.UserName, detail); err != nil {
			log.Printf("[Moderation] Failed to persist user moderation (platform=%s, user_id=%s, user=%s): %v", entry.Platform, entry.UserID, entry.UserName, err)
		}
	}
	if srv := s.WSServer(); srv != nil && (targetSessionID > 0 || sinceUnixMs > 0) {
		srv.BroadcastOverlayModeration(ws.OverlayModerationEvent{
			Action:         string(chat.ModActionBanUser),
			Platform:       entry.Platform,
			SessionID:      targetSessionID,
			SinceUnixMs:    sinceUnixMs,
			TargetUserID:   strings.TrimSpace(entry.UserID),
			TargetUserName: strings.TrimSpace(entry.UserName),
		})
	}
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
		s.heldMu.Lock()
		exists := false
		for i := range s.heldMessages {
			if s.heldMessages[i].MessageID == ev.MessageID {
				s.heldMessages[i] = *ev
				exists = true
				break
			}
		}
		if !exists {
			// Append at the end (FIFO: oldest at top, newest at bottom)
			s.heldMessages = append(s.heldMessages, *ev)
		}
		s.heldMu.Unlock()

		if !exists {
			s.recordEventLog(&eventlog.Entry{
				ID:            "held-" + ev.MessageID,
				SessionID:     s.ActiveSessionID(),
				CreatedAt:     ev.HeldAt,
				UpdatedAt:     time.Now().UTC(),
				Platform:      "twitch",
				Channel:       ev.Channel,
				Kind:          string(chat.EventKindMessage),
				UserID:        ev.UserID,
				UserName:      ev.UserLogin,
				DisplayName:   ev.UserName,
				RawText:       ev.Text,
				PassedFilters: false,
				Spoken:        false,
				Outcome:       eventlog.OutcomeHeldForReview,
				OutcomeDetail: ev.Reason,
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

	if elog := s.EventLogger(); elog != nil {
		outcome := eventlog.OutcomeDroppedModeration
		detail := "AutoMod Denied (" + status + ")"
		if status == "APPROVED" || status == "ALLOW" {
			detail = "AutoMod Approved"
		}
		_ = elog.UpdateOutcome(context.Background(), "held-"+ev.MessageID, eventlog.OutcomeUpdate{
			Spoken:        false,
			Outcome:       outcome,
			OutcomeDetail: detail,
			UpdatedAt:     time.Now().UTC(),
		})
	}

	if status == "APPROVED" || status == "ALLOW" {
		if s.isDeletedMessageID("twitch", target.MessageID) {
			log.Printf("[Moderation] Skipping approved AutoMod message %s because it was already deleted", target.MessageID)
			return
		}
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
		if s.isDeletedMessageID("twitch", removed.MessageID) {
			log.Printf("[Moderation] Skipping resolved AutoMod message %s because it was already deleted", removed.MessageID)
			return nil
		}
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

	s.recordDeletedMessageID(entry.Platform, msgID)
	if s.queue != nil {
		s.queue.CancelMessage(msgID)
	}
	if elog := s.EventLogger(); elog != nil {
		if err := elog.UpdateOutcome(ctx, msgID, eventlog.OutcomeUpdate{
			Spoken:        false,
			Outcome:       eventlog.OutcomeDroppedModeration,
			OutcomeDetail: "Deleted by moderator",
			UpdatedAt:     time.Now().UTC(),
		}); err != nil {
			log.Printf("[Moderation] Failed to persist delete_message (platform=%s, msg=%s): %v", entry.Platform, msgID, err)
		}
	}
	if srv := s.WSServer(); srv != nil {
		srv.BroadcastOverlayModeration(ws.OverlayModerationEvent{
			Action:          string(chat.ModActionDeleteMessage),
			Platform:        entry.Platform,
			TargetMessageID: msgID,
		})
	}
	return nil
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

	s.purgeUserSpeech(entry.Platform, entry.UserID, entry.UserName)
	s.persistAndBroadcastUserModeration(ctx, entry, fmt.Sprintf("Timed out (%ds)", durationSec))
	return nil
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

	s.purgeUserSpeech(entry.Platform, entry.UserID, entry.UserName)
	_, _ = s.setUserLocallyMutedTTS(entry.Platform, entry.UserID, entry.UserName, true)
	s.persistAndBroadcastUserModeration(ctx, entry, "Permanently banned by moderator")
	return nil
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
	if id := strings.TrimSpace(userID); id != "" {
		s.queue.CancelUser(platform, id)
	}
	if name := strings.TrimSpace(userName); name != "" {
		s.queue.CancelUser(platform, name)
	}
}

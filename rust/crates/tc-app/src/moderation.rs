//! AutoMod held-for-review message queue and outbound moderation actions.
//!
//! Ported from Go `internal/app/moderation.go`.

use std::sync::atomic::Ordering;

use chrono::Utc;
use tc_chat::{Event, EventKind};
use tc_config::{lookup_viewer_with_key, viewer_key, ViewerAccount, ViewerConfig};
use tc_eventlog::{Entry, EventOutcome, OutcomeUpdate};
use tc_platform_twitch::AutoModHoldEvent;

use crate::session::{HeldListenerFn, Session};

impl Session {
    /// Returns a snapshot of all currently pending AutoMod/Blocked-Term held messages
    /// in strict FIFO order (oldest at index 0, newest at the end).
    pub fn held_messages(&self) -> Vec<AutoModHoldEvent> {
        self.inner.held_mu.lock().held_messages.clone()
    }

    /// Registers a listener invoked whenever the pending Held-for-Review queue changes.
    pub fn subscribe_held_messages(&self, f: HeldListenerFn) -> u64 {
        let id = self.inner.held_sub_seq.fetch_add(1, Ordering::Relaxed) + 1;
        self.inner.held_mu.lock().held_listeners.insert(id, f);
        id
    }

    pub fn unsubscribe_held_messages(&self, id: u64) {
        self.inner.held_mu.lock().held_listeners.remove(&id);
    }

    fn notify_held_listeners(&self) {
        let listeners: Vec<HeldListenerFn> = self
            .inner
            .held_mu
            .lock()
            .held_listeners
            .values()
            .cloned()
            .collect();
        for f in listeners {
            f();
        }
    }

    /// Processes an inbound Twitch EventSub `automod.message.hold` or `automod.message.update` event.
    pub fn handle_auto_mod_hold(&self, ev: Option<&AutoModHoldEvent>) {
        let Some(ev) = ev else {
            return;
        };
        if ev.message_id.trim().is_empty() {
            return;
        }
        let status = ev.status.trim().to_uppercase();
        if status.is_empty() || status == "PENDING" {
            let existed = {
                let mut hm = self.inner.held_mu.lock();
                if let Some(slot) = hm
                    .held_messages
                    .iter_mut()
                    .find(|m| m.message_id == ev.message_id)
                {
                    *slot = ev.clone();
                    true
                } else {
                    hm.held_messages.push(ev.clone());
                    false
                }
            };
            if !existed {
                self.record_event_log(&Entry {
                    id: format!("held-{}", ev.message_id),
                    session_id: self.active_session_id(),
                    created_at: Some(ev.held_at),
                    updated_at: Some(Utc::now()),
                    platform: "twitch".to_string(),
                    channel: ev.channel.clone(),
                    kind: EventKind::Message.as_str().to_string(),
                    user_id: ev.user_id.clone(),
                    user_name: ev.user_login.clone(),
                    display_name: ev.user_name.clone(),
                    raw_text: ev.text.clone(),
                    passed_filters: false,
                    spoken: false,
                    outcome: EventOutcome::HeldForReview,
                    outcome_detail: ev.reason.clone(),
                    ..Default::default()
                });
            }
            self.notify_held_listeners();
            return;
        }

        // Resolved (APPROVED, DENIED, EXPIRED)
        let removed = self.remove_held_message_by_id(&ev.message_id);
        let target = if let Some(ref r) = removed {
            if ev.text.is_empty() {
                r
            } else {
                ev
            }
        } else {
            ev
        };

        if let Some(elog) = self.event_logger() {
            let detail = if status == "APPROVED" || status == "ALLOW" {
                "AutoMod Approved".to_string()
            } else {
                format!("AutoMod Denied ({status})")
            };
            let _ = elog.update_outcome(
                &format!("held-{}", ev.message_id),
                &OutcomeUpdate {
                    spoken: false,
                    outcome: EventOutcome::DroppedModeration,
                    outcome_detail: detail,
                    speed: 0.0,
                    updated_at: Some(Utc::now()),
                },
            );
        }

        if status == "APPROVED" || status == "ALLOW" {
            let mut chat_ev = Event {
                id: target.message_id.clone(),
                platform: "twitch".to_string(),
                channel: target.channel.clone(),
                kind: EventKind::Message,
                timestamp: Utc::now(),
                user_id: target.user_id.clone(),
                user_name: target.user_login.clone(),
                display_name: target.user_name.clone(),
                text: target.text.clone(),
                ..Default::default()
            };
            let _ = self.dispatch_event(&mut chat_ev);
        }
    }

    fn remove_held_message_by_id(&self, msg_id: &str) -> Option<AutoModHoldEvent> {
        let clean = msg_id.trim();
        if clean.is_empty() {
            return None;
        }
        let removed = {
            let mut hm = self.inner.held_mu.lock();
            hm.held_messages
                .iter()
                .position(|m| m.message_id == clean)
                .map(|idx| hm.held_messages.remove(idx))
        };
        if removed.is_some() {
            self.notify_held_listeners();
        }
        removed
    }

    /// Calls Twitch Helix `POST /moderation/automod/message` (`"ALLOW"` or `"DENY"`)
    /// and updates the local Held-for-Review queue and TTS pipeline.
    pub async fn resolve_held_message(&self, msg_id: &str, action: &str) -> Result<(), String> {
        let clean_id = msg_id.trim().to_string();
        if clean_id.is_empty() {
            return Err("empty held message ID".to_string());
        }
        let clean_action = action.trim().to_uppercase();
        if clean_action != "ALLOW" && clean_action != "DENY" {
            return Err(format!("invalid action {action:?}"));
        }

        {
            let mut hm = self.inner.held_mu.lock();
            if !hm.held_resolving.insert(clean_id.clone()) {
                return Err(format!(
                    "held message {clean_id} resolution already in progress"
                ));
            }
        }

        struct ResolvingGuard<'a> {
            s: &'a Session,
            id: String,
        }
        impl Drop for ResolvingGuard<'_> {
            fn drop(&mut self) {
                self.s.inner.held_mu.lock().held_resolving.remove(&self.id);
            }
        }
        let _guard = ResolvingGuard {
            s: self,
            id: clean_id.clone(),
        };

        if self.inner.twitch_oauth.has_token() {
            if let Err(err) = self
                .inner
                .twitch_connector
                .resolve_automod_message(&clean_id, &clean_action)
                .await
            {
                if err.is_automod_not_found() && self.remove_held_message_by_id(&clean_id).is_some()
                {
                    if let Some(elog) = self.event_logger() {
                        let _ = elog.update_outcome(
                            &format!("held-{clean_id}"),
                            &OutcomeUpdate {
                                spoken: false,
                                outcome: EventOutcome::DroppedModeration,
                                outcome_detail: "AutoMod Expired / Already Resolved".to_string(),
                                speed: 0.0,
                                updated_at: Some(Utc::now()),
                            },
                        );
                    }
                }
                return Err(err.to_string());
            }
        }

        let removed = self.remove_held_message_by_id(&clean_id);
        if let Some(elog) = self.event_logger() {
            let detail = if clean_action == "ALLOW" {
                "AutoMod Approved by moderator"
            } else {
                "AutoMod Denied by moderator"
            };
            let _ = elog.update_outcome(
                &format!("held-{clean_id}"),
                &OutcomeUpdate {
                    spoken: false,
                    outcome: EventOutcome::DroppedModeration,
                    outcome_detail: detail.to_string(),
                    speed: 0.0,
                    updated_at: Some(Utc::now()),
                },
            );
        }

        if clean_action == "ALLOW" {
            if let Some(r) = removed {
                let mut chat_ev = Event {
                    id: r.message_id,
                    platform: "twitch".to_string(),
                    channel: r.channel,
                    kind: EventKind::Message,
                    timestamp: Utc::now(),
                    user_id: r.user_id,
                    user_name: r.user_login,
                    display_name: r.user_name,
                    text: r.text,
                    ..Default::default()
                };
                let _ = self.dispatch_event(&mut chat_ev);
            }
        }
        Ok(())
    }

    pub async fn moderate_delete_message(&self, entry: &Entry) -> Result<(), String> {
        let msg_id = entry.id.trim();
        if msg_id.is_empty() {
            return Err("empty message ID".to_string());
        }
        match entry.platform.trim().to_lowercase().as_str() {
            "twitch" if self.inner.twitch_oauth.has_token() => {
                self.inner
                    .twitch_connector
                    .delete_chat_message(msg_id)
                    .await
                    .map_err(|e| e.to_string())?;
            }
            "youtube" if self.inner.youtube_oauth.has_token() => {
                self.inner
                    .youtube_connector
                    .delete_chat_message(msg_id)
                    .await
                    .map_err(|e| e.to_string())?;
            }
            "kick" if self.inner.kick_oauth.has_token() => {
                self.inner
                    .kick_connector
                    .delete_chat_message(msg_id)
                    .await
                    .map_err(|e| e.to_string())?;
            }
            _ => {}
        }
        self.inner.queue.cancel_message(msg_id);
        if let Some(elog) = self.event_logger() {
            let _ = elog.update_outcome(
                msg_id,
                &OutcomeUpdate {
                    spoken: false,
                    outcome: EventOutcome::DroppedModeration,
                    outcome_detail: "Deleted by moderator".to_string(),
                    speed: 0.0,
                    updated_at: Some(Utc::now()),
                },
            );
        }
        Ok(())
    }

    pub async fn moderate_timeout_user(
        &self,
        entry: &Entry,
        duration_sec: i32,
        reason: &str,
    ) -> Result<(), String> {
        let dur = if duration_sec <= 0 { 600 } else { duration_sec };
        match entry.platform.trim().to_lowercase().as_str() {
            "twitch" if self.inner.twitch_oauth.has_token() => {
                self.inner
                    .twitch_connector
                    .ban_or_timeout_user(&entry.user_id, &entry.user_name, dur, reason)
                    .await
                    .map_err(|e| e.to_string())?;
            }
            "youtube" if self.inner.youtube_oauth.has_token() => {
                self.inner
                    .youtube_connector
                    .ban_or_timeout_user(&entry.user_id, dur)
                    .await
                    .map_err(|e| e.to_string())?;
            }
            "kick" if self.inner.kick_oauth.has_token() => {
                self.inner
                    .kick_connector
                    .ban_or_timeout_user(&entry.user_id, dur, reason)
                    .await
                    .map_err(|e| e.to_string())?;
            }
            _ => {}
        }
        self.purge_user_speech(&entry.platform, &entry.user_id, &entry.user_name);
        if !entry.id.is_empty() {
            if let Some(elog) = self.event_logger() {
                let _ = elog.update_outcome(
                    &entry.id,
                    &OutcomeUpdate {
                        spoken: false,
                        outcome: EventOutcome::DroppedModeration,
                        outcome_detail: format!("Timed out ({dur}s)"),
                        speed: 0.0,
                        updated_at: Some(Utc::now()),
                    },
                );
            }
        }
        Ok(())
    }

    pub async fn moderate_ban_user(&self, entry: &Entry, reason: &str) -> Result<(), String> {
        match entry.platform.trim().to_lowercase().as_str() {
            "twitch" if self.inner.twitch_oauth.has_token() => {
                self.inner
                    .twitch_connector
                    .ban_or_timeout_user(&entry.user_id, &entry.user_name, 0, reason)
                    .await
                    .map_err(|e| e.to_string())?;
            }
            "youtube" if self.inner.youtube_oauth.has_token() => {
                self.inner
                    .youtube_connector
                    .ban_or_timeout_user(&entry.user_id, 0)
                    .await
                    .map_err(|e| e.to_string())?;
            }
            "kick" if self.inner.kick_oauth.has_token() => {
                self.inner
                    .kick_connector
                    .ban_or_timeout_user(&entry.user_id, 0, reason)
                    .await
                    .map_err(|e| e.to_string())?;
            }
            _ => {}
        }
        self.purge_user_speech(&entry.platform, &entry.user_id, &entry.user_name);
        let _ = self.set_user_locally_muted_tts(
            &entry.platform,
            &entry.user_id,
            &entry.user_name,
            true,
        );
        if !entry.id.is_empty() {
            if let Some(elog) = self.event_logger() {
                let _ = elog.update_outcome(
                    &entry.id,
                    &OutcomeUpdate {
                        spoken: false,
                        outcome: EventOutcome::DroppedModeration,
                        outcome_detail: "Permanently banned by moderator".to_string(),
                        speed: 0.0,
                        updated_at: Some(Utc::now()),
                    },
                );
            }
        }
        Ok(())
    }

    pub fn toggle_local_mute_user_tts(
        &self,
        platform: &str,
        user_id: &str,
        user_name: &str,
    ) -> Result<bool, String> {
        let next_muted = !self.is_user_locally_muted_tts(platform, user_id, user_name);
        if next_muted {
            self.purge_user_speech(platform, user_id, user_name);
        }
        self.set_user_locally_muted_tts(platform, user_id, user_name, next_muted)
    }

    pub fn is_user_locally_muted_tts(
        &self,
        platform: &str,
        user_id: &str,
        user_name: &str,
    ) -> bool {
        let cfg = self.config_snapshot();
        if cfg.viewers.is_empty() {
            return false;
        }
        lookup_viewer_with_key(&cfg.viewers, platform, user_id, user_name)
            .is_some_and(|(_, vc)| vc.ignored)
    }

    fn set_user_locally_muted_tts(
        &self,
        platform: &str,
        user_id: &str,
        user_name: &str,
        muted: bool,
    ) -> Result<bool, String> {
        let plat = {
            let p = platform.trim().to_lowercase();
            if p.is_empty() {
                "twitch".to_string()
            } else {
                p
            }
        };
        let handle = if !user_name.trim().is_empty() {
            user_name.trim().to_string()
        } else {
            user_id.trim().to_string()
        };
        if handle.is_empty() {
            return Err("empty username".to_string());
        }
        self.update_config(|c| {
            let (key, mut vc) = match lookup_viewer_with_key(&c.viewers, &plat, user_id, user_name)
            {
                Some((k, existing)) => (k.to_string(), existing.clone()),
                None => (
                    viewer_key(&plat, &handle),
                    ViewerConfig {
                        platform: plat.clone(),
                        user_id: handle.clone(),
                        accounts: vec![ViewerAccount {
                            platform: plat.clone(),
                            user_id: handle.clone(),
                        }],
                        ..Default::default()
                    },
                ),
            };
            vc.ignored = muted;
            if muted {
                vc.allowed = false;
            }
            c.viewers.insert(key, vc);
        })?;
        Ok(muted)
    }

    fn purge_user_speech(&self, platform: &str, user_id: &str, user_name: &str) {
        if !user_id.trim().is_empty() {
            self.inner.queue.cancel_user(platform, user_id.trim());
        }
        if !user_name.trim().is_empty() {
            self.inner.queue.cancel_user(platform, user_name.trim());
        }
    }
}

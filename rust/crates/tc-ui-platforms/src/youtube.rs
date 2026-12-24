//! YouTube Live platform tab view: connection, multi-profile PKCE OAuth,
//! live chat latency notice, read rules, notifications, and overrides.
//!
//! Ported from Go `internal/ui/youtube_tab.go`.

use std::sync::Arc;

use egui::{ComboBox, RichText, ScrollArea, TextEdit, Ui};
use parking_lot::Mutex;
use tc_ui_kit::{
    badge_pill, callout_banner, form_row, open_external_url, row_card, section_card, toggle_switch,
    BadgeTone, UiContext, UiEvent, COLOR_DISABLED_SLATE,
};

use crate::common::{
    platform_subnav_bar, status_indicator_row, NotificationEventSpec, NotificationsCard,
    ReadRulesCard,
};
use crate::overrides::PlatformOverridesPanel;
use crate::template_vars::PlatformRoleDef;

const YOUTUBE_ROLES: &[PlatformRoleDef] = &[
    PlatformRoleDef {
        key: "broadcaster",
        label: "Owner / Broadcaster",
    },
    PlatformRoleDef {
        key: "mod",
        label: "Moderator",
    },
    PlatformRoleDef {
        key: "vip",
        label: "Verified",
    },
    PlatformRoleDef {
        key: "subscriber",
        label: "Channel Member",
    },
];

const YOUTUBE_NOTIFICATIONS: &[NotificationEventSpec] = &[
    NotificationEventSpec {
        key: "super_chat",
        label: "Super Chat",
        fallback_template: "{user} sent {amount} {currency}! {message}",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "super_sticker",
        label: "Super Sticker",
        fallback_template: "{user} sent a {amount} {currency} super sticker!",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "gift",
        label: "Gifts (Jewels)",
        fallback_template: "{user} sent {gift}!",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "sub",
        label: "New Member",
        fallback_template: "{user} just became a member!",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "resub",
        label: "Member Milestone",
        fallback_template: "{user} has been a member for {months} months! {message}",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "gift_sub",
        label: "Gifted Memberships",
        fallback_template: "{user} gifted {count} memberships!",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "gift_redemption",
        label: "Gift Membership Received",
        fallback_template: "{user} received a gift membership from {recipient}!",
        default_enabled: false,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "raid",
        label: "Live Redirect / Raid",
        fallback_template: "{user} raided with a live redirect!",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "charity_donation",
        label: "Charity Donation",
        fallback_template: "{user} donated {amount} {currency}! {message}",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
];

#[derive(Default)]
struct YouTubeOAuthMailbox {
    busy: bool,
    pending_result: Option<Result<String, String>>,
}

/// YouTube Live platform settings tab view.
pub struct YouTubeTabView {
    session: Arc<tc_app::Session>,
    pub enabled: bool,
    pub channel: String,
    pub tts_enabled: bool,

    oauth_connected: bool,
    oauth_ident: String,
    active_profile_label: String,
    profile_labels: Vec<String>,

    status_code: String,
    status_detail: String,
    live_override: bool,
    active_section: usize,
    mailbox: Arc<Mutex<YouTubeOAuthMailbox>>,

    pub read_rules: ReadRulesCard,
    pub notifications: NotificationsCard,
    pub overrides: PlatformOverridesPanel,
}

impl YouTubeTabView {
    /// Creates a new `YouTubeTabView` bound to `session`.
    pub fn new(session: Arc<tc_app::Session>) -> Self {
        let cfg = session.config();
        let p = cfg.platforms.get("youtube").cloned().unwrap_or_default();
        let mut view = Self {
            session,
            enabled: p.enabled,
            channel: p.account_name.clone(),
            tts_enabled: cfg.tts.enabled,
            oauth_connected: false,
            oauth_ident: String::new(),
            active_profile_label: String::new(),
            profile_labels: Vec::new(),
            status_code: "disabled".into(),
            status_detail: "Disabled".into(),
            live_override: false,
            active_section: 0,
            mailbox: Arc::new(Mutex::new(YouTubeOAuthMailbox::default())),
            read_rules: ReadRulesCard::new(
                "youtube",
                &cfg,
                YOUTUBE_ROLES,
                "Paid Only (Super Chats, Super Stickers, Gifts & Memberships)",
                false,
            ),
            notifications: NotificationsCard::new("youtube", YOUTUBE_NOTIFICATIONS, &cfg),
            overrides: PlatformOverridesPanel::new("youtube", "YouTube", &cfg),
        };
        view.refresh_oauth_cache();
        view.recompute_default_status();
        view
    }

    /// Returns whether YouTube OAuth has an active token.
    pub fn oauth_connected(&self) -> bool {
        self.oauth_connected
    }

    /// Returns the currently known saved YouTube OAuth profile labels.
    pub fn profile_labels(&self) -> &[String] {
        &self.profile_labels
    }

    /// Returns the current `(status_code, display_detail)` pair.
    pub fn status(&self) -> (&str, &str) {
        (&self.status_code, &self.status_detail)
    }

    /// Synchronizes all fields and cached OAuth metadata from the session configuration.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        if let Some(p) = cfg.platforms.get("youtube") {
            self.enabled = p.enabled;
            self.channel = p.account_name.clone();
        }
        self.tts_enabled = cfg.tts.enabled;
        self.read_rules.sync_from_config(&cfg);
        self.notifications.sync_from_config(&cfg);
        self.overrides.sync_from_config(&cfg);
        self.refresh_oauth_cache();
        if !self.live_override {
            self.recompute_default_status();
        }
    }

    /// Refreshes cached YouTube OAuth profile list and active identity.
    pub fn refresh_oauth_cache(&mut self) {
        let oauth = self.session.youtube_oauth();
        self.oauth_connected = oauth.has_token();
        self.profile_labels.clear();
        self.active_profile_label.clear();
        self.oauth_ident.clear();

        if self.oauth_connected {
            if let Ok(tok) = oauth.load_token() {
                self.active_profile_label = tok.display_label();
                self.oauth_ident = if !tok.channel_handle.is_empty() {
                    tok.channel_handle.clone()
                } else if !tok.channel_title.is_empty() {
                    tok.channel_title.clone()
                } else {
                    tok.channel_id.clone()
                };
                if self.channel.trim().is_empty() {
                    let target = tok
                        .channel_handle
                        .strip_prefix('@')
                        .unwrap_or(&tok.channel_handle);
                    let target = if target.is_empty() {
                        tok.channel_id.as_str()
                    } else {
                        target
                    };
                    if !target.is_empty() {
                        self.channel = target.to_string();
                    }
                }
            }
            for prof in oauth.list_profiles() {
                self.profile_labels.push(prof.display_label());
            }
        }
    }

    /// Selects a saved YouTube OAuth profile by display label or key.
    pub fn select_profile(&mut self, label: &str) -> bool {
        let oauth = self.session.youtube_oauth();
        if let Ok(prof) = oauth.select_profile(label) {
            let target = prof
                .channel_handle
                .strip_prefix('@')
                .unwrap_or(&prof.channel_handle);
            let target = if target.is_empty() {
                prof.channel_id.as_str()
            } else {
                target
            };
            if !target.is_empty() {
                self.channel = target.to_string();
            }
            self.refresh_oauth_cache();
            if !self.live_override {
                self.recompute_default_status();
            }
            return true;
        }
        false
    }

    /// Handles incoming reactive `UiEvent` messages for YouTube.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::PlatformStatus {
                platform,
                status,
                detail,
            } if platform.eq_ignore_ascii_case("youtube") => {
                self.live_override = true;
                match status.as_str() {
                    "connected" | "live" => {
                        self.status_code = status.clone();
                        self.status_detail = format!("Live ({detail})");
                    }
                    "waiting" => {
                        self.status_code = "waiting".into();
                        self.status_detail = format!("Waiting for Stream to Go Live ({detail})...");
                    }
                    "connecting" => {
                        self.status_code = "connecting".into();
                        self.status_detail = format!("Connecting ({detail})...");
                    }
                    _ => {
                        self.live_override = false;
                        self.recompute_default_status();
                    }
                }
            }
            UiEvent::ConfigChanged => self.sync_from_config(),
            _ => {}
        }
    }

    fn recompute_default_status(&mut self) {
        let channel = if !self.channel.trim().is_empty() {
            self.channel.trim().to_string()
        } else if self.oauth_connected && !self.active_profile_label.is_empty() {
            self.active_profile_label.clone()
        } else if self.oauth_connected {
            "OAuth".to_string()
        } else {
            String::new()
        };

        if !self.enabled {
            self.status_code = "disabled".into();
            self.status_detail = "Disabled".into();
        } else if channel.is_empty() {
            self.status_code = "needs_config".into();
            self.status_detail = "Needs Channel Name or Video URL".into();
        } else {
            self.status_code = "waiting".into();
            self.status_detail = format!("Waiting for Stream ({channel})...");
        }
    }

    fn poll_mailbox(&mut self, ctx: &mut UiContext) {
        let res = self.mailbox.lock().pending_result.take();
        if let Some(res) = res {
            match res {
                Ok(msg) => {
                    self.refresh_oauth_cache();
                    if !self.live_override {
                        self.recompute_default_status();
                    }
                    if !msg.is_empty() {
                        ctx.toast_success(msg);
                    }
                }
                Err(e) => {
                    ctx.toast_error(format!("YouTube OAuth error: {e}"));
                }
            }
        }
    }

    fn start_oauth(&mut self, ctx: &mut UiContext) {
        {
            let mut mb = self.mailbox.lock();
            if mb.busy {
                return;
            }
            mb.busy = true;
        }
        ctx.set_status("Select your Google account & YouTube profile in browser...");
        let oauth = ctx.session.youtube_oauth();
        let mb = Arc::clone(&self.mailbox);
        let bus = ctx.bus.clone();
        ctx.spawn(async move {
            let outcome = oauth
                .authenticate_pkce(Some(|auth_url: &str| {
                    open_external_url(auth_url).map_err(tc_platform_youtube::YouTubeError::Other)
                }))
                .await;
            {
                let mut guard = mb.lock();
                guard.busy = false;
                guard.pending_result = Some(match outcome {
                    Ok(_) => Ok("Connected YouTube profile!".to_string()),
                    Err(e) => Err(e.to_string()),
                });
            }
            bus.send(UiEvent::ConfigChanged);
        });
    }

    fn disconnect_profile(&mut self, ctx: &mut UiContext) {
        let oauth = ctx.session.youtube_oauth();
        let mb = Arc::clone(&self.mailbox);
        let bus = ctx.bus.clone();
        ctx.spawn(async move {
            let _ = oauth.disconnect().await;
            mb.lock().pending_result = Some(Ok("Disconnected YouTube profile.".to_string()));
            bus.send(UiEvent::ConfigChanged);
        });
    }

    /// Renders the complete YouTube Live tab inside `ui`.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        self.poll_mailbox(ctx);

        let sections = if self.tts_enabled {
            &["Connection", "Read Rules", "Notifications", "Overrides"][..]
        } else {
            &["Connection"][..]
        };
        if self.active_section >= sections.len() {
            self.active_section = 0;
        }

        if sections.len() > 1 {
            platform_subnav_bar(ui, "youtube_subnav", sections, &mut self.active_section);
            ui.add_space(8.0);
        }

        ScrollArea::vertical()
            .id_salt("youtube_tab_scroll")
            .show(ui, |ui| match self.active_section {
                0 => self.render_connection_card(ui, ctx),
                1 => {
                    self.read_rules
                        .ui(ui, "Control which YouTube messages are spoken aloud", ctx);
                }
                2 => {
                    self.notifications.ui(
                        ui,
                        "Spoken alert templates for YouTube Super Chats, Gifts & Memberships",
                        None,
                        self.oauth_connected,
                        ctx,
                    );
                }
                _ => {
                    self.overrides.ui(ui, ctx);
                }
            });
    }

    fn render_connection_card(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let mut dirty = false;
        let busy = self.mailbox.lock().busy;

        section_card(
            ui,
            "YouTube Live Connection",
            "Auto-detects live broadcasts and reads chat & paid events",
            |ui| {
                ui.horizontal(|ui| {
                    if toggle_switch(ui, &mut self.enabled).changed() {
                        dirty = true;
                    }
                    ui.label(RichText::new("Enable YouTube Live Integration").strong());
                    if self.oauth_connected {
                        badge_pill(ui, "OAuth Connected", BadgeTone::Emerald);
                    } else {
                        badge_pill(ui, "Zero-Config Mode", BadgeTone::Sky);
                    }
                });

                if !self.oauth_connected {
                    ui.add_space(6.0);
                    form_row(ui, 185.0, "Channel Name or Video URL:", |ui| {
                        let resp = ui.add(
                            TextEdit::singleline(&mut self.channel)
                                .hint_text(
                                    "e.g. mrpoundsign or https://www.youtube.com/watch?v=...",
                                )
                                .desired_width(ui.available_width().clamp(220.0, 440.0)),
                        );
                        if resp.changed() {
                            dirty = true;
                        }
                    });
                }

                ui.add_space(6.0);
                status_indicator_row(ui, &self.status_code, &self.status_detail);

                ui.add_space(4.0);
                callout_banner(
                    ui,
                    "Live Chat Latency Note: YouTube Live chat is delivered via polling intervals (~2–5s typical latency, slightly higher on high-volume streams). Super Chats, Super Stickers, Gifts (Jewels), and Memberships are always prioritized.",
                    BadgeTone::Sky,
                );

                if !self.oauth_connected {
                    ui.add_space(4.0);
                    ui.label(
                        RichText::new(
                            "Zero-Config Mode: Enter your YouTube channel name, channel URL, or live video URL (no @ required). Public chat, Super Chats, Super Stickers, Gifts (Jewels), and Memberships work automatically with no OAuth or API key needed.",
                        )
                        .size(11.5)
                        .color(COLOR_DISABLED_SLATE),
                    );
                }

                ui.add_space(6.0);
                row_card(ui, |ui| {
                    ui.horizontal(|ui| {
                        let status_text = if self.oauth_connected {
                            if !self.oauth_ident.is_empty() {
                                format!("YouTube OAuth: Connected ({})", self.oauth_ident)
                            } else {
                                "YouTube OAuth: Connected".to_string()
                            }
                        } else {
                            "YouTube OAuth: Not Connected".to_string()
                        };
                        ui.label(RichText::new(status_text).strong());

                        ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                            if self.oauth_connected && ui.button("Disconnect Profile").clicked() {
                                self.disconnect_profile(ctx);
                            }
                            let connect_lbl = if busy {
                                "Waiting for Google Sign-In..."
                            } else if self.oauth_connected {
                                "Add / Switch Profile (OAuth)"
                            } else {
                                "Connect YouTube OAuth"
                            };
                            let clicked = if self.oauth_connected {
                                ui.add_enabled(!busy, egui::Button::new(connect_lbl))
                                    .clicked()
                            } else {
                                ui.add_enabled(
                                    !busy,
                                    egui::Button::new(
                                        RichText::new(connect_lbl)
                                            .strong()
                                            .color(tc_ui_kit::COLOR_OBSIDIAN_SLATE),
                                    )
                                    .fill(tc_ui_kit::COLOR_SKY_BLUE),
                                )
                                .clicked()
                            };
                            if clicked {
                                self.start_oauth(ctx);
                            }
                        });
                    });

                    if self.oauth_connected && !self.profile_labels.is_empty() {
                        ui.add_space(4.0);
                        let mut selected_profile = self.active_profile_label.clone();
                        let labels = self.profile_labels.clone();
                        form_row(ui, 130.0, "Connected Profile:", |ui| {
                            ComboBox::from_id_salt("youtube_profile_select")
                                .selected_text(&selected_profile)
                                .width(280.0)
                                .show_ui(ui, |ui| {
                                    for lbl in &labels {
                                        if ui
                                            .selectable_label(selected_profile == *lbl, lbl)
                                            .clicked()
                                        {
                                            selected_profile = lbl.clone();
                                        }
                                    }
                                });
                        });
                        if selected_profile != self.active_profile_label
                            && self.select_profile(&selected_profile)
                        {
                            let ch = self.channel.clone();
                            let _ = ctx.session.update_config(|c| {
                                let p = c.platforms.entry("youtube".into()).or_default();
                                p.account_name = ch.clone();
                            });
                            ctx.set_status(format!(
                                "Switched YouTube profile to {selected_profile}"
                            ));
                        }
                    }

                    let mod_hint = if self.oauth_connected {
                        "Authenticated Mode: Direct broadcast, Private & Unlisted stream detection, automatic liveChatId resolution, and Chat Log moderation (Delete, Timeout, Ban) are active."
                    } else {
                        "Optional OAuth: Sign in with Google/YouTube to enable direct broadcast detection (including Private & Unlisted streams) and Chat Log moderation (Delete, Timeout, Ban)."
                    };
                    ui.label(
                        RichText::new(mod_hint)
                            .size(11.5)
                            .color(COLOR_DISABLED_SLATE),
                    );
                });
            },
        );

        if dirty {
            let enabled = self.enabled;
            let ch = self.channel.trim().to_string();
            let _ = ctx.session.update_config(|c| {
                let p = c.platforms.entry("youtube".into()).or_default();
                p.enabled = enabled;
                if enabled {
                    p.ever_enabled = true;
                }
                p.account_name = ch.clone();
            });
            if !self.live_override {
                self.recompute_default_status();
            }
            ctx.set_status("Settings saved.");
        }
    }
}

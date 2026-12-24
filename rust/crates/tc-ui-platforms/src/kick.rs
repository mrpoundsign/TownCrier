//! Kick platform tab view: connection, PKCE OAuth, channel lookup helper,
//! read rules, notifications, and overrides.
//!
//! Ported from Go `internal/ui/kick_tab.go`.

use std::sync::Arc;

use egui::{RichText, ScrollArea, TextEdit, Ui};
use parking_lot::Mutex;
use tc_platform_kick::oauth::BOT_WRITE_KICK_SCOPES;
use tc_ui_kit::{
    badge_pill, callout_banner, form_row, open_external_url, primary_button, row_card,
    section_card, toggle_switch, BadgeTone, UiContext, UiEvent, COLOR_DISABLED_SLATE,
};

use crate::common::{
    platform_subnav_bar, status_indicator_row, NotificationEventSpec, NotificationsCard,
    ReadRulesCard,
};
use crate::overrides::PlatformOverridesPanel;
use crate::template_vars::PlatformRoleDef;

pub const KICK_CHANNEL_INFO_LOOKUP_URL: &str = "https://b3ck.com/kick/info/";

const KICK_ROLES: &[PlatformRoleDef] = &[
    PlatformRoleDef {
        key: "broadcaster",
        label: "Broadcaster",
    },
    PlatformRoleDef {
        key: "mod",
        label: "Moderator",
    },
    PlatformRoleDef {
        key: "vip",
        label: "VIP",
    },
    PlatformRoleDef {
        key: "og",
        label: "OG / Founder",
    },
    PlatformRoleDef {
        key: "subscriber",
        label: "Subscriber",
    },
    PlatformRoleDef {
        key: "follower",
        label: "Follower",
    },
];

const KICK_NOTIFICATIONS: &[NotificationEventSpec] = &[
    NotificationEventSpec {
        key: "sub",
        label: "New Subscriber",
        fallback_template: "{user} just subscribed on Kick!",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "resub",
        label: "Resubscription",
        fallback_template: "{user} resubscribed for {months} months!",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "gift_sub",
        label: "Gifted Subscriptions",
        fallback_template: "{user} gifted {count} subscriptions!",
        default_enabled: true,
        has_threshold: true,
        threshold_label: "Min:",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "gift",
        label: "Gifts / Kicks",
        fallback_template: "{user} sent {count} {reward}: {message}",
        default_enabled: true,
        has_threshold: true,
        threshold_label: "Min:",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "redemption",
        label: "Channel Reward Redemption",
        fallback_template: "{user} redeemed {reward}: {message}",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "raid",
        label: "Host / Raid",
        fallback_template: "{user} hosted with {viewers} viewers!",
        default_enabled: true,
        has_threshold: true,
        threshold_label: "Min:",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "follow",
        label: "New Followers",
        fallback_template: "{user} followed on Kick!",
        default_enabled: false,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
];

#[derive(Default)]
struct KickOAuthMailbox {
    busy: bool,
    pending_result: Option<Result<String, String>>,
}

/// Kick platform settings tab view.
pub struct KickTabView {
    session: Arc<tc_app::Session>,
    pub enabled: bool,
    pub channel: String,
    pub tts_enabled: bool,

    oauth_connected: bool,
    oauth_slug: String,
    missing_scopes: Vec<String>,

    status_code: String,
    status_detail: String,
    live_override: bool,
    active_section: usize,
    mailbox: Arc<Mutex<KickOAuthMailbox>>,

    pub read_rules: ReadRulesCard,
    pub notifications: NotificationsCard,
    pub overrides: PlatformOverridesPanel,
}

impl KickTabView {
    /// Creates a new `KickTabView` bound to `session`.
    pub fn new(session: Arc<tc_app::Session>) -> Self {
        let cfg = session.config();
        let p = cfg.platforms.get("kick").cloned().unwrap_or_default();
        let mut view = Self {
            session,
            enabled: p.enabled,
            channel: p.account_name.clone(),
            tts_enabled: cfg.tts.enabled,
            oauth_connected: false,
            oauth_slug: String::new(),
            missing_scopes: Vec::new(),
            status_code: "disabled".into(),
            status_detail: "Disabled".into(),
            live_override: false,
            active_section: 0,
            mailbox: Arc::new(Mutex::new(KickOAuthMailbox::default())),
            read_rules: ReadRulesCard::new(
                "kick",
                &cfg,
                KICK_ROLES,
                "Paid Only (Only read Subscriptions and Gifted Subs)",
                false,
            ),
            notifications: NotificationsCard::new("kick", KICK_NOTIFICATIONS, &cfg),
            overrides: PlatformOverridesPanel::new("kick", "Kick", &cfg),
        };
        view.refresh_oauth_cache();
        view.recompute_default_status();
        view
    }

    /// Returns whether Kick OAuth has an active token.
    pub fn oauth_connected(&self) -> bool {
        self.oauth_connected
    }

    /// Returns the current `(status_code, display_detail)` pair.
    pub fn status(&self) -> (&str, &str) {
        (&self.status_code, &self.status_detail)
    }

    /// Synchronizes all fields and cached OAuth state from the session configuration.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        if let Some(p) = cfg.platforms.get("kick") {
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

    /// Refreshes cached Kick OAuth token metadata and missing bot scopes.
    pub fn refresh_oauth_cache(&mut self) {
        let oauth = self.session.kick_oauth();
        self.oauth_connected = oauth.has_token();
        if self.oauth_connected {
            if let Ok(tok) = oauth.load_token() {
                self.oauth_slug = tok.slug.clone();
                if self.channel.trim().is_empty() && !self.oauth_slug.is_empty() {
                    self.channel = self.oauth_slug.clone();
                }
            }
            self.missing_scopes = oauth.missing_scopes(BOT_WRITE_KICK_SCOPES);
        } else {
            self.oauth_slug.clear();
            self.missing_scopes.clear();
        }
    }

    /// Handles incoming reactive `UiEvent` messages for Kick.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::PlatformStatus {
                platform,
                status,
                detail,
            } if platform.eq_ignore_ascii_case("kick") => {
                self.live_override = true;
                match status.as_str() {
                    "connected" | "live" => {
                        self.status_code = status.clone();
                        self.status_detail = format!("Live ({detail})");
                    }
                    "waiting" => {
                        self.status_code = "waiting".into();
                        self.status_detail = "Connected to Chat (Waiting for Stream)...".into();
                    }
                    "connecting" => {
                        self.status_code = "connecting".into();
                        self.status_detail = format!("Connecting ({detail})...");
                    }
                    "disconnected" => {
                        if self.enabled && !detail.is_empty() && detail != "Stopped" {
                            self.status_code = "disconnected".into();
                            self.status_detail = format!("Disconnected ({detail})");
                        } else if self.enabled
                            && !self.channel.trim().is_empty()
                            && detail.is_empty()
                        {
                            self.status_code = "waiting".into();
                            self.status_detail =
                                format!("Waiting for Stream ({})...", self.channel.trim());
                        } else {
                            self.status_code = "disconnected".into();
                            self.status_detail = "Disconnected".into();
                        }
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
        if !self.enabled {
            self.status_code = "disabled".into();
            self.status_detail = "Disabled".into();
        } else if self.channel.trim().is_empty() && !self.oauth_connected {
            self.status_code = "needs_config".into();
            self.status_detail = "Needs Kick Channel or URL".into();
        } else {
            let ch = if !self.channel.trim().is_empty() {
                self.channel.trim()
            } else {
                self.oauth_slug.as_str()
            };
            self.status_code = "waiting".into();
            self.status_detail = format!("Waiting for Stream ({ch})...");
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
                    ctx.toast_error(format!("Kick OAuth error: {e}"));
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
        ctx.set_status("Authorize TownCrier on Kick in browser...");
        let oauth = ctx.session.kick_oauth();
        let mb = Arc::clone(&self.mailbox);
        let bus = ctx.bus.clone();
        ctx.spawn(async move {
            let outcome = oauth
                .authenticate_pkce(|auth_url: String| open_external_url(&auth_url))
                .await;
            {
                let mut guard = mb.lock();
                guard.busy = false;
                guard.pending_result = Some(match outcome {
                    Ok(tok) if !tok.slug.is_empty() => {
                        Ok(format!("Kick OAuth connected (@{}).", tok.slug))
                    }
                    Ok(_) => Ok("Kick OAuth connected.".to_string()),
                    Err(e) => Err(e.to_string()),
                });
            }
            bus.send(UiEvent::ConfigChanged);
        });
    }

    fn disconnect_oauth(&mut self, ctx: &mut UiContext) {
        let oauth = ctx.session.kick_oauth();
        let mb = Arc::clone(&self.mailbox);
        let bus = ctx.bus.clone();
        ctx.spawn(async move {
            let _ = oauth.disconnect().await;
            mb.lock().pending_result = Some(Ok("Disconnected Kick OAuth.".to_string()));
            bus.send(UiEvent::ConfigChanged);
        });
        self.oauth_connected = false;
        self.oauth_slug.clear();
        self.missing_scopes.clear();
    }

    /// Renders the complete Kick tab inside `ui`.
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
            platform_subnav_bar(ui, "kick_subnav", sections, &mut self.active_section);
            ui.add_space(8.0);
        }

        ScrollArea::vertical()
            .id_salt("kick_tab_scroll")
            .show(ui, |ui| match self.active_section {
                0 => self.render_connection_card(ui, ctx),
                1 => {
                    self.read_rules.ui(
                        ui,
                        "Control which Kick messages are spoken aloud",
                        ctx,
                    );
                }
                2 => {
                    self.notifications.ui(
                        ui,
                        "Spoken alert templates and minimum thresholds for Kick Subscriptions, Gifted Subs, Gifts, Hosts & Follows",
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
            "Kick Connection",
            "Connects to Kick live chat & events via Pusher WebSocket + Official API v1",
            |ui| {
                ui.horizontal(|ui| {
                    if toggle_switch(ui, &mut self.enabled).changed() {
                        dirty = true;
                    }
                    ui.label(RichText::new("Enable Kick Integration").strong());
                    if self.oauth_connected {
                        badge_pill(ui, "OAuth Connected", BadgeTone::Emerald);
                    } else {
                        badge_pill(ui, "Pusher WebSocket", BadgeTone::Amber);
                    }
                });

                if !self.oauth_connected {
                    ui.add_space(6.0);
                    form_row(ui, 155.0, "Kick Channel or URL:", |ui| {
                        let resp = ui.add(
                            TextEdit::singleline(&mut self.channel)
                                .hint_text("e.g. channelname, channelname#chatroom_id, or URL")
                                .desired_width(ui.available_width().clamp(220.0, 440.0)),
                        );
                        if resp.changed() {
                            dirty = true;
                        }
                    });
                }

                ui.add_space(6.0);
                status_indicator_row(ui, &self.status_code, &self.status_detail);

                if !self.oauth_connected {
                    ui.add_space(4.0);
                    ui.label(
                        RichText::new(
                            "Unofficial Pusher WebSocket Connector: Enter your Kick channel name or URL. Tip: If Cloudflare blocks automatic channel lookup, enter channelname#chatroom_id (or channelname#channel_id:chatroom_id).",
                        )
                        .size(11.5)
                        .color(COLOR_DISABLED_SLATE),
                    );
                    if ui
                        .hyperlink("Look up Kick Channel & Chatroom ID (b3ck.com/kick/info)")
                        .clicked()
                    {
                        let _ = open_external_url(KICK_CHANNEL_INFO_LOOKUP_URL);
                    }
                }

                ui.add_space(6.0);
                row_card(ui, |ui| {
                    ui.horizontal(|ui| {
                        let status_text = if self.oauth_connected {
                            if !self.oauth_slug.is_empty() {
                                format!("Kick OAuth: Connected (@{})", self.oauth_slug)
                            } else {
                                "Kick OAuth: Connected".to_string()
                            }
                        } else {
                            "Kick OAuth: Not Connected".to_string()
                        };
                        ui.label(RichText::new(status_text).strong());

                        ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                            if self.oauth_connected && ui.button("Disconnect").clicked() {
                                self.disconnect_oauth(ctx);
                            }
                            let label = if busy {
                                "Waiting for Kick Sign-In..."
                            } else if self.oauth_connected {
                                "Reconnect Kick OAuth"
                            } else {
                                "Connect Kick OAuth"
                            };
                            let clicked = if self.oauth_connected {
                                ui.add_enabled(!busy, egui::Button::new(label)).clicked()
                            } else {
                                ui.add_enabled(
                                    !busy,
                                    egui::Button::new(
                                        RichText::new(label)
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

                    let mod_hint = if self.oauth_connected {
                        "Authenticated Mode: Official Kick Public API v1 channel & live stream detection and Chat Log moderation (Delete, Timeout, Ban) are active."
                    } else {
                        "Optional OAuth: Sign in with Kick (OAuth 2.1 PKCE) to enable official Public API v1 channel/live detection and Chat Log moderation (Delete, Timeout, Ban)."
                    };
                    ui.label(
                        RichText::new(mod_hint)
                            .size(11.5)
                            .color(COLOR_DISABLED_SLATE),
                    );
                });

                if self.oauth_connected && !self.missing_scopes.is_empty() {
                    ui.add_space(4.0);
                    callout_banner(
                        ui,
                        &format!(
                            "Connected Kick account is missing Bot Action permission(s): {}. Re-authorize to enable Kick stream updates and reward toggles.",
                            self.missing_scopes.join(", ")
                        ),
                        BadgeTone::Amber,
                    );
                    if primary_button(ui, "Re-authorize Kick").clicked() {
                        self.start_oauth(ctx);
                    }
                }
            },
        );

        if dirty {
            let enabled = self.enabled;
            let ch = self.channel.trim().to_string();
            let _ = ctx.session.update_config(|c| {
                let p = c.platforms.entry("kick".into()).or_default();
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

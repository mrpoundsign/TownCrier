//! Twitch platform tab view: connection, Device Code OAuth (broadcaster + secondary bot),
//! EventSub/IRC badge, channel point reward & mod commands, read rules, notifications, and overrides.
//!
//! Ported from Go `internal/ui/twitch_tab.go`.

use std::sync::Arc;

use egui::{RichText, ScrollArea, TextEdit, Ui};
use parking_lot::Mutex;
use tc_config::Config;
use tc_platform_twitch::oauth::{
    DeviceCodeResponse, BOT_ACCOUNT_TWITCH_SCOPES, BOT_WRITE_TWITCH_SCOPES,
};
use tc_ui_kit::{
    badge_pill, callout_banner, danger_button, form_row, open_external_url, primary_button,
    row_card, section_card, subgroup_box, BadgeTone, UiContext, UiEvent, COLOR_DISABLED_SLATE,
    COLOR_PLATFORM_TWITCH, COLOR_SKY_SOFT,
};

use crate::common::{
    platform_subnav_bar, status_indicator_row, NotificationEventSpec, NotificationsCard,
    ReadRulesCard,
};
use crate::overrides::PlatformOverridesPanel;
use crate::template_vars::PlatformRoleDef;

const TWITCH_ROLES: &[PlatformRoleDef] = &[
    PlatformRoleDef {
        key: "broadcaster",
        label: "Broadcaster",
    },
    PlatformRoleDef {
        key: "mod",
        label: "Mod",
    },
    PlatformRoleDef {
        key: "vip",
        label: "VIP",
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

const TWITCH_NOTIFICATIONS: &[NotificationEventSpec] = &[
    NotificationEventSpec {
        key: "sub",
        label: "Subscription",
        fallback_template: "{user} subscribed!",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "resub",
        label: "Resubscription",
        fallback_template: "{user} resubscribed for {months} months! {message}",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "gift_sub",
        label: "Gift Sub",
        fallback_template: "{user} gifted {count} subscriptions!",
        default_enabled: true,
        has_threshold: true,
        threshold_label: "Min:",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "sub_upgrade",
        label: "Sub Upgrade / Pay-It-Forward",
        fallback_template: "{user} upgraded their subscription! {message}",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "watch_streak",
        label: "Watch Streak",
        fallback_template: "{user} is on a {count} stream watch streak! {message}",
        default_enabled: true,
        has_threshold: true,
        threshold_label: "Min:",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "cheer",
        label: "Cheer (Bits)",
        fallback_template: "{user} cheered {amount} bits: {message}",
        default_enabled: true,
        has_threshold: true,
        threshold_label: "Min:",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "bits_badge_tier",
        label: "Bits Badge Tier",
        fallback_template: "{user} unlocked the {amount} bits badge! {message}",
        default_enabled: true,
        has_threshold: true,
        threshold_label: "Min:",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "raid",
        label: "Raid",
        fallback_template: "{user} raided with {count} viewers!",
        default_enabled: true,
        has_threshold: true,
        threshold_label: "Min:",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "outgoing_raid",
        label: "Outgoing Raid",
        fallback_template: "Raiding {user} with {viewers} viewers!",
        default_enabled: true,
        has_threshold: true,
        threshold_label: "Min:",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "redemption",
        label: "Channel Point Redemption",
        fallback_template: "{user} redeemed {reward}: {message}",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: true,
    },
    NotificationEventSpec {
        key: "charity_donation",
        label: "Charity Donation",
        fallback_template: "{user} donated {amount} {currency} to {reward}! {message}",
        default_enabled: true,
        has_threshold: true,
        threshold_label: "Min:",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "announcement",
        label: "Chat Announcement (/announce)",
        fallback_template: "Announcement from {user}: {message}",
        default_enabled: false,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "follow",
        label: "Follow",
        fallback_template: "{user} followed the stream!",
        default_enabled: false,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: true,
    },
];

#[derive(Default)]
struct OAuthMailbox {
    pending_code: Option<(bool, DeviceCodeResponse)>,
    pending_done: Option<(bool, Result<String, String>)>,
    busy_broadcaster: bool,
    busy_bot: bool,
}

struct ActiveDeviceModal {
    is_bot: bool,
    user_code: String,
    verification_uri: String,
    hint: String,
    cancel_tx: tokio::sync::watch::Sender<bool>,
}

/// Twitch platform settings tab view.
pub struct TwitchTabView {
    session: Arc<tc_app::Session>,
    pub enabled: bool,
    pub channel: String,
    pub mod_commands_enabled: bool,
    pub custom_reward_id: String,
    pub tts_enabled: bool,

    // Cached OAuth state (refreshed on init/sync/events rather than every frame)
    oauth_connected: bool,
    oauth_login: String,
    oauth_missing_scopes: Vec<String>,
    bot_oauth_connected: bool,
    bot_oauth_login: String,
    bot_oauth_missing_scopes: Vec<String>,

    // Live connection status
    status_code: String,
    status_detail: String,
    live_override: bool,

    // UI navigation & sub-panels
    active_section: usize,
    confirm_disconnect_broadcaster: bool,
    confirm_disconnect_bot: bool,
    active_modal: Option<ActiveDeviceModal>,
    mailbox: Arc<Mutex<OAuthMailbox>>,

    pub read_rules: ReadRulesCard,
    pub notifications: NotificationsCard,
    pub overrides: PlatformOverridesPanel,
}

impl TwitchTabView {
    /// Creates a new `TwitchTabView` bound to `session`.
    pub fn new(session: Arc<tc_app::Session>) -> Self {
        let cfg = session.config();
        let p = cfg.platforms.get("twitch").cloned().unwrap_or_default();
        let mut view = Self {
            session,
            enabled: p.enabled,
            channel: p.account_name.clone(),
            mod_commands_enabled: p.mod_commands_enabled,
            custom_reward_id: p.custom_reward_id.clone(),
            tts_enabled: cfg.tts.enabled,
            oauth_connected: false,
            oauth_login: String::new(),
            oauth_missing_scopes: Vec::new(),
            bot_oauth_connected: false,
            bot_oauth_login: String::new(),
            bot_oauth_missing_scopes: Vec::new(),
            status_code: "disabled".into(),
            status_detail: "Disabled".into(),
            live_override: false,
            active_section: 0,
            confirm_disconnect_broadcaster: false,
            confirm_disconnect_bot: false,
            active_modal: None,
            mailbox: Arc::new(Mutex::new(OAuthMailbox::default())),
            read_rules: ReadRulesCard::new(
                "twitch",
                &cfg,
                TWITCH_ROLES,
                "Paid Only (Cheers, Subs & Redemptions)",
                false,
            ),
            notifications: NotificationsCard::new("twitch", TWITCH_NOTIFICATIONS, &cfg),
            overrides: PlatformOverridesPanel::new("twitch", "Twitch", &cfg),
        };
        view.refresh_oauth_cache();
        view.recompute_default_status();
        view
    }

    /// Returns whether broadcaster Twitch OAuth is currently connected.
    pub fn oauth_connected(&self) -> bool {
        self.oauth_connected
    }

    /// Returns the active EventSub/IRC transport badge text.
    pub fn transport_badge(&self) -> &'static str {
        if self.oauth_connected {
            "EventSub WebSocket"
        } else {
            "Public IRC"
        }
    }

    /// Returns the current `(status_code, display_detail)` pair.
    pub fn status(&self) -> (&str, &str) {
        (&self.status_code, &self.status_detail)
    }

    /// Synchronizes all fields and OAuth cache from the session configuration.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        self.sync_from_cfg_inner(&cfg);
    }

    fn sync_from_cfg_inner(&mut self, cfg: &Config) {
        if let Some(p) = cfg.platforms.get("twitch") {
            self.enabled = p.enabled;
            self.channel = p.account_name.clone();
            self.mod_commands_enabled = p.mod_commands_enabled;
            self.custom_reward_id = p.custom_reward_id.clone();
        }
        self.tts_enabled = cfg.tts.enabled;
        self.read_rules.sync_from_config(cfg);
        self.notifications.sync_from_config(cfg);
        self.overrides.sync_from_config(cfg);
        self.refresh_oauth_cache();
        if !self.live_override {
            self.recompute_default_status();
        }
    }

    /// Refreshes cached broadcaster and secondary bot OAuth token metadata.
    pub fn refresh_oauth_cache(&mut self) {
        let oauth = self.session.twitch_oauth();
        self.oauth_connected = oauth.has_token();
        if self.oauth_connected {
            let (_, login, _) = oauth.stored_user();
            self.oauth_login = login;
            self.oauth_missing_scopes = oauth.missing_scopes(BOT_WRITE_TWITCH_SCOPES);
            if self.channel.trim().is_empty() && !self.oauth_login.is_empty() {
                self.channel = self.oauth_login.clone();
            }
        } else {
            self.oauth_login.clear();
            self.oauth_missing_scopes.clear();
        }

        let bot_oauth = self.session.twitch_bot_oauth();
        self.bot_oauth_connected = bot_oauth.has_token();
        if self.bot_oauth_connected {
            let (_, bot_login, _) = bot_oauth.stored_user();
            self.bot_oauth_login = bot_login;
            self.bot_oauth_missing_scopes = bot_oauth.missing_scopes(BOT_ACCOUNT_TWITCH_SCOPES);
        } else {
            self.bot_oauth_login.clear();
            self.bot_oauth_missing_scopes.clear();
        }
    }

    /// Handles incoming reactive `UiEvent` messages for Twitch.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::PlatformStatus {
                platform,
                status,
                detail,
            } if platform.eq_ignore_ascii_case("twitch") => {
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
                    _ => {
                        self.live_override = false;
                        self.recompute_default_status();
                    }
                }
            }
            UiEvent::ConfigChanged => {
                self.sync_from_config();
            }
            _ => {}
        }
    }

    fn recompute_default_status(&mut self) {
        if !self.enabled {
            self.status_code = "disabled".into();
            self.status_detail = "Disabled".into();
        } else if self.channel.trim().is_empty() && !self.oauth_connected {
            self.status_code = "needs_config".into();
            self.status_detail = "Needs Channel Name".into();
        } else {
            let ch = if !self.channel.trim().is_empty() {
                self.channel.trim()
            } else {
                self.oauth_login.as_str()
            };
            self.status_code = "waiting".into();
            self.status_detail = format!("Waiting for Stream ({ch})...");
        }
    }

    fn poll_mailbox(&mut self, ctx: &mut UiContext) {
        let (pending_code, pending_done) = {
            let mut mb = self.mailbox.lock();
            (mb.pending_code.take(), mb.pending_done.take())
        };

        if let Some((is_bot, dresp)) = pending_code {
            let (cancel_tx, mut cancel_rx) = tokio::sync::watch::channel(false);
            let verify_url = if dresp.verification_uri.trim().is_empty() {
                "https://www.twitch.tv/activate".to_string()
            } else {
                dresp.verification_uri.clone()
            };
            self.active_modal = Some(ActiveDeviceModal {
                is_bot,
                user_code: dresp.user_code.clone(),
                verification_uri: verify_url,
                hint: "Waiting for authorization in browser...".into(),
                cancel_tx,
            });
            let oauth = if is_bot {
                ctx.session.twitch_bot_oauth()
            } else {
                ctx.session.twitch_oauth()
            };
            let mb = Arc::clone(&self.mailbox);
            let bus = ctx.bus.clone();
            let device_code = dresp.device_code.clone();
            let interval = dresp.interval;
            ctx.spawn(async move {
                let res = tokio::select! {
                    r = oauth.poll_token(&device_code, interval) => {
                        match r {
                            Ok(_) => {
                                let _ = oauth.fetch_authenticated_user().await;
                                let (_, login, _) = oauth.stored_user();
                                Ok(login)
                            }
                            Err(e) => Err(e.to_string()),
                        }
                    }
                    _ = cancel_rx.changed() => Err("cancelled".to_string()),
                };
                {
                    let mut guard = mb.lock();
                    if is_bot {
                        guard.busy_bot = false;
                    } else {
                        guard.busy_broadcaster = false;
                    }
                    guard.pending_done = Some((is_bot, res));
                }
                bus.send(UiEvent::ConfigChanged);
            });
        }

        if let Some((is_bot, res)) = pending_done {
            self.active_modal = None;
            match res {
                Ok(login) => {
                    if !is_bot {
                        ctx.session.refresh_twitch_oauth();
                        if !login.is_empty() && self.channel.trim().is_empty() {
                            self.channel = login.clone();
                            let ch = login;
                            let _ = ctx.session.update_config(|c| {
                                let p = c.platforms.entry("twitch".into()).or_default();
                                p.account_name = ch.clone();
                            });
                        }
                        ctx.toast_success("Twitch OAuth authorized and saved!");
                    } else {
                        ctx.toast_success("Secondary Twitch Bot Account authorized and saved!");
                    }
                    self.refresh_oauth_cache();
                }
                Err(e) if e == "cancelled" => {
                    ctx.set_status("Twitch OAuth cancelled.");
                }
                Err(e) => {
                    ctx.toast_error(format!("Twitch OAuth failed: {e}"));
                }
            }
        }
    }

    fn start_device_flow(&mut self, is_bot: bool, ctx: &mut UiContext) {
        {
            let mut mb = self.mailbox.lock();
            if is_bot {
                if mb.busy_bot {
                    return;
                }
                mb.busy_bot = true;
            } else {
                if mb.busy_broadcaster {
                    return;
                }
                mb.busy_broadcaster = true;
            }
        }
        ctx.set_status("Requesting Twitch Device Code...");
        let oauth = if is_bot {
            ctx.session.twitch_bot_oauth()
        } else {
            ctx.session.twitch_oauth()
        };
        let mb = Arc::clone(&self.mailbox);
        let bus = ctx.bus.clone();
        ctx.spawn(async move {
            match oauth.request_device_code(&[]).await {
                Ok(dresp) => {
                    mb.lock().pending_code = Some((is_bot, dresp));
                }
                Err(e) => {
                    let mut guard = mb.lock();
                    if is_bot {
                        guard.busy_bot = false;
                    } else {
                        guard.busy_broadcaster = false;
                    }
                    guard.pending_done = Some((is_bot, Err(e.to_string())));
                }
            }
            bus.send(UiEvent::ConfigChanged);
        });
    }

    fn disconnect_oauth(&mut self, is_bot: bool, ctx: &mut UiContext) {
        let oauth = if is_bot {
            ctx.session.twitch_bot_oauth()
        } else {
            ctx.session.twitch_oauth()
        };
        let session = Arc::clone(&ctx.session);
        let mb = Arc::clone(&self.mailbox);
        let bus = ctx.bus.clone();
        ctx.spawn(async move {
            let _ = oauth.clear_tokens().await;
            if !is_bot {
                session.refresh_twitch_oauth();
            }
            mb.lock().pending_done = Some((is_bot, Err("cancelled".to_string())));
            bus.send(UiEvent::ConfigChanged);
        });
        if is_bot {
            self.bot_oauth_connected = false;
            self.bot_oauth_login.clear();
            self.bot_oauth_missing_scopes.clear();
            self.confirm_disconnect_bot = false;
            ctx.set_status("Secondary Twitch bot account disconnected.");
        } else {
            self.oauth_connected = false;
            self.oauth_login.clear();
            self.oauth_missing_scopes.clear();
            self.confirm_disconnect_broadcaster = false;
            ctx.set_status("Twitch OAuth disconnected.");
        }
    }

    /// Renders the complete Twitch tab inside `ui`.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        self.poll_mailbox(ctx);

        let sections = if self.tts_enabled {
            &[
                "Connection & Read Rules",
                "Features & Alerts",
                "Voice & Filter Overrides",
            ][..]
        } else {
            &["Connection"][..]
        };
        if self.active_section >= sections.len() {
            self.active_section = 0;
        }

        if sections.len() > 1 {
            platform_subnav_bar(ui, "twitch_subnav", sections, &mut self.active_section);
            ui.add_space(8.0);
        }

        ScrollArea::vertical()
            .id_salt("twitch_tab_scroll")
            .show(ui, |ui| match self.active_section {
                0 => {
                    self.render_connection_card(ui, ctx);
                    if self.tts_enabled {
                        ui.add_space(8.0);
                        self.read_rules.ui(
                            ui,
                            "Control which Twitch messages are spoken aloud",
                            ctx,
                        );
                    }
                }
                1 => {
                    self.render_features_card(ui, ctx);
                    ui.add_space(8.0);
                    self.notifications.ui(
                        ui,
                        "Spoken alert templates and minimum thresholds for Twitch events",
                        Some("Subscriptions, Resubs, Gift Subs, Cheers, and Raids work via public IRC. Follow and Channel Point alerts require Twitch OAuth."),
                        self.oauth_connected,
                        ctx,
                    );
                }
                _ => {
                    self.overrides.ui(ui, ctx);
                }
            });

        self.render_device_modal(ui, ctx);
    }

    fn render_connection_card(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let mut dirty = false;
        let (busy_bcaster, busy_bot) = {
            let mb = self.mailbox.lock();
            (mb.busy_broadcaster, mb.busy_bot)
        };

        let transport_text = self.transport_badge();
        let transport_tone = if self.oauth_connected {
            BadgeTone::Emerald
        } else {
            BadgeTone::Amber
        };

        section_card(
            ui,
            "Twitch Connection",
            "Auto-detects live broadcasts and reads chat & stream events",
            |ui| {
                ui.horizontal(|ui| {
                    ui.spacing_mut().item_spacing.x = 8.0;
                    if tc_ui_kit::toggle_switch(ui, &mut self.enabled).changed() {
                        dirty = true;
                    }
                    ui.label(RichText::new("Enable Twitch Integration").strong());
                    badge_pill(ui, transport_text, transport_tone);
                    if self.oauth_connected {
                        badge_pill(ui, "OAuth Connected", BadgeTone::Emerald);
                    } else {
                        badge_pill(ui, "OAuth Not Connected", BadgeTone::Amber);
                    }
                });

                if !self.oauth_connected {
                    ui.add_space(6.0);
                    form_row(ui, 130.0, "Channel Name:", |ui| {
                        let resp = ui.add(
                            TextEdit::singleline(&mut self.channel)
                                .hint_text("e.g. mrpoundsign")
                                .desired_width(280.0),
                        );
                        if resp.changed() {
                            dirty = true;
                        }
                    });
                }

                ui.add_space(6.0);
                row_card(ui, |ui| {
                    ui.horizontal(|ui| {
                        ui.vertical(|ui| {
                            status_indicator_row(ui, &self.status_code, &self.status_detail);
                            let oauth_line = if self.oauth_connected {
                                if !self.oauth_login.is_empty() {
                                    format!(
                                        "Twitch OAuth: Connected (@{}) — Helix API & EventSub WebSocket active",
                                        self.oauth_login
                                    )
                                } else {
                                    "Twitch OAuth: Connected — Helix API & EventSub WebSocket active"
                                        .to_string()
                                }
                            } else {
                                "Helix API & EventSub inactive (public IRC chat active)".to_string()
                            };
                            ui.label(RichText::new(oauth_line).size(12.0).color(COLOR_DISABLED_SLATE));
                        });

                        ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                            if self.oauth_connected {
                                if ui.button("Disconnect Twitch OAuth").clicked() {
                                    self.confirm_disconnect_broadcaster = true;
                                }
                            } else {
                                let label = if busy_bcaster {
                                    "Requesting Code..."
                                } else {
                                    "Connect with Twitch (OAuth)"
                                };
                                if ui
                                    .add_enabled(
                                        !busy_bcaster,
                                        egui::Button::new(
                                            RichText::new(label)
                                                .strong()
                                                .color(tc_ui_kit::COLOR_OBSIDIAN_SLATE),
                                        )
                                        .fill(COLOR_PLATFORM_TWITCH),
                                    )
                                    .clicked()
                                {
                                    self.start_device_flow(false, ctx);
                                }
                            }
                        });
                    });
                });

                if self.confirm_disconnect_broadcaster {
                    ui.add_space(4.0);
                    subgroup_box(ui, |ui| {
                        ui.horizontal(|ui| {
                            ui.label("Remove stored Twitch OAuth credentials? Public IRC chat will continue to work.");
                            if danger_button(ui, "Confirm Disconnect", false).clicked() {
                                self.disconnect_oauth(false, ctx);
                            }
                            if ui.button("Cancel").clicked() {
                                self.confirm_disconnect_broadcaster = false;
                            }
                        });
                    });
                }

                if self.oauth_connected && !self.oauth_missing_scopes.is_empty() {
                    ui.add_space(4.0);
                    callout_banner(
                        ui,
                        &format!(
                            "Connected Twitch account is missing Bot Action permission(s): {}. Re-authorize to enable all Twitch Bot Actions.",
                            self.oauth_missing_scopes.join(", ")
                        ),
                        BadgeTone::Amber,
                    );
                    if primary_button(ui, "Re-authorize Twitch").clicked() {
                        self.start_device_flow(false, ctx);
                    }
                }

                ui.add_space(6.0);
                subgroup_box(ui, |ui| {
                    ui.horizontal(|ui| {
                        let lbl = if self.bot_oauth_connected {
                            if !self.bot_oauth_login.is_empty() {
                                format!(
                                    "Secondary Bot Account: Connected (@{})",
                                    self.bot_oauth_login
                                )
                            } else {
                                "Secondary Bot Account: Connected".to_string()
                            }
                        } else {
                            "Secondary Bot Account: Not connected (uses broadcaster account if unset)"
                                .to_string()
                        };
                        ui.label(RichText::new(lbl).size(12.5));
                        badge_pill(ui, "Optional", BadgeTone::Slate);
                        ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                            if self.bot_oauth_connected {
                                if ui.button("Disconnect Bot Account").clicked() {
                                    self.confirm_disconnect_bot = true;
                                }
                                if ui.button("Re-authorize Bot Account").clicked() {
                                    self.start_device_flow(true, ctx);
                                }
                            } else if ui
                                .add_enabled(!busy_bot, egui::Button::new("Connect Bot Account"))
                                .clicked()
                            {
                                self.start_device_flow(true, ctx);
                            }
                        });
                    });

                    if self.confirm_disconnect_bot {
                        ui.horizontal(|ui| {
                            ui.label("Remove stored Twitch Bot OAuth credentials?");
                            if danger_button(ui, "Confirm", false).clicked() {
                                self.disconnect_oauth(true, ctx);
                            }
                            if ui.button("Cancel").clicked() {
                                self.confirm_disconnect_bot = false;
                            }
                        });
                    }

                    if self.bot_oauth_connected && !self.bot_oauth_missing_scopes.is_empty() {
                        callout_banner(
                            ui,
                            &format!(
                                "Secondary Bot Account is missing permission(s): {}. Re-authorize to use it for Twitch Bot Actions.",
                                self.bot_oauth_missing_scopes.join(", ")
                            ),
                            BadgeTone::Amber,
                        );
                    }
                });

                if !self.oauth_connected {
                    ui.add_space(4.0);
                    ui.label(
                        RichText::new(
                            "Enter your Twitch channel for zero-config public chat & alerts, or connect OAuth for Helix API & EventSub (Follows, Channel Points, AutoMod).",
                        )
                        .size(11.5)
                        .color(COLOR_DISABLED_SLATE),
                    );
                }
            },
        );

        if dirty {
            let enabled = self.enabled;
            let ch = self.channel.trim().to_string();
            let _ = ctx.session.update_config(|c| {
                let p = c.platforms.entry("twitch".into()).or_default();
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

    fn render_features_card(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let mut dirty = false;
        section_card(
            ui,
            "Platform Features",
            "Twitch channel points and moderator commands",
            |ui| {
                if !self.oauth_connected {
                    callout_banner(
                        ui,
                        "Channel Point redemptions require Twitch OAuth. Connect with Twitch OAuth above to enable this field.",
                        BadgeTone::Amber,
                    );
                    ui.add_space(6.0);
                }

                form_row(ui, 230.0, "Designated TTS Reward (Title or ID):", |ui| {
                    let resp = ui.add_enabled(
                        self.oauth_connected,
                        TextEdit::singleline(&mut self.custom_reward_id)
                            .hint_text(
                                "Leave blank for all redemptions, or enter Reward Title / ID",
                            )
                            .desired_width(ui.available_width().clamp(200.0, 420.0)),
                    );
                    if resp.changed() {
                        dirty = true;
                    }
                });

                ui.add_space(6.0);
                ui.horizontal(|ui| {
                    ui.spacing_mut().item_spacing.x = 8.0;
                    if tc_ui_kit::toggle_switch(ui, &mut self.mod_commands_enabled).changed() {
                        dirty = true;
                    }
                    ui.label("Allow Moderators to control TTS via chat (!tts skip, !tts pause, !tts clear)");
                });
            },
        );

        if dirty {
            let reward = self.custom_reward_id.trim().to_string();
            let mod_cmds = self.mod_commands_enabled;
            let _ = ctx.session.update_config(|c| {
                let p = c.platforms.entry("twitch".into()).or_default();
                p.custom_reward_id = reward.clone();
                p.mod_commands_enabled = mod_cmds;
            });
            ctx.set_status("Settings saved.");
        }
    }

    fn render_device_modal(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let mut cancel = false;
        if let Some(modal) = &mut self.active_modal {
            let title = if modal.is_bot {
                "Authorize Secondary Twitch Bot Account"
            } else {
                "Authorize TownCrier on Twitch"
            };
            egui::Window::new(title)
                .collapsible(false)
                .resizable(false)
                .anchor(egui::Align2::CENTER_CENTER, egui::Vec2::ZERO)
                .show(ui.ctx(), |ui| {
                    ui.label("1. Copy your activation code and open Twitch:");
                    ui.add_space(4.0);
                    ui.label(
                        RichText::new(&modal.user_code)
                            .monospace()
                            .strong()
                            .size(22.0)
                            .color(COLOR_SKY_SOFT),
                    );
                    ui.add_space(6.0);
                    if primary_button(ui, "Copy Code & Open Twitch Activation Page").clicked() {
                        ui.ctx().copy_text(modal.user_code.clone());
                        let _ = open_external_url(&modal.verification_uri);
                        modal.hint =
                            "Code copied! Paste it on twitch.tv/activate and click Authorize."
                                .into();
                    }
                    if ui
                        .button("Copy Activation Link Only (For Incognito / Bot Browser)")
                        .clicked()
                    {
                        ui.ctx().copy_text(modal.verification_uri.clone());
                        modal.hint = format!(
                            "Activation link copied! Enter code {} in your browser.",
                            modal.user_code
                        );
                    }
                    ui.add_space(6.0);
                    ui.label(
                        RichText::new(&modal.hint)
                            .italics()
                            .color(COLOR_DISABLED_SLATE),
                    );
                    ui.add_space(6.0);
                    if ui.button("Cancel").clicked() {
                        cancel = true;
                    }
                });
        }
        if cancel {
            if let Some(modal) = self.active_modal.take() {
                let _ = modal.cancel_tx.send(true);
            }
            ctx.toast_info("Twitch OAuth cancelled.");
        }
    }
}

//! TikTok Live platform tab view: connection, TikFinity outbound chat bridge,
//! fan club level gating, read rules, notifications, and overrides.
//!
//! Ported from Go `internal/ui/tiktok_tab.go`.

use std::sync::Arc;

use egui::{RichText, ScrollArea, TextEdit, Ui};
use parking_lot::Mutex;
use tc_config::{DEFAULT_STREAMER_BOT_HOST, DEFAULT_STREAMER_BOT_PORT};
use tc_ui_kit::{
    badge_pill, form_row, section_card, toggle_switch, BadgeTone, UiContext, UiEvent,
    COLOR_DISABLED_SLATE,
};

use crate::common::{
    platform_subnav_bar, status_indicator_row, NotificationEventSpec, NotificationsCard,
    ReadRulesCard,
};
use crate::overrides::PlatformOverridesPanel;
use crate::template_vars::PlatformRoleDef;

const TIKTOK_ROLES: &[PlatformRoleDef] = &[
    PlatformRoleDef {
        key: "broadcaster",
        label: "Host / Broadcaster",
    },
    PlatformRoleDef {
        key: "mod",
        label: "Moderator",
    },
    PlatformRoleDef {
        key: "vip",
        label: "Top Gifter / VIP",
    },
    PlatformRoleDef {
        key: "subscriber",
        label: "Super Fan / Subscriber",
    },
    PlatformRoleDef {
        key: "fan_club",
        label: "Fan Club",
    },
];

const TIKTOK_NOTIFICATIONS: &[NotificationEventSpec] = &[
    NotificationEventSpec {
        key: "gift",
        label: "TikTok Gifts (2s Combo Debounced)",
        fallback_template: "{user} sent {count} {gift}!",
        default_enabled: true,
        has_threshold: true,
        threshold_label: "Min Diamonds:",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "follow",
        label: "New Followers",
        fallback_template: "{user} followed on TikTok!",
        default_enabled: false,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "sub",
        label: "New Super Fan (Sub)",
        fallback_template: "{user} became a Super Fan!",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "resub",
        label: "Super Fan Renewal",
        fallback_template: "{user} has been a Super Fan for {months} months!",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "gift_sub",
        label: "Gifted Super Fans",
        fallback_template: "{user} gifted {count} Super Fan memberships!",
        default_enabled: true,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
    NotificationEventSpec {
        key: "share",
        label: "Stream Shares",
        fallback_template: "{user} shared the stream!",
        default_enabled: false,
        has_threshold: false,
        threshold_label: "",
        requires_oauth: false,
    },
];

#[derive(Default)]
struct TikFinityTestMailbox {
    sending: bool,
    pending_status: Option<Result<String, String>>,
}

/// TikTok Live platform settings tab view.
pub struct TikTokTabView {
    session: Arc<tc_app::Session>,
    pub enabled: bool,
    pub username: String,
    pub tikfinity_outbound_enabled: bool,
    pub tikfinity_test_message: String,
    pub tts_enabled: bool,

    status_code: String,
    status_detail: String,
    live_override: bool,
    active_section: usize,
    mailbox: Arc<Mutex<TikFinityTestMailbox>>,

    pub read_rules: ReadRulesCard,
    pub notifications: NotificationsCard,
    pub overrides: PlatformOverridesPanel,
}

impl TikTokTabView {
    /// Creates a new `TikTokTabView` bound to `session`.
    pub fn new(session: Arc<tc_app::Session>) -> Self {
        let cfg = session.config();
        let p = cfg.platforms.get("tiktok").cloned().unwrap_or_default();
        let mut view = Self {
            session,
            enabled: p.enabled,
            username: p.account_name.clone(),
            tikfinity_outbound_enabled: p.tikfinity_outbound_enabled,
            tikfinity_test_message: "Hello from TownCrier!".to_string(),
            tts_enabled: cfg.tts.enabled,
            status_code: "disabled".into(),
            status_detail: "Disabled".into(),
            live_override: false,
            active_section: 0,
            mailbox: Arc::new(Mutex::new(TikFinityTestMailbox::default())),
            read_rules: ReadRulesCard::new(
                "tiktok",
                &cfg,
                TIKTOK_ROLES,
                "Paid Only (Only read TikTok Gifts)",
                true,
            ),
            notifications: NotificationsCard::new("tiktok", TIKTOK_NOTIFICATIONS, &cfg),
            overrides: PlatformOverridesPanel::new("tiktok", "TikTok", &cfg),
        };
        view.recompute_default_status();
        view
    }

    /// Returns the current `(status_code, display_detail)` pair.
    pub fn status(&self) -> (&str, &str) {
        (&self.status_code, &self.status_detail)
    }

    /// Enables Streamer.bot WebSocket listener for TikFinity outbound chat.
    pub fn enable_streamerbot_listener(&mut self, ctx: &mut UiContext) {
        let _ = ctx.session.update_config(|c| {
            c.bot.streamerbot.dedicated_listener = true;
            c.bot.streamerbot.server_enabled = true;
        });
        ctx.set_status("Streamer.bot WebSocket enabled for TikFinity.");
    }

    /// Synchronizes all fields from the session configuration.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        if let Some(p) = cfg.platforms.get("tiktok") {
            self.enabled = p.enabled;
            self.username = p.account_name.clone();
            self.tikfinity_outbound_enabled = p.tikfinity_outbound_enabled;
        }
        self.tts_enabled = cfg.tts.enabled;
        self.read_rules.sync_from_config(&cfg);
        self.notifications.sync_from_config(&cfg);
        self.overrides.sync_from_config(&cfg);
        if !self.live_override {
            self.recompute_default_status();
        }
    }

    /// Handles incoming reactive `UiEvent` messages for TikTok.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::PlatformStatus {
                platform,
                status,
                detail,
            } if platform.eq_ignore_ascii_case("tiktok") => {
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
        if !self.enabled {
            self.status_code = "disabled".into();
            self.status_detail = "Disabled".into();
        } else if self.username.trim().is_empty() {
            self.status_code = "needs_config".into();
            self.status_detail = "Needs Username or Live URL".into();
        } else {
            self.status_code = "waiting".into();
            self.status_detail = format!("Waiting for Stream ({})...", self.username.trim());
        }
    }

    fn poll_mailbox(&mut self, ctx: &mut UiContext) {
        let res = self.mailbox.lock().pending_status.take();
        if let Some(res) = res {
            match res {
                Ok(msg) => ctx.toast_success(msg),
                Err(e) => ctx.toast_error(format!("TikFinity send failed: {e}")),
            }
        }
    }

    fn send_test_message(&mut self, ctx: &mut UiContext) {
        let msg = self.tikfinity_test_message.trim().to_string();
        if msg.is_empty() {
            ctx.set_status("Enter a test message first.");
            return;
        }
        {
            let mut mb = self.mailbox.lock();
            if mb.sending {
                return;
            }
            mb.sending = true;
        }
        let session = Arc::clone(&ctx.session);
        let mb = Arc::clone(&self.mailbox);
        let bus = ctx.bus.clone();
        ctx.spawn(async move {
            let res = session
                .send_platform_chat("tiktok", "", &msg, "", false, "")
                .await;
            {
                let mut guard = mb.lock();
                guard.sending = false;
                guard.pending_status = Some(match res {
                    Ok(()) => Ok("Sent test message to TikFinity.".to_string()),
                    Err(e) => Err(e),
                });
            }
            bus.send(UiEvent::ConfigChanged);
        });
    }

    /// Renders the complete TikTok Live tab inside `ui`.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        self.poll_mailbox(ctx);

        let sections = if self.tts_enabled {
            &[
                "Connection",
                "Outbound Chat",
                "Read Rules",
                "Notifications",
                "Overrides",
            ][..]
        } else {
            &["Connection", "Outbound Chat"][..]
        };
        if self.active_section >= sections.len() {
            self.active_section = 0;
        }

        if sections.len() > 1 {
            platform_subnav_bar(ui, "tiktok_subnav", sections, &mut self.active_section);
            ui.add_space(8.0);
        }

        ScrollArea::vertical()
            .id_salt("tiktok_tab_scroll")
            .show(ui, |ui| match self.active_section {
                0 => self.render_connection_card(ui, ctx),
                1 => self.render_outbound_card(ui, ctx),
                2 => {
                    self.read_rules
                        .ui(ui, "Control which TikTok messages are spoken aloud", ctx);
                }
                3 => {
                    self.notifications.ui(
                        ui,
                        "Spoken alert templates for TikTok Gifts, Super Fans, Follows & Shares",
                        None,
                        true,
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

        section_card(
            ui,
            "TikTok Live Connection",
            "Auto-detects live WebCast streams and reads chat, gifts & follows",
            |ui| {
                ui.horizontal(|ui| {
                    if toggle_switch(ui, &mut self.enabled).changed() {
                        dirty = true;
                    }
                    ui.label(RichText::new("Enable TikTok Live Integration").strong());
                    badge_pill(ui, "Zero-Config WebCast", BadgeTone::Sky);
                });

                ui.add_space(6.0);
                form_row(ui, 190.0, "TikTok Username or Live URL:", |ui| {
                    let resp = ui.add(
                        TextEdit::singleline(&mut self.username)
                            .hint_text("e.g. username or https://www.tiktok.com/@username/live")
                            .desired_width(ui.available_width().clamp(220.0, 440.0)),
                    );
                    if resp.changed() {
                        dirty = true;
                    }
                });

                ui.add_space(6.0);
                status_indicator_row(ui, &self.status_code, &self.status_detail);

                ui.add_space(4.0);
                ui.label(
                    RichText::new(
                        "Zero-Config Mode: Enter a TikTok username or live URL (no @ required). Public WebCast chat, gifts (with 2-second combo streak debouncing), and follows work automatically with no OAuth or API key needed.",
                    )
                    .size(11.5)
                    .color(COLOR_DISABLED_SLATE),
                );
            },
        );

        if dirty {
            let enabled = self.enabled;
            let user = self.username.trim().to_string();
            let _ = ctx.session.update_config(|c| {
                let p = c.platforms.entry("tiktok".into()).or_default();
                p.enabled = enabled;
                if enabled {
                    p.ever_enabled = true;
                }
                p.account_name = user.clone();
            });
            if !self.live_override {
                self.recompute_default_status();
            }
            ctx.set_status("Settings saved.");
        }
    }

    fn render_outbound_card(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let mut dirty = false;
        let (tf_enabled, sb_active, clients, ded_addr) = ctx.session.tikfinity_bridge_status();
        let addr_display = if ded_addr.is_empty() {
            format!("ws://{DEFAULT_STREAMER_BOT_HOST}:{DEFAULT_STREAMER_BOT_PORT}/")
        } else {
            ded_addr
        };
        let sending = self.mailbox.lock().sending;

        section_card(
            ui,
            "Outbound Chat (TikFinity Bridge)",
            "Sends Bot SendChat messages to TikTok LIVE via TikFinity's Streamer.bot connection",
            |ui| {
                ui.horizontal(|ui| {
                    if toggle_switch(ui, &mut self.tikfinity_outbound_enabled).changed() {
                        dirty = true;
                    }
                    ui.label("Enable Outbound TikTok Chat via TikFinity (Streamer.bot WS)");
                });

                ui.add_space(6.0);
                let (dot_code, status_text) = if !tf_enabled {
                    ("disabled", "Disabled".to_string())
                } else if !sb_active {
                    ("waiting", "Streamer.bot WS server is off".to_string())
                } else if clients == 0 {
                    (
                        "waiting",
                        format!("Waiting for TikFinity on {addr_display}"),
                    )
                } else {
                    (
                        "connected",
                        format!("Ready ({clients} SB WS client(s) connected)"),
                    )
                };

                ui.horizontal(|ui| {
                    status_indicator_row(ui, dot_code, &status_text);
                    if tf_enabled && !sb_active && ui.button("Start SB WebSocket").clicked() {
                        self.enable_streamerbot_listener(ctx);
                    }
                });

                ui.add_space(6.0);
                let can_send = tf_enabled && sb_active && !sending;
                form_row(ui, 110.0, "Test Message:", |ui| {
                    ui.add(
                        TextEdit::singleline(&mut self.tikfinity_test_message)
                            .hint_text("Test message to send to TikTok chat via TikFinity...")
                            .desired_width(ui.available_width().clamp(180.0, 340.0)),
                    );
                    if ui
                        .add_enabled(can_send, egui::Button::new("Send Test"))
                        .clicked()
                    {
                        self.send_test_message(ctx);
                    }
                });

                ui.add_space(4.0);
                ui.label(
                    RichText::new(format!(
                        "Setup: Start TownCrier's Streamer.bot WebSocket ({addr_display}), connect TikFinity under Setup → Streamer.bot Connection, and enable 'Allow Streamer.bot to push messages to TikFinity' in TikFinity Chatbot settings."
                    ))
                    .size(11.5)
                    .color(COLOR_DISABLED_SLATE),
                );
            },
        );

        if dirty {
            let tf_on = self.tikfinity_outbound_enabled;
            let _ = ctx.session.update_config(|c| {
                let p = c.platforms.entry("tiktok".into()).or_default();
                p.tikfinity_outbound_enabled = tf_on;
            });
            ctx.set_status("Settings saved.");
        }
    }
}

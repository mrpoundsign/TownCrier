//! Bottom Send Chat composer bar with platform selector and reply-to support.
//!
//! Ported from Go `internal/ui/logs_chat_input.go`.

use std::sync::Arc;

use egui::{ComboBox, CornerRadius, Frame, Margin, RichText, Stroke, TextEdit, Ui};
use tc_app::Session;
use tc_config::Config;
use tc_ui_kit::{
    badge_pill_small, platform_color, primary_button, BadgeTone, COLOR_CARD_HEADER_SEP,
    COLOR_FOOTER_SURFACE, COLOR_PLACEHOLDER_GRAY, COLOR_SKY_SOFT, COLOR_SLATE_MUTED,
};

/// Target platform for outbound chat messages.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Hash)]
pub enum ChatTarget {
    #[default]
    All,
    Twitch,
    YouTube,
    Kick,
    TikTok,
}

impl ChatTarget {
    pub const ALL: &'static [Self] = &[
        Self::All,
        Self::Twitch,
        Self::YouTube,
        Self::Kick,
        Self::TikTok,
    ];

    pub fn key(self) -> &'static str {
        match self {
            Self::All => "all",
            Self::Twitch => "twitch",
            Self::YouTube => "youtube",
            Self::Kick => "kick",
            Self::TikTok => "tiktok",
        }
    }

    pub fn label(self) -> &'static str {
        match self {
            Self::All => "All",
            Self::Twitch => "Twitch",
            Self::YouTube => "YouTube",
            Self::Kick => "Kick",
            Self::TikTok => "TikTok",
        }
    }

    pub fn from_key(key: &str) -> Self {
        match key.trim().to_ascii_lowercase().as_str() {
            "twitch" => Self::Twitch,
            "youtube" | "yt" => Self::YouTube,
            "kick" => Self::Kick,
            "tiktok" => Self::TikTok,
            _ => Self::All,
        }
    }
}

/// Active reply-to metadata displayed above the composer input.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ReplyContext {
    pub message_id: String,
    pub platform: String,
    pub user_name: String,
    pub preview: String,
}

/// Result produced when the user submits a message in [`ChatComposerState`].
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ComposerSubmitRequest {
    pub target: ChatTarget,
    pub text: String,
    pub reply_to_msg_id: String,
    pub as_announcement: bool,
}

/// Stateful bottom Send Chat composer.
#[derive(Debug, Clone, Default)]
pub struct ChatComposerState {
    pub draft: String,
    pub target: ChatTarget,
    pub reply_to: Option<ReplyContext>,
    pub as_announcement: bool,
    pub sending: bool,
    pub visible: bool,
    pub last_error: Option<String>,
    pub history: Vec<String>,
}

impl ChatComposerState {
    pub fn new() -> Self {
        Self {
            visible: true,
            ..Self::default()
        }
    }

    pub fn set_reply_to(
        &mut self,
        msg_id: String,
        platform: String,
        user_name: String,
        text: &str,
    ) {
        let preview: String = text.trim().chars().take(80).collect();
        self.target = ChatTarget::from_key(&platform);
        self.reply_to = Some(ReplyContext {
            message_id: msg_id,
            platform,
            user_name,
            preview,
        });
        self.visible = true;
    }

    pub fn clear_reply(&mut self) {
        self.reply_to = None;
    }

    /// Consumes the current draft into a [`ComposerSubmitRequest`] if non-empty.
    pub fn take_submit(&mut self) -> Option<ComposerSubmitRequest> {
        let text = self.draft.trim().to_string();
        if text.is_empty() || self.sending {
            return None;
        }
        let reply_id = self
            .reply_to
            .as_ref()
            .map(|r| r.message_id.clone())
            .unwrap_or_default();
        self.history.push(text.clone());
        if self.history.len() > 50 {
            self.history.remove(0);
        }
        self.draft.clear();
        self.reply_to = None;
        self.last_error = None;
        Some(ComposerSubmitRequest {
            target: self.target,
            text,
            reply_to_msg_id: reply_id,
            as_announcement: self.as_announcement,
        })
    }

    /// Returns enabled outbound target keys from config.
    pub fn enabled_platforms(cfg: &Config) -> Vec<ChatTarget> {
        let mut out = Vec::new();
        for (key, target) in [
            ("twitch", ChatTarget::Twitch),
            ("youtube", ChatTarget::YouTube),
            ("kick", ChatTarget::Kick),
            ("tiktok", ChatTarget::TikTok),
        ] {
            if let Some(p) = cfg.platforms.get(key) {
                let enabled = if key == "tiktok" {
                    p.enabled || p.tikfinity_outbound_enabled
                } else {
                    p.enabled
                };
                if enabled {
                    out.push(target);
                }
            }
        }
        out
    }

    /// Dispatches a [`ComposerSubmitRequest`] asynchronously against `session`.
    pub fn dispatch_to_session(
        session: Arc<Session>,
        rt: &tokio::runtime::Handle,
        req: ComposerSubmitRequest,
        on_done: impl FnOnce(Result<Vec<String>, String>) + Send + 'static,
    ) {
        rt.spawn(async move {
            let targets: Vec<String> = if req.target == ChatTarget::All {
                let connected = session.connected_outbound_chat_platforms();
                if connected.is_empty() {
                    let cfg = session.config();
                    Self::enabled_platforms(&cfg)
                        .into_iter()
                        .map(|t| t.key().to_string())
                        .collect()
                } else {
                    connected
                }
            } else {
                vec![req.target.key().to_string()]
            };

            if targets.is_empty() {
                on_done(Err(
                    "No outbound chat platforms are enabled. Enable a platform first.".to_string(),
                ));
                return;
            }

            let mut sent = Vec::new();
            let mut errs = Vec::new();
            for plat in targets {
                match session
                    .send_platform_chat(
                        &plat,
                        "",
                        &req.text,
                        &req.reply_to_msg_id,
                        req.as_announcement,
                        "",
                    )
                    .await
                {
                    Ok(()) => sent.push(plat),
                    Err(e) => errs.push(format!("{plat}: {e}")),
                }
            }

            if !sent.is_empty() {
                on_done(Ok(sent));
            } else {
                on_done(Err(errs.join("; ")));
            }
        });
    }

    /// Renders the bottom composer bar. Returns `Some(ComposerSubmitRequest)` when sent.
    pub fn ui(&mut self, ui: &mut Ui, id_salt: &str) -> Option<ComposerSubmitRequest> {
        if !self.visible {
            return None;
        }
        let mut submitted = None;

        Frame::NONE
            .fill(COLOR_FOOTER_SURFACE)
            .stroke(Stroke::new(1.0, COLOR_CARD_HEADER_SEP))
            .corner_radius(CornerRadius::same(6))
            .inner_margin(Margin::symmetric(10, 7))
            .show(ui, |ui| {
                ui.set_min_width(ui.available_width());

                if let Some(err) = self.last_error.clone() {
                    ui.horizontal(|ui| {
                        badge_pill_small(ui, "SEND ERROR", BadgeTone::Rose);
                        ui.label(RichText::new(err).size(11.5).color(COLOR_SLATE_MUTED));
                        if ui.small_button("Dismiss").clicked() {
                            self.last_error = None;
                        }
                    });
                    ui.add_space(3.0);
                }

                if let Some(reply) = self.reply_to.clone() {
                    ui.horizontal(|ui| {
                        badge_pill_small(ui, "REPLY", BadgeTone::Sky);
                        ui.label(
                            RichText::new(format!("@{} — {}", reply.user_name, reply.preview))
                                .size(11.5)
                                .color(COLOR_SKY_SOFT),
                        );
                        if ui.small_button("Cancel").clicked() {
                            self.reply_to = None;
                        }
                    });
                    ui.add_space(3.0);
                }

                ui.horizontal(|ui| {
                    ComboBox::from_id_salt((id_salt, "chat_target"))
                        .selected_text(RichText::new(self.target.label()).strong().color(
                            if self.target == ChatTarget::All {
                                COLOR_SKY_SOFT
                            } else {
                                platform_color(self.target.key())
                            },
                        ))
                        .width(96.0)
                        .show_ui(ui, |ui| {
                            for &t in ChatTarget::ALL {
                                ui.selectable_value(&mut self.target, t, t.label());
                            }
                        });

                    let input_width = (ui.available_width() - 102.0).max(120.0);
                    let resp = ui.add_enabled(
                        !self.sending,
                        TextEdit::singleline(&mut self.draft)
                            .hint_text(
                                RichText::new("Send a chat message...")
                                    .color(COLOR_PLACEHOLDER_GRAY),
                            )
                            .desired_width(input_width),
                    );
                    let enter_pressed =
                        resp.lost_focus() && ui.input(|i| i.key_pressed(egui::Key::Enter));

                    let btn_resp = if self.sending {
                        ui.add_enabled(false, egui::Button::new("Sending..."))
                    } else {
                        primary_button(ui, "Send")
                    };

                    if (btn_resp.clicked() || enter_pressed) && !self.draft.trim().is_empty() {
                        submitted = self.take_submit();
                    }
                });
            });

        submitted
    }
}

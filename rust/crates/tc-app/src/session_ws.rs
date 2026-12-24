//! WebSocket / HTTP REST control server integration, OBS overlay providers,
//! plugin overlay widget style persistence, Unified Overlay visibility control,
//! and overlay URL builders.
//!
//! Ported from Go `internal/app/session_ws.go`.

use std::collections::{BTreeMap, HashMap};
use std::sync::atomic::Ordering;
use std::sync::{Arc, Weak};
use std::time::Duration;

use async_trait::async_trait;
use reqwest::Url;
use tc_config::{
    normalize_chat_overlay_fade_seconds, normalize_chat_overlay_scroll_direction,
    normalize_chat_overlay_summary_position, normalize_tts_output_mode,
    normalize_unified_overlay_size, Config, LiveLogPreset, PluginOverlayStyle,
    DEFAULT_IDLE_TIMEOUT_SECONDS, DEFAULT_WEBSOCKET_HOST, DEFAULT_WEBSOCKET_PORT,
    SCROLL_DIRECTION_UP, SECRET_WEBSOCKET_AUTH_TOKEN, SUMMARY_POSITION_BOTTOM,
};
use tc_eventlog::{
    entry_matches_filter, filter_from_preset, Entry, LiveUpdate, LiveUpdateKind, OutcomeFilterMode,
    QueryFilter,
};
use tc_pluginhost::RunState;
use tc_proto::control::v1::{PanicAction, QueueAction, StateSnapshot};
use tc_proto::plugin::v1::{setting_value, SettingFieldType, SettingValue};
use tc_ws::{
    join_host_port, list_lan_interfaces, marshal_unified_layout, mode_to_proto, normalize_host,
    parse_chat_tts_overlay_style, parse_unified_layout, plugin_overlay_style_storage_key,
    plugin_widget_layout_key, reachable_overlay_hosts, resolve_overlay_host, ActionProvider,
    AvatarProvider, ChatOverlaySnapshot, Controller, ExternalActionCatalog, NetworkInterface,
    OverlayHostOption, OverlayProvider, OverlayStreamEvent, OverlayStyleConfig,
    OverlayStyleProvider, PluginOverlayProvider, PluginOverlaySelectOption, PluginOverlayWidget,
    PluginOverlayWidgetField, PluginOverlayWidgetProvider, Server as WsServer, SpeakRequest,
    SubtitleOverlaySnapshot, SubtitlesOverlayProvider, SubtitlesStyleProvider,
    UnifiedLayoutProvider,
};

use crate::session::{
    run_sync, EphemeralOverlaySubFn, OverlayLayoutChangedFn, Session, SessionInner, VolumeChangedFn,
};

pub(crate) struct SessionWsController {
    weak: Weak<SessionInner>,
}

impl SessionWsController {
    pub fn new(weak: Weak<SessionInner>) -> Self {
        Self { weak }
    }

    fn session(&self) -> Option<Session> {
        Session::from_weak(&self.weak)
    }
}

impl Controller for SessionWsController {
    fn snapshot_state(&self) -> StateSnapshot {
        self.session()
            .map(|s| s.snapshot_state())
            .unwrap_or_default()
    }

    fn set_control_tts_mode(
        &self,
        mode: &str,
        idle_timeout_sec: Option<i32>,
    ) -> Result<(), String> {
        let s = self.session().ok_or_else(|| "session closed".to_string())?;
        s.set_control_tts_mode(mode, idle_timeout_sec)
    }

    fn cycle_control_tts_mode(&self) -> String {
        self.session()
            .map(|s| s.cycle_control_tts_mode().to_string())
            .unwrap_or_default()
    }

    fn speak_custom(&self, req: SpeakRequest) -> Result<(), String> {
        let s = self.session().ok_or_else(|| "session closed".to_string())?;
        s.speak_custom(req)
    }

    fn execute_panic_action(&self, action: PanicAction) -> Result<(), String> {
        let s = self.session().ok_or_else(|| "session closed".to_string())?;
        s.execute_panic_action(action)
    }

    fn execute_queue_action(&self, action: QueueAction) -> Result<(), String> {
        let s = self.session().ok_or_else(|| "session closed".to_string())?;
        s.execute_queue_action(action)
    }

    fn adjust_volume(&self, volume: Option<f32>, delta: Option<f32>) -> Result<(), String> {
        let s = self.session().ok_or_else(|| "session closed".to_string())?;
        s.adjust_volume(volume, delta)
    }

    fn as_action_provider(&self) -> Option<&dyn ActionProvider> {
        Some(self)
    }
    fn as_overlay_provider(&self) -> Option<&dyn OverlayProvider> {
        Some(self)
    }
    fn as_overlay_style_provider(&self) -> Option<&dyn OverlayStyleProvider> {
        Some(self)
    }
    fn as_unified_layout_provider(&self) -> Option<&dyn UnifiedLayoutProvider> {
        Some(self)
    }
    fn as_avatar_provider(&self) -> Option<&dyn AvatarProvider> {
        Some(self)
    }
    fn as_subtitles_overlay_provider(&self) -> Option<&dyn SubtitlesOverlayProvider> {
        Some(self)
    }
    fn as_subtitles_style_provider(&self) -> Option<&dyn SubtitlesStyleProvider> {
        Some(self)
    }
    fn as_plugin_overlay_provider(&self) -> Option<&dyn PluginOverlayProvider> {
        Some(self)
    }
    fn as_plugin_overlay_widget_provider(&self) -> Option<&dyn PluginOverlayWidgetProvider> {
        Some(self)
    }
}

impl ActionProvider for SessionWsController {
    fn list_external_actions(&self) -> ExternalActionCatalog {
        self.session()
            .map(|s| s.list_external_actions())
            .unwrap_or_default()
    }

    fn run_external_bot_action(
        &self,
        action_id_or_name: &str,
        args: BTreeMap<String, String>,
        run_immediately: bool,
    ) -> Result<(), String> {
        let s = self.session().ok_or_else(|| "session closed".to_string())?;
        s.run_external_bot_action(
            action_id_or_name,
            args.into_iter().collect(),
            run_immediately,
        )
    }

    fn run_external_plugin_action(
        &self,
        plugin_uuid: &str,
        action_id: &str,
        args: BTreeMap<String, String>,
    ) -> Result<(), String> {
        let s = self.session().ok_or_else(|| "session closed".to_string())?;
        s.run_external_plugin_action(plugin_uuid, action_id, args.into_iter().collect())
    }
}

impl OverlayProvider for SessionWsController {
    fn query_overlay_chat(
        &self,
        preset_id: &str,
        limit: usize,
    ) -> Result<ChatOverlaySnapshot, String> {
        let s = self.session().ok_or_else(|| "session closed".to_string())?;
        s.query_overlay_chat(preset_id, limit)
    }

    fn subscribe_overlay_chat(
        &self,
        preset_id: &str,
        callback: Arc<dyn Fn(OverlayStreamEvent) + Send + Sync>,
    ) -> Box<dyn FnOnce() + Send> {
        match self.session() {
            Some(s) => s.subscribe_overlay_chat(preset_id, callback),
            None => Box::new(|| {}),
        }
    }
}

impl OverlayStyleProvider for SessionWsController {
    fn get_overlay_style(&self) -> OverlayStyleConfig {
        self.session()
            .map(|s| s.get_overlay_style())
            .unwrap_or_default()
    }

    fn save_overlay_style(&self, custom_css: &str, style_json: &str) -> Result<(), String> {
        let s = self.session().ok_or_else(|| "session closed".to_string())?;
        s.save_overlay_style(custom_css, style_json)
    }
}

impl UnifiedLayoutProvider for SessionWsController {
    fn save_unified_layout(
        &self,
        width: i32,
        height: i32,
        layout_json: &str,
    ) -> Result<(), String> {
        let s = self.session().ok_or_else(|| "session closed".to_string())?;
        s.save_unified_layout(width, height, layout_json)
    }
}

impl AvatarProvider for SessionWsController {
    fn resolve_user_avatar_url(&self, platform: &str, channel: &str, username: &str) -> String {
        let Some(s) = self.session() else {
            return String::new();
        };
        let plat = platform.to_string();
        let ch = channel.to_string();
        let user = username.to_string();
        let handle = s.inner.rt_handle.clone();
        run_sync(handle.as_ref(), async move {
            s.resolve_user_avatar_url(&plat, &ch, &user).await
        })
    }
}

impl SubtitlesOverlayProvider for SessionWsController {
    fn snapshot_overlay_subtitles(&self) -> SubtitleOverlaySnapshot {
        self.session()
            .map(|s| s.snapshot_overlay_subtitles())
            .unwrap_or_default()
    }
}

impl SubtitlesStyleProvider for SessionWsController {
    fn get_subtitles_overlay_style(&self) -> (String, String) {
        self.session()
            .map(|s| s.get_subtitles_overlay_style())
            .unwrap_or_default()
    }

    fn save_subtitles_overlay_style(
        &self,
        custom_css: &str,
        style_json: &str,
    ) -> Result<(), String> {
        let s = self.session().ok_or_else(|| "session closed".to_string())?;
        s.save_subtitles_overlay_style(custom_css, style_json)
    }
}

#[async_trait]
impl PluginOverlayProvider for SessionWsController {
    async fn get_plugin_overlay_asset(
        &self,
        plugin_uuid: &str,
        asset_path: &str,
    ) -> Result<Option<(String, Vec<u8>)>, String> {
        let Some(s) = self.session() else {
            return Err("session closed".to_string());
        };
        let (content_type, data, found) = s.get_plugin_overlay_asset(plugin_uuid, asset_path)?;
        Ok(found.then_some((content_type, data)))
    }
}

impl PluginOverlayWidgetProvider for SessionWsController {
    fn list_plugin_overlay_widgets(&self) -> Vec<PluginOverlayWidget> {
        self.session()
            .map(|s| s.list_plugin_overlay_widgets())
            .unwrap_or_default()
    }

    fn get_plugin_overlay_style(&self, plugin_uuid: &str, widget_id: &str) -> PluginOverlayStyle {
        self.session()
            .map(|s| s.get_plugin_overlay_style(plugin_uuid, widget_id))
            .unwrap_or_default()
    }

    fn save_plugin_overlay_style(
        &self,
        plugin_uuid: &str,
        widget_id: &str,
        style: PluginOverlayStyle,
    ) -> Result<(), String> {
        let s = self.session().ok_or_else(|| "session closed".to_string())?;
        s.save_plugin_overlay_style(plugin_uuid, widget_id, style)
    }
}

impl Session {
    pub fn ws_server(&self) -> Option<WsServer> {
        self.inner.ws_server.read().clone()
    }

    pub fn set_on_volume_changed(&self, f: Option<VolumeChangedFn>) {
        self.inner.state.write().on_volume_changed = f;
    }

    pub fn set_on_overlay_layout_changed(&self, f: Option<OverlayLayoutChangedFn>) {
        self.inner.state.write().on_overlay_layout_changed = f;
    }

    pub fn websocket_auth_token(&self) -> String {
        if let Ok(val) = self.inner.secrets.get(SECRET_WEBSOCKET_AUTH_TOKEN) {
            if !val.trim().is_empty() {
                return val.trim().to_string();
            }
        }
        self.config_snapshot()
            .websocket
            .auth_token
            .trim()
            .to_string()
    }

    pub fn set_websocket_auth_token(&self, token: &str) -> Result<(), String> {
        let trimmed = token.trim();
        if trimmed.is_empty() {
            let _ = self.inner.secrets.delete(SECRET_WEBSOCKET_AUTH_TOKEN);
        } else {
            self.inner
                .secrets
                .set(SECRET_WEBSOCKET_AUTH_TOKEN, trimmed)
                .map_err(|e| e.to_string())?;
        }
        if !self
            .config_snapshot()
            .websocket
            .auth_token
            .trim()
            .is_empty()
        {
            let _ = self.update_config(|c| c.websocket.auth_token.clear());
        }
        if let Some(srv) = self.ws_server() {
            srv.set_auth_token(trimmed);
            if srv.is_running() {
                srv.broadcast_overlay_reload();
            }
        }
        Ok(())
    }

    pub(crate) fn migrate_legacy_websocket_auth_token(&self) {
        let legacy = self
            .config_snapshot()
            .websocket
            .auth_token
            .trim()
            .to_string();
        if legacy.is_empty() {
            return;
        }
        let existing = self
            .inner
            .secrets
            .get(SECRET_WEBSOCKET_AUTH_TOKEN)
            .unwrap_or_default();
        if existing.trim().is_empty()
            && self
                .inner
                .secrets
                .set(SECRET_WEBSOCKET_AUTH_TOKEN, &legacy)
                .is_err()
        {
            return;
        }
        let _ = self.update_config(|c| c.websocket.auth_token.clear());
    }

    pub(crate) fn sync_ws_server(&self, cfg: &Config) {
        let Some(srv) = self.ws_server() else {
            return;
        };
        let (control_on, tts_overlay_on, chat_overlay_on, mut any_on) =
            cfg.effective_websocket_features();
        if cfg.bot.streamerbot.server_enabled {
            any_on = true;
        }
        if self
            .plugin_manager()
            .is_some_and(|pm| pm.has_running_overlay_widgets())
        {
            any_on = true;
        }
        let auth_token = self.websocket_auth_token();
        srv.set_features(control_on, tts_overlay_on, chat_overlay_on);
        srv.set_overlay_mode(&cfg.websocket.overlay_mode);
        srv.set_subtitles_overlay_enabled(cfg.effective_subtitles_overlay_enabled());
        srv.set_overlay_designer_enabled(cfg.websocket.overlay_designer_enabled);
        srv.set_auth_token(&auth_token);

        if !any_on {
            if srv.is_running() {
                let srv_c = srv.clone();
                run_sync(self.inner.rt_handle.as_ref(), async move {
                    srv_c.stop().await;
                });
            }
            return;
        }

        let mut host = normalize_host(&cfg.websocket.host);
        if host.is_empty() {
            host = DEFAULT_WEBSOCKET_HOST.to_string();
        }
        let mut port = if cfg.websocket.port > 0 && cfg.websocket.port <= 65535 {
            cfg.websocket.port as u16
        } else {
            DEFAULT_WEBSOCKET_PORT as u16
        };
        if Self::is_test_build() && (port == 0 || port as i32 == DEFAULT_WEBSOCKET_PORT) {
            port = 0;
        }
        if srv.is_running() {
            if srv.matches_config(&host, port) {
                srv.broadcast_overlay_reload();
                return;
            }
            let srv_c = srv.clone();
            run_sync(self.inner.rt_handle.as_ref(), async move {
                srv_c.stop().await;
            });
        }
        let srv_c = srv.clone();
        let _ = run_sync(self.inner.rt_handle.as_ref(), async move {
            srv_c.start(&host, port, &auth_token).await
        });
    }

    fn ws_bind_state(&self) -> (String, String, u16, String, bool) {
        let cfg = self.config_snapshot();
        let mut bind_host = DEFAULT_WEBSOCKET_HOST.to_string();
        let mut port = DEFAULT_WEBSOCKET_PORT as u16;
        let h = normalize_host(&cfg.websocket.host);
        if !h.is_empty() {
            bind_host = h;
        }
        let pref_overlay_host = normalize_host(&cfg.websocket.overlay_host);
        if cfg.websocket.port > 0 && cfg.websocket.port <= 65535 {
            port = cfg.websocket.port as u16;
        }
        let token = self.websocket_auth_token();
        let mut loopback_bound = true;
        if let Some(srv) = self.ws_server() {
            if srv.is_running() {
                let bh = srv.bind_host();
                if !bh.is_empty() {
                    bind_host = bh;
                }
                let p = srv.port();
                if p > 0 {
                    port = p;
                }
                loopback_bound = srv.is_loopback_bound();
            }
        }
        (bind_host, pref_overlay_host, port, token, loopback_bound)
    }

    pub fn reachable_overlay_hosts_with(
        &self,
        ifaces: &[NetworkInterface],
    ) -> Vec<OverlayHostOption> {
        let (bind_host, _, _, _, loopback_bound) = self.ws_bind_state();
        reachable_overlay_hosts(&bind_host, loopback_bound, ifaces)
    }

    pub fn reachable_overlay_hosts(&self) -> Vec<OverlayHostOption> {
        self.reachable_overlay_hosts_with(&list_lan_interfaces())
    }

    pub fn resolve_overlay_host_with(&self, ifaces: &[NetworkInterface]) -> OverlayHostOption {
        let (bind_host, pref_overlay_host, _, _, loopback_bound) = self.ws_bind_state();
        resolve_overlay_host(&bind_host, &pref_overlay_host, loopback_bound, ifaces)
    }

    pub fn resolve_overlay_host(&self) -> OverlayHostOption {
        self.resolve_overlay_host_with(&list_lan_interfaces())
    }

    pub fn overlay_url(&self, path: &str, query: Option<&HashMap<String, String>>) -> String {
        let (_, _, port, token, _) = self.ws_bind_state();
        let opt = self.resolve_overlay_host();
        build_overlay_url(&opt.host, port, &token, path, query)
    }

    pub fn local_overlay_url(&self, path: &str, query: Option<&HashMap<String, String>>) -> String {
        let (_, _, port, token, loopback_bound) = self.ws_bind_state();
        if loopback_bound {
            build_overlay_url("127.0.0.1", port, &token, path, query)
        } else {
            self.overlay_url(path, query)
        }
    }

    fn resolve_overlay_preset_and_filter(
        &self,
        preset_id: &str,
        limit: usize,
    ) -> (LiveLogPreset, bool, QueryFilter) {
        let cfg = self.config_snapshot();
        let explicit = preset_id.trim();
        let target_id = if explicit.is_empty() {
            cfg.websocket.chat_overlay_preset_id.trim()
        } else {
            explicit
        };
        let preset = cfg.resolve_live_log_preset(target_id);
        let show_summary = if !explicit.is_empty()
            && !explicit.eq_ignore_ascii_case(cfg.websocket.chat_overlay_preset_id.trim())
        {
            preset.show_summary
        } else {
            cfg.websocket.chat_overlay_show_summary
        };

        let mut session_id = 0i64;
        let mut from_time = None;
        if !preset.session_mode.trim().eq_ignore_ascii_case("all") {
            session_id = self.active_session_id();
            if session_id <= 0 {
                from_time = Some(self.inner.started_at);
            }
        }
        let excluded = if preset.hide_bots {
            match self.inner.bots {
                Some(ref m) => m.excluded_user_names(Some(&cfg)),
                None => tc_bots::excluded_user_names(Some(&cfg)),
            }
        } else {
            Vec::new()
        };
        let mut filter = filter_from_preset(&preset, session_id, &excluded, limit);
        if from_time.is_some() {
            filter.from = from_time;
        }
        (preset, show_summary, filter)
    }

    pub fn query_overlay_chat(
        &self,
        preset_id: &str,
        limit: usize,
    ) -> Result<ChatOverlaySnapshot, String> {
        let cfg = self.config_snapshot();
        let (mut preset, show_summary, filter) =
            self.resolve_overlay_preset_and_filter(preset_id, limit);
        preset.show_summary = show_summary;
        let overlay_style = parse_chat_tts_overlay_style(&cfg.websocket.overlay_style_json);
        let (tt_chan, tt_total) = self.inner.tiktok_likes.snapshot();

        let mut snap = ChatOverlaySnapshot {
            session_id: filter.session_id,
            fade_seconds: normalize_chat_overlay_fade_seconds(
                cfg.websocket.chat_overlay_fade_seconds,
            ),
            preset,
            show_summary,
            summary_position: normalize_chat_overlay_summary_position(
                &cfg.websocket.chat_overlay_summary_position,
            )
            .to_string(),
            scroll_direction: normalize_chat_overlay_scroll_direction(
                &cfg.websocket.chat_overlay_scroll_direction,
            )
            .to_string(),
            group_messages: cfg.websocket.chat_overlay_group_messages,
            show_tiktok_likes_counter: cfg.websocket.chat_overlay_show_tiktok_likes_counter,
            show_tiktok_likes_feed: cfg.websocket.chat_overlay_show_tiktok_likes_feed,
            tiktok_likes_channel: tt_chan,
            tiktok_likes_total: tt_total,
            show_user_avatars: overlay_style.show_user_avatars,
            scale: overlay_style.font_scale.round() as i32,
            custom_css: cfg.websocket.overlay_custom_css.clone(),
            entries: Vec::new(),
            summary: Default::default(),
        };

        if let Some(elog) = self.event_logger() {
            let res = elog.query(&filter).map_err(|e| e.to_string())?;
            snap.entries = res.entries;
            snap.summary = res.summary;
        }
        Ok(snap)
    }

    pub fn get_overlay_style(&self) -> OverlayStyleConfig {
        let cfg = self.config_snapshot();
        let pos = {
            let p = cfg.websocket.tts_overlay_position.trim().to_lowercase();
            if p == "top" {
                "top".to_string()
            } else {
                "bottom".to_string()
            }
        };
        let (uw, uh) = normalize_unified_overlay_size(
            cfg.websocket.unified_overlay_width,
            cfg.websocket.unified_overlay_height,
        );
        OverlayStyleConfig {
            custom_css: cfg.websocket.overlay_custom_css.clone(),
            style_json: cfg.websocket.overlay_style_json.clone(),
            tts_position: pos,
            chat_summary_position: {
                let s = normalize_chat_overlay_summary_position(
                    &cfg.websocket.chat_overlay_summary_position,
                );
                if s.is_empty() {
                    SUMMARY_POSITION_BOTTOM.to_string()
                } else {
                    s.to_string()
                }
            },
            chat_scroll_direction: {
                let d = normalize_chat_overlay_scroll_direction(
                    &cfg.websocket.chat_overlay_scroll_direction,
                );
                if d.is_empty() {
                    SCROLL_DIRECTION_UP.to_string()
                } else {
                    d.to_string()
                }
            },
            chat_group_messages: cfg.websocket.chat_overlay_group_messages,
            unified_width: uw,
            unified_height: uh,
            unified_layout_json: cfg.websocket.unified_layout_json.clone(),
            ..Default::default()
        }
    }

    pub fn save_overlay_style(&self, custom_css: &str, style_json: &str) -> Result<(), String> {
        let css = custom_css.to_string();
        let sj = style_json.to_string();
        self.update_config(|c| {
            c.websocket.overlay_custom_css = css;
            c.websocket.overlay_style_json = sj;
        })
    }

    pub fn save_unified_layout(
        &self,
        width: i32,
        height: i32,
        layout_json: &str,
    ) -> Result<(), String> {
        let (uw, uh) = normalize_unified_overlay_size(width, height);
        let lj = layout_json.to_string();
        self.update_config(|c| {
            c.websocket.unified_overlay_width = uw;
            c.websocket.unified_overlay_height = uh;
            c.websocket.unified_layout_json = lj;
        })
    }

    pub fn list_plugin_overlay_widgets(&self) -> Vec<PluginOverlayWidget> {
        let Some(pm) = self.plugin_manager() else {
            return Vec::new();
        };
        let mut out = Vec::new();
        for p in pm.plugins() {
            if p.state != RunState::Running || p.overlay_widgets.is_empty() {
                continue;
            }
            for wd in &p.overlay_widgets {
                if wd.id.trim().is_empty() {
                    continue;
                }
                let asset = {
                    let a = wd.entry_asset.trim().trim_start_matches('/');
                    if a.is_empty() {
                        "index.html".to_string()
                    } else {
                        a.to_string()
                    }
                };
                let min_w = if wd.min_w <= 0.0 {
                    10.0
                } else {
                    wd.min_w.min(100.0)
                };
                let min_h = if wd.min_h <= 0.0 {
                    8.0
                } else {
                    wd.min_h.min(100.0)
                };
                let def_w = (if wd.default_w <= 0.0 {
                    30.0
                } else {
                    wd.default_w
                })
                .max(min_w)
                .min(100.0);
                let def_h = (if wd.default_h <= 0.0 {
                    20.0
                } else {
                    wd.default_h
                })
                .max(min_h)
                .min(100.0);

                let style_schema = wd
                    .style_schema
                    .iter()
                    .filter(|f| !f.key.trim().is_empty())
                    .map(|f| {
                        let opts = f
                            .options
                            .iter()
                            .map(|o| PluginOverlaySelectOption {
                                label: o.label.clone(),
                                value: o.value.clone(),
                            })
                            .collect();
                        let (min_v, max_v) = if f.min_value != 0.0 || f.max_value != 0.0 {
                            (Some(f.min_value), Some(f.max_value))
                        } else {
                            (None, None)
                        };
                        let step = (f.step > 0.0).then_some(f.step);
                        PluginOverlayWidgetField {
                            key: f.key.clone(),
                            label: f.label.clone(),
                            field_type: proto_field_type_to_designer_type(f.r#type).to_string(),
                            section: f.section.clone(),
                            default: setting_value_to_json(f.default_value.as_ref()),
                            placeholder: f.placeholder.clone(),
                            help: f.help.clone(),
                            min: min_v,
                            max: max_v,
                            step,
                            options: opts,
                        }
                    })
                    .collect();

                out.push(PluginOverlayWidget {
                    key: plugin_widget_layout_key(&p.uuid, &wd.id),
                    plugin_uuid: p.uuid.clone(),
                    plugin_name: p.name.clone(),
                    widget_id: wd.id.clone(),
                    name: wd.name.clone(),
                    description: wd.description.clone(),
                    icon_name: wd.icon_name.clone(),
                    entry_asset: asset,
                    default_x: wd.default_x,
                    default_y: wd.default_y,
                    default_w: def_w,
                    default_h: def_h,
                    min_w,
                    min_h,
                    default_visible: !wd.default_hidden,
                    supports_host_theme: wd.supports_host_theme,
                    allow_custom_css: !wd.disable_custom_css,
                    style_schema,
                    style: self.get_plugin_overlay_style(&p.uuid, &wd.id),
                });
            }
        }
        out
    }

    pub fn get_plugin_overlay_style(
        &self,
        plugin_uuid: &str,
        widget_id: &str,
    ) -> PluginOverlayStyle {
        let cfg = self.config_snapshot();
        let key = plugin_overlay_style_storage_key(plugin_uuid, widget_id);
        cfg.websocket
            .plugin_overlay_styles
            .get(&key)
            .cloned()
            .unwrap_or_default()
    }

    pub fn save_plugin_overlay_style(
        &self,
        plugin_uuid: &str,
        widget_id: &str,
        style: PluginOverlayStyle,
    ) -> Result<(), String> {
        let clean_uuid = plugin_uuid.trim();
        let clean_widget = widget_id.trim();
        if clean_uuid.is_empty() || clean_widget.is_empty() {
            return Err("plugin UUID and widget ID are required".to_string());
        }
        let key = plugin_overlay_style_storage_key(clean_uuid, clean_widget);
        let style_c = style.clone();
        self.update_config(|c| {
            c.websocket.plugin_overlay_styles.insert(key, style_c);
        })?;
        if let Some(pm) = self.plugin_manager() {
            let _ = pm.notify_overlay_style_changed(
                &tc_pluginhost::CancelToken::new().with_timeout(Duration::from_secs(2)),
                clean_uuid,
                clean_widget,
                &style.values,
                &style.custom_css,
                style.use_host_theme,
            );
        }
        Ok(())
    }

    pub fn subscribe_overlay_chat(
        &self,
        preset_id: &str,
        f: Arc<dyn Fn(OverlayStreamEvent) + Send + Sync>,
    ) -> Box<dyn FnOnce() + Send> {
        let preset_owned = preset_id.to_string();
        let w_eph = self.downgrade();
        let f_eph = Arc::clone(&f);
        let eph_id = self.subscribe_ephemeral_overlay(Arc::new(move |entry: Entry| {
            let Some(s) = Session::from_weak(&w_eph) else {
                return;
            };
            if !s
                .config_snapshot()
                .websocket
                .chat_overlay_show_tiktok_likes_feed
            {
                return;
            }
            let (_, _, filter) = s.resolve_overlay_preset_and_filter(&preset_owned, 100);
            if !filter.platform.is_empty()
                && !filter.platform.eq_ignore_ascii_case("all")
                && !filter.platform.eq_ignore_ascii_case(&entry.platform)
            {
                return;
            }
            let kf = filter.kind_filter.trim().to_lowercase();
            if !matches!(kf.as_str(), "" | "all" | "alerts") {
                return;
            }
            if !matches!(filter.outcome_mode, OutcomeFilterMode::All) {
                return;
            }
            if !entry_matches_filter(&entry, &filter) {
                return;
            }
            f_eph(OverlayStreamEvent {
                kind: "append".to_string(),
                entry: Some(entry),
                event_id: String::new(),
                update: None,
                content: None,
                tiktok_likes: None,
                session_id: 0,
                plugin: None,
                plugin_style: None,
            });
        }));

        let elog_sub = self.event_logger().map(|elog| {
            let w_log = self.downgrade();
            let preset_log = preset_id.to_string();
            elog.subscribe(move |ev: LiveUpdate| {
                let Some(s) = Session::from_weak(&w_log) else {
                    return;
                };
                let (_, _, mut filter) = s.resolve_overlay_preset_and_filter(&preset_log, 100);
                match ev.kind {
                    LiveUpdateKind::Append => {
                        let Some(entry) = ev.entry else {
                            return;
                        };
                        if filter.session_id > 0 && entry.session_id > filter.session_id {
                            filter.session_id = entry.session_id;
                        }
                        if !entry_matches_filter(&entry, &filter) {
                            return;
                        }
                        f(OverlayStreamEvent {
                            kind: "append".to_string(),
                            entry: Some(entry),
                            event_id: String::new(),
                            update: None,
                            content: None,
                            tiktok_likes: None,
                            session_id: 0,
                            plugin: None,
                            plugin_style: None,
                        });
                    }
                    LiveUpdateKind::Outcome => {
                        f(OverlayStreamEvent {
                            kind: "outcome".to_string(),
                            entry: None,
                            event_id: ev.event_id,
                            update: ev.update,
                            content: None,
                            tiktok_likes: None,
                            session_id: 0,
                            plugin: None,
                            plugin_style: None,
                        });
                    }
                    LiveUpdateKind::Update => {
                        if let Some(ref entry) = ev.entry {
                            if filter.session_id > 0 && entry.session_id > filter.session_id {
                                filter.session_id = entry.session_id;
                            }
                            if !entry_matches_filter(entry, &filter) {
                                return;
                            }
                        } else {
                            let kf = filter.kind_filter.trim().to_lowercase();
                            let allow_snapshotless = kf == "stt"
                                || (filter.show_stt
                                    && matches!(kf.as_str(), "" | "all" | "chat" | "message"));
                            if !allow_snapshotless {
                                return;
                            }
                        }
                        f(OverlayStreamEvent {
                            kind: "update".to_string(),
                            entry: None,
                            event_id: ev.event_id,
                            update: None,
                            content: ev.content,
                            tiktok_likes: None,
                            session_id: 0,
                            plugin: None,
                            plugin_style: None,
                        });
                    }
                    LiveUpdateKind::Reset => {}
                }
            })
        });

        let w_unsub = self.downgrade();
        Box::new(move || {
            if let Some(s) = Session::from_weak(&w_unsub) {
                s.inner.ephemeral_overlay_mu.lock().remove(&eph_id);
            }
            if let Some(sub) = elog_sub {
                sub.unsubscribe();
            }
        })
    }

    fn subscribe_ephemeral_overlay(&self, f: EphemeralOverlaySubFn) -> u64 {
        let id = self
            .inner
            .ephemeral_overlay_seq
            .fetch_add(1, Ordering::Relaxed)
            + 1;
        self.inner.ephemeral_overlay_mu.lock().insert(id, f);
        id
    }

    pub(crate) fn broadcast_ephemeral_overlay_entry(&self, entry: &Entry) {
        let mut cp = entry.clone();
        if cp.session_id <= 0 {
            cp.session_id = self.active_session_id();
        }
        let subs: Vec<EphemeralOverlaySubFn> = self
            .inner
            .ephemeral_overlay_mu
            .lock()
            .values()
            .cloned()
            .collect();
        for f in subs {
            f(cp.clone());
        }
    }

    pub async fn resolve_user_avatar_url(
        &self,
        platform: &str,
        channel: &str,
        username: &str,
    ) -> String {
        match platform.trim().to_lowercase().as_str() {
            "twitch" => {
                self.inner
                    .twitch_connector
                    .lookup_avatar_url(username)
                    .await
            }
            "kick" => {
                self.inner
                    .kick_connector
                    .lookup_avatar_url(channel, username)
                    .await
            }
            _ => String::new(),
        }
    }

    pub fn snapshot_state(&self) -> StateSnapshot {
        let cfg = self.config_snapshot();
        let idle_dur = self.current_idle_duration();
        let q = self.queue();
        let cur_text = q.current_item().map(|i| i.text).unwrap_or_default();
        let vol = self
            .player()
            .map(|p| p.as_player().volume())
            .unwrap_or(cfg.audio.volume);
        let timeout_sec = if cfg.tts.idle_timeout_seconds > 0 {
            cfg.tts.idle_timeout_seconds
        } else {
            DEFAULT_IDLE_TIMEOUT_SECONDS
        };
        StateSnapshot {
            tts_enabled: cfg.tts.enabled,
            output_mode: mode_to_proto(&cfg.tts.output_mode) as i32,
            user_idle: self.is_user_idle(),
            idle_seconds: idle_dur.as_secs() as i64,
            idle_timeout_seconds: timeout_sec,
            speaking_active: self.is_tts_speaking_active(),
            paused: q.is_paused(),
            panicked: q.is_panicked(),
            queue_depth: q.depth() as i32,
            volume: vol,
            current_voice: cfg.global_chat_rules.default_voice.clone(),
            currently_speaking: cur_text,
        }
    }

    pub fn set_control_tts_mode(
        &self,
        mode: &str,
        idle_timeout_sec: Option<i32>,
    ) -> Result<(), String> {
        let norm = normalize_tts_output_mode(mode);
        self.update_config(|c| {
            c.tts.output_mode = norm.to_string();
            if let Some(t) = idle_timeout_sec {
                if t > 0 {
                    c.tts.idle_timeout_seconds = t;
                }
            }
        })
    }

    pub fn cycle_control_tts_mode(&self) -> &'static str {
        self.cycle_tts_output_mode()
    }

    pub fn speak_custom(&self, req: SpeakRequest) -> Result<(), String> {
        let text = req.text.trim();
        if text.is_empty() {
            return Err("speak text cannot be empty".to_string());
        }
        let cfg = self.config_snapshot();
        if !cfg.tts.enabled {
            return Err("TTS is disabled".to_string());
        }
        let voice_id = if req.voice_id.trim().is_empty() {
            cfg.global_chat_rules.default_voice.clone()
        } else {
            req.voice_id.trim().to_string()
        };
        let speed = if req.speed > 0.0 {
            req.speed
        } else if cfg.global_chat_rules.default_speed > 0.0 {
            cfg.global_chat_rules.default_speed
        } else {
            1.0
        };
        let mut pitch = tc_config::clamp_pitch_semitones(req.pitch);
        if !req.has_pitch && pitch == 0.0 {
            pitch = tc_config::clamp_pitch_semitones(cfg.global_chat_rules.default_pitch);
        }
        let user = if req.username.trim().is_empty() {
            "RemoteControl".to_string()
        } else {
            req.username.trim().to_string()
        };
        let seq = self.inner.event_seq.fetch_add(1, Ordering::Relaxed) + 1;
        let now = chrono::Utc::now();
        let ev = tc_chat::Event {
            id: format!("ws-{}-{seq}", now.timestamp_nanos_opt().unwrap_or(0)),
            platform: "websocket".to_string(),
            kind: tc_chat::EventKind::Message,
            timestamp: now,
            user_name: user.clone(),
            display_name: user,
            text: text.to_string(),
            ..Default::default()
        };
        self.inner.router.reset_speaker();
        self.inner
            .queue
            .enqueue(tc_queue::Item {
                id: ev.id.clone(),
                event: Some(ev),
                text: text.to_string(),
                voice_id,
                speed,
                pitch,
                enqueued_at: None,
                priority: req.priority,
                output_id: req.output_id.trim().to_string(),
                spatial: None,
                is_alert_template: false,
            })
            .map_err(|e| e.to_string())
    }

    pub fn execute_panic_action(&self, action: PanicAction) -> Result<(), String> {
        match action {
            PanicAction::Mute => self.panic(),
            PanicAction::Clear => self.clear_panic(),
            _ => {
                self.toggle_panic();
            }
        }
        Ok(())
    }

    pub fn execute_queue_action(&self, action: QueueAction) -> Result<(), String> {
        match action {
            QueueAction::Pause => self.inner.queue.pause(),
            QueueAction::Resume => self.inner.queue.resume(),
            QueueAction::Skip => {
                self.inner.router.reset_speaker();
                self.inner.queue.skip();
            }
            QueueAction::Clear => {
                self.inner.router.reset_speaker();
                self.inner.queue.clear();
            }
            _ => return Err("unsupported queue action".to_string()),
        }
        Ok(())
    }

    pub fn is_overlay_object_visible(&self, target: &str) -> (bool, bool) {
        let cfg = self.config_snapshot();
        let plugin_widgets = self.list_plugin_overlay_widgets();
        let (key, is_core) = resolve_unified_overlay_target(target, &plugin_widgets);
        if key.is_empty() {
            return (false, false);
        }
        let layout = parse_unified_layout(&cfg.websocket.unified_layout_json, &plugin_widgets);
        let Some(slot) = layout.get(&key) else {
            return (false, false);
        };
        if is_core {
            let (_, tts_on, chat_on, _) = cfg.effective_websocket_features();
            let sub_on = cfg.effective_subtitles_overlay_enabled();
            return match key.as_str() {
                "tts" => (tts_on && slot.visible, true),
                "chat" => (chat_on && slot.visible, true),
                "subtitles" => (sub_on && slot.visible, true),
                _ => (slot.visible, true),
            };
        }
        (slot.visible, true)
    }

    pub fn set_overlay_object_visible(&self, target: &str, mode: &str) -> Result<bool, String> {
        let norm_mode = match mode.trim().to_lowercase().as_str() {
            "" | "toggle" => "toggle",
            "show" | "enable" => "show",
            "hide" | "disable" => "hide",
            other => return Err(format!("unsupported overlay visibility mode {other:?}")),
        };
        let plugin_widgets = self.list_plugin_overlay_widgets();
        let (key, is_core) = resolve_unified_overlay_target(target, &plugin_widgets);
        if key.is_empty() {
            return Err(format!("unknown unified overlay object {target:?}"));
        }

        // Fast path check on current snapshot.
        {
            let mut snap = self.config();
            let (pre_next, pre_changed) = apply_overlay_visibility_change(
                &mut snap,
                &key,
                is_core,
                target,
                norm_mode,
                &plugin_widgets,
            )?;
            if !pre_changed {
                return Ok(pre_next);
            }
        }

        let mut op_res: Result<(bool, bool), String> = Ok((false, false));
        self.update_config(|c| {
            op_res = apply_overlay_visibility_change(
                c,
                &key,
                is_core,
                target,
                norm_mode,
                &plugin_widgets,
            );
        })?;
        let (next_visible, changed) = op_res?;
        if !self.is_running() {
            if let Some(srv) = self.ws_server() {
                if srv.is_running() {
                    srv.broadcast_overlay_reload();
                }
            }
        }
        if changed {
            if let Some(f) = self.inner.state.read().on_overlay_layout_changed.clone() {
                f();
            }
        }
        Ok(next_visible)
    }
}

fn build_overlay_url(
    host: &str,
    port: u16,
    token: &str,
    path: &str,
    query: Option<&HashMap<String, String>>,
) -> String {
    let authority = join_host_port(host, port);
    let base = format!("http://{authority}{path}");
    let Ok(mut url) = Url::parse(&base) else {
        return base;
    };
    {
        let mut pairs = url.query_pairs_mut();
        if let Some(q) = query {
            for (k, v) in q {
                if !v.trim().is_empty() {
                    pairs.append_pair(k, v);
                }
            }
        }
        if !token.is_empty() {
            pairs.append_pair("token", token);
        }
    }
    if url.query().is_some_and(|q| q.is_empty()) {
        url.set_query(None);
    }
    url.to_string()
}

fn proto_field_type_to_designer_type(ft: i32) -> &'static str {
    match SettingFieldType::try_from(ft).ok() {
        Some(SettingFieldType::Color) => "color",
        Some(SettingFieldType::Number) => "number",
        Some(SettingFieldType::Bool) => "bool",
        Some(SettingFieldType::Select) => "select",
        Some(SettingFieldType::Multiline) => "multiline",
        Some(SettingFieldType::Info) => "info",
        _ => "text",
    }
}

fn setting_value_to_json(sv: Option<&SettingValue>) -> Option<serde_json::Value> {
    let sv = sv?;
    match sv.kind.as_ref()? {
        setting_value::Kind::StringVal(s) => Some(serde_json::json!(s)),
        setting_value::Kind::NumberVal(n) => Some(serde_json::json!(n)),
        setting_value::Kind::BoolVal(b) => Some(serde_json::json!(b)),
        setting_value::Kind::InfoVal(i) => Some(serde_json::json!(i.text)),
        setting_value::Kind::LinkVal(l) => Some(serde_json::json!(l.url)),
        setting_value::Kind::ButtonVal(_) => None,
    }
}

fn resolve_unified_overlay_target(
    raw: &str,
    plugin_widgets: &[PluginOverlayWidget],
) -> (String, bool) {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return (String::new(), false);
    }
    let lower = trimmed.to_lowercase();
    match lower.as_str() {
        "tts" | "now_speaking" | "now speaking" => return ("tts".to_string(), true),
        "chat" | "live_chat" | "live chat" => return ("chat".to_string(), true),
        "subtitles" | "voice_subtitles" | "voice subtitles" | "cc" => {
            return ("subtitles".to_string(), true)
        }
        _ => {}
    }
    for pw in plugin_widgets {
        if pw.key.eq_ignore_ascii_case(trimmed) {
            return (pw.key.clone(), false);
        }
    }
    let mut matched = String::new();
    let mut count = 0usize;
    for pw in plugin_widgets {
        if pw.widget_id.eq_ignore_ascii_case(trimmed) || pw.name.eq_ignore_ascii_case(trimmed) {
            matched = pw.key.clone();
            count += 1;
        }
    }
    if count == 1 {
        return (matched, false);
    }
    if let Some(rest) = lower.strip_prefix("plugin:") {
        let orig_rest = &trimmed[trimmed.len() - rest.len()..];
        return (format!("plugin:{orig_rest}"), false);
    }
    (String::new(), false)
}

fn apply_overlay_visibility_change(
    c: &mut Config,
    key: &str,
    is_core: bool,
    target: &str,
    norm_mode: &str,
    plugin_widgets: &[PluginOverlayWidget],
) -> Result<(bool, bool), String> {
    let mut layout = parse_unified_layout(&c.websocket.unified_layout_json, plugin_widgets);
    let mut slot = layout
        .get(key)
        .cloned()
        .ok_or_else(|| format!("unknown unified overlay object {target:?}"))?;

    let mut cur_visible = slot.visible;
    if is_core {
        let (_, tts_on, chat_on, _) = c.effective_websocket_features();
        let sub_on = c.effective_subtitles_overlay_enabled();
        match key {
            "tts" => cur_visible = tts_on && slot.visible,
            "chat" => cur_visible = chat_on && slot.visible,
            "subtitles" => cur_visible = sub_on && slot.visible,
            _ => {}
        }
    }

    let next_visible = match norm_mode {
        "show" => true,
        "hide" => false,
        _ => !cur_visible,
    };

    let mut changed = false;
    if is_core && next_visible {
        match key {
            "tts" => {
                if !c.tts.enabled {
                    return Err(
                        "cannot show Now Speaking overlay object while Text-to-Speech is disabled"
                            .to_string(),
                    );
                }
                if !c.websocket.tts_overlay_enabled {
                    c.websocket.tts_overlay_enabled = true;
                    changed = true;
                }
            }
            "chat" => {
                if !c.logging.enabled {
                    return Err(
                        "cannot show Live Chat overlay object while Chat Logging is disabled"
                            .to_string(),
                    );
                }
                if !c.websocket.chat_overlay_enabled {
                    c.websocket.chat_overlay_enabled = true;
                    changed = true;
                }
            }
            "subtitles" => {
                if !c.voice_subtitles.enabled || !c.effective_voice_detection_enabled() {
                    return Err(
                        "cannot show Voice Subtitles overlay object while Voice Subtitles or Voice Detection are disabled"
                            .to_string(),
                    );
                }
                if !c.websocket.subtitles_overlay_enabled {
                    c.websocket.subtitles_overlay_enabled = true;
                    changed = true;
                }
            }
            _ => {}
        }
    }

    if slot.visible != next_visible {
        slot.visible = next_visible;
        layout.insert(key.to_string(), slot);
        c.websocket.unified_layout_json = marshal_unified_layout(&layout);
        changed = true;
    }
    Ok((next_visible, changed))
}

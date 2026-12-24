use std::collections::BTreeMap;
use std::sync::Arc;
use std::time::Duration;

use futures_util::StreamExt;
use reqwest::Client;
use serde_json::json;
use tc_config::PluginOverlayStyle;
use tc_proto::control::v1::{PanicAction, QueueAction, StateSnapshot};

use crate::overlay::resolve_host_theme_vars;
use crate::overlay_style::*;
use crate::plugin_overlay::PluginOverlayWidget;
use crate::server::{Controller, Server, SpeakRequest};

struct EmptyCtrl;

impl Controller for EmptyCtrl {
    fn snapshot_state(&self) -> StateSnapshot {
        StateSnapshot::default()
    }
    fn set_control_tts_mode(&self, _mode: &str, _idle: Option<i32>) -> Result<(), String> {
        Ok(())
    }
    fn cycle_control_tts_mode(&self) -> String {
        "always_on".to_string()
    }
    fn speak_custom(&self, _req: SpeakRequest) -> Result<(), String> {
        Ok(())
    }
    fn execute_panic_action(&self, _action: PanicAction) -> Result<(), String> {
        Ok(())
    }
    fn execute_queue_action(&self, _action: QueueAction) -> Result<(), String> {
        Ok(())
    }
    fn adjust_volume(&self, _volume: Option<f32>, _delta: Option<f32>) -> Result<(), String> {
        Ok(())
    }
}

#[test]
fn chat_tts_overlay_style_parse_and_css() {
    let def = ChatTTSOverlayStyle::default();
    assert_eq!(def.bg_color, "#0f172a");
    assert_eq!(def.bg_opacity, 86.0);
    assert!(def.show_card_borders);
    assert_eq!(def.platform_badge_mode, "tag");
    assert!(!def.show_user_avatars);
    assert!(!def.use_user_name_colors);

    let parsed = parse_chat_tts_overlay_style(
        r##"{
        "bgColor": "#112233",
        "bgOpacity": 150,
        "paidBgOpacity": -5,
        "borderColor": "invalid",
        "showPlatformTag": false,
        "platformNameColors": true,
        "showStatusIcon": false,
        "showOriginalTrans": false,
        "showVoicePill": false,
        "showCardBorders": false,
        "fontScale": 250,
        "cardRadius": 99
    }"##,
    );
    assert_eq!(parsed.bg_color, "#112233");
    assert_eq!(parsed.bg_opacity, 100.0);
    assert_eq!(parsed.paid_bg_opacity, 0.0);
    assert_eq!(parsed.border_color, "#38bdf8");
    assert_eq!(parsed.font_scale, 200.0);
    assert_eq!(parsed.card_radius, 24.0);
    assert!(!parsed.show_platform_tag);
    assert_eq!(parsed.platform_badge_mode, "off");
    assert!(parsed.platform_name_colors);
    assert!(!parsed.show_card_borders);

    let css = parsed.generate_css();
    assert!(css.contains("--bg: rgba(17, 34, 51, 1.00);"));
    assert!(css.contains("--bg-paid: rgba(30, 41, 59, 0.00);"));
    assert!(css.contains("--font-scale: 2.00;"));
    assert!(css.contains("--card-radius: 24px;"));
    assert!(css.contains(".plat, .badge { display: none !important; }"));
    assert!(css.contains(".plat-icon, .badge-icon { display: none !important; }"));
    assert!(css.contains(".avatar { display: none !important; }"));
    assert!(css.contains(".user.twitch, .speaker.twitch { color: #B983FF !important; }"));
    assert!(css.contains(".status { display: none !important; }"));
    assert!(css.contains(".trans { display: none !important; }"));
    assert!(css.contains(".voice-pill { display: none !important; }"));
    assert!(css.contains("border-color: transparent !important; box-shadow: none !important;"));
    assert!(css.contains(".msg.paid { backdrop-filter: none !important; }"));

    let raw = parsed.marshal_json_string();
    let round_trip = parse_chat_tts_overlay_style(&raw);
    assert_eq!(parsed, round_trip);

    let icon_both = parse_chat_tts_overlay_style(
        r#"{
        "platformBadgeMode": "icon",
        "showUserAvatars": true,
        "platformNameColors": true,
        "useUserNameColors": true
    }"#,
    );
    assert_eq!(icon_both.platform_badge_mode, "icon");
    assert!(icon_both.show_platform_tag);
    let icon_css = icon_both.generate_css();
    assert!(icon_css.contains(".plat, .badge { display: none !important; }"));
    assert!(icon_css.contains(".plat-icon, .badge-icon { display: inline-flex !important; }"));
    assert!(icon_css.contains(".avatar { display: inline-flex !important; }"));
    let plat_idx = icon_css.find(".user.twitch").expect("plat rule");
    let user_idx = icon_css.find(".user.has-user-color").expect("user rule");
    assert!(user_idx > plat_idx);

    let both_mode = parse_chat_tts_overlay_style(r#"{"platformBadgeMode": "both"}"#);
    let both_css = both_mode.generate_css();
    assert!(both_css.contains(".plat, .badge { display: inline-block !important; }"));
    assert!(both_css.contains(".plat-icon, .badge-icon { display: inline-flex !important; }"));
}

#[test]
fn resolve_host_theme_vars_parity() {
    let vars = resolve_host_theme_vars(
        r##"{"nameColor":"#22D3EE","cardRadius":16,"bgOpacity":50,"showCardBorders":false}"##,
    );
    assert_eq!(vars.get("--tc-accent").map(String::as_str), Some("#22D3EE"));
    assert_eq!(vars.get("--tc-radius").map(String::as_str), Some("16px"));
    assert_eq!(
        vars.get("--tc-bg-opacity").map(String::as_str),
        Some("0.50")
    );
    assert_eq!(
        vars.get("--tc-border").map(String::as_str),
        Some("transparent")
    );
    assert_eq!(
        vars.get("--tc-border-width").map(String::as_str),
        Some("0px")
    );
    assert_eq!(vars.get("--tc-shadow").map(String::as_str), Some("none"));
}

#[test]
fn subtitles_overlay_style_parse_and_css() {
    let legacy = parse_subtitles_overlay_style(r#"{"subShowCardBorders":false}"#);
    assert!(!legacy.sub_show_card_borders);
    assert!(!legacy.sub_show_card_bg);
    let legacy_css = legacy.generate_css();
    assert!(legacy_css.contains(
        ".card { background: transparent !important; backdrop-filter: none !important; }"
    ));
    assert!(legacy_css.contains("text-shadow: 0 2px 6px rgba(0,0,0,0.95)"));

    let custom = parse_subtitles_overlay_style(
        r##"{
        "subBgColor":"#101828",
        "subBgOpacity":75,
        "subShowMicPill":false,
        "subShowLangBadges":false,
        "subShowDividers":false,
        "subHighlightOriginal":false,
        "subTextOutline":true,
        "subOutlineColor":"#111111",
        "subOutlineWidth":3.5,
        "subFontScale":140,
        "subCardRadius":18,
        "subPartialMode":"blocks",
        "subTextAlign":"center",
        "subOverflowMode":"strict",
        "subOverflowDir":"down",
        "subEdgeFade":false
    }"##,
    );
    assert_eq!(custom.sub_partial_mode, "blocks");
    assert_eq!(custom.sub_text_align, "center");
    assert_eq!(custom.sub_overflow_mode, "strict");
    assert_eq!(custom.sub_overflow_dir, "down");
    assert!(!custom.sub_edge_fade);

    let css = custom.generate_css();
    assert!(css.contains("--sub-text-align: center;"));
    assert!(css.contains("--sub-flex-dir: column-reverse;"));
    assert!(css.contains("--sub-overflow: hidden;"));
    assert!(css.contains("--sub-rows-overflow-y: auto;"));
    assert!(css.contains(".mic-pill { display: none !important; }"));
    assert!(css.contains(".lang-badge { display: none !important; }"));
    assert!(css.contains(".lang-row { border-top-color: transparent !important; }"));
    assert!(css.contains(".lang-text { text-shadow:"));
    assert!(css.contains("3.50px"));

    let round_trip = parse_subtitles_overlay_style(&custom.marshal_json_string());
    assert_eq!(custom, round_trip);
}

#[test]
fn unified_layout_parse_and_marshal() {
    let plugins = vec![PluginOverlayWidget {
        key: "plugin:com.example.dj:deck".to_string(),
        plugin_uuid: "com.example.dj".to_string(),
        widget_id: "deck".to_string(),
        default_x: 10.0,
        default_y: 10.0,
        default_w: 40.0,
        default_h: 25.0,
        min_w: 15.0,
        min_h: 12.0,
        default_visible: true,
        ..Default::default()
    }];

    let parsed = parse_unified_layout(
        r#"{
        "tts":{"x":95,"y":5,"w":30,"h":20,"z":5,"scale":250,"visible":false},
        "plugin:com.example.dj:deck":{"w":5,"h":5,"z":2},
        "plugin:other:saved":{"x":50,"y":50,"w":20,"h":20,"z":9,"scale":90,"visible":true}
    }"#,
        &plugins,
    );

    assert_eq!(parsed["tts"].w, 30.0);
    assert_eq!(parsed["tts"].x, 70.0);
    assert_eq!(parsed["tts"].scale, 200);
    assert!(!parsed["tts"].visible);
    assert_eq!(parsed["plugin:com.example.dj:deck"].w, 15.0);
    assert_eq!(parsed["plugin:com.example.dj:deck"].h, 12.0);
    assert!(parsed["plugin:other:saved"].visible);

    let marshaled = marshal_unified_layout(&parsed);
    let reparsed = parse_unified_layout(&marshaled, &plugins);
    assert_eq!(parsed, reparsed);
}

#[tokio::test]
async fn overlay_events_forwards_plugin_style_sse() {
    let srv = Server::new(Arc::new(EmptyCtrl));
    srv.set_features(false, true, false);
    srv.start("127.0.0.1", 0, "").await.expect("start");
    let base = format!("http://{}", srv.addr());

    let client = Client::new();
    let resp = client
        .get(format!("{base}/api/overlay/events"))
        .send()
        .await
        .expect("connect sse");
    assert_eq!(resp.status(), 200);

    let mut stream = resp.bytes_stream();
    let mut buf = String::new();
    let first = tokio::time::timeout(Duration::from_secs(3), stream.next())
        .await
        .expect("timeout")
        .expect("chunk")
        .expect("ok");
    buf.push_str(&String::from_utf8_lossy(&first));
    assert!(buf.contains(": connected"));

    let mut values = BTreeMap::new();
    values.insert("accent_color".to_string(), json!("#34D399"));
    let mut host_theme = BTreeMap::new();
    host_theme.insert("--tc-accent".to_string(), "#34D399".to_string());
    srv.broadcast_plugin_style(
        "com.example.dj",
        "now_playing",
        PluginOverlayStyle {
            values,
            custom_css: String::new(),
            use_host_theme: true,
            hide_card_borders: true,
        },
        host_theme,
    );

    buf.clear();
    tokio::time::timeout(Duration::from_secs(3), async {
        while let Some(chunk) = stream.next().await {
            let bytes = chunk.expect("chunk ok");
            buf.push_str(&String::from_utf8_lossy(&bytes));
            if buf.contains("#34D399") {
                break;
            }
        }
    })
    .await
    .expect("timeout waiting for plugin_style");

    assert!(buf.contains("event: plugin_style"));
    assert!(buf.contains(r#""plugin_uuid":"com.example.dj""#));
    assert!(buf.contains(r##""--tc-accent":"#34D399""##));

    srv.stop().await;
}

#[test]
fn global_theme_overrides_and_subtitles_inheritance() {
    let raw = r##"{
        "bgColor": "#111111",
        "bgOpacity": 80,
        "paidBgColor": "#222222",
        "paidBgOpacity": 90,
        "borderColor": "#333333",
        "nameColor": "#444444",
        "textColor": "#555555",
        "transColor": "#666666",
        "showCardBorders": true,
        "fontScale": 110,
        "cardRadius": 12,
        "chatOverride": {
            "enabled": true,
            "bgColor": "#aa0000",
            "bgOpacity": 50,
            "paidBgColor": "#bb0000",
            "paidBgOpacity": 75,
            "borderColor": "#cc0000",
            "nameColor": "#dd0000",
            "textColor": "#ee0000",
            "transColor": "#ff0000",
            "showCardBorders": false,
            "fontScale": 130,
            "cardRadius": 4
        }
    }"##;
    let st = parse_chat_tts_overlay_style(raw);
    let chat_css = st.generate_chat_css();
    let tts_css = st.generate_tts_css();

    assert!(chat_css.contains("--bg: rgba(170, 0, 0, 0.50);"));
    assert!(chat_css.contains("--font-scale: 1.30;"));
    assert!(chat_css.contains("--card-radius: 4px;"));
    assert!(tts_css.contains("--bg: rgba(17, 17, 17, 0.80);"));
    assert!(tts_css.contains("--font-scale: 1.10;"));
    assert!(tts_css.contains("--card-radius: 12px;"));

    let sub_default = parse_subtitles_overlay_style("");
    assert!(sub_default.use_global_theme);
    let sub_css = sub_default.generate_css_with_theme(&st);
    assert!(sub_css.contains("--bg: rgba(17, 17, 17, 0.80);"));
    assert!(sub_css.contains("--text: #555555;"));
    assert!(sub_css.contains("--scale: 1.10;"));
    assert!(sub_css.contains("--card-radius: 12px;"));

    let sub_legacy =
        parse_subtitles_overlay_style(r##"{"subBgColor":"#123456","subBgOpacity":70}"##);
    assert!(!sub_legacy.use_global_theme);
    let legacy_css = sub_legacy.generate_css_with_theme(&st);
    assert!(legacy_css.contains("--bg: rgba(18, 52, 86, 0.70);"));
}

#[test]
fn chat_overlay_platform_backgrounds_and_event_colors() {
    assert_eq!(event_color_category("message"), "");
    assert_eq!(event_color_category(""), "");
    assert_eq!(event_color_category("announcement"), "");
    assert_eq!(event_color_category("follow"), "positive");
    assert_eq!(event_color_category("share"), "positive");
    assert_eq!(event_color_category("sub"), "positive");
    assert_eq!(event_color_category("gift_sub"), "positive");
    assert_eq!(event_color_category("giftsub"), "positive");
    assert_eq!(event_color_category("gift_membership"), "positive");
    assert_eq!(event_color_category("cheer"), "positive");
    assert_eq!(event_color_category("gift"), "positive");
    assert_eq!(event_color_category("super_chat"), "positive");
    assert_eq!(event_color_category("charity_donation"), "positive");
    assert_eq!(event_color_category("raid"), "positive");
    assert_eq!(event_color_category("watch_streak"), "positive");
    assert_eq!(event_color_category("like"), "positive");
    assert_eq!(event_color_category("redemption"), "actionable");
    assert_eq!(event_color_category("held_for_review"), "actionable");
    assert_eq!(event_color_category("moderation"), "moderation");

    let alpha_st = parse_chat_tts_overlay_style(
        r##"{"eventColorPositive":"#34d39980","bgColor":"#0f172a40","platformBgTwitch":"#1c1433zz"}"##,
    );
    assert_eq!(alpha_st.event_color_positive, "#34d39980");
    assert_eq!(alpha_st.bg_color, "#0f172a40");
    assert_eq!(alpha_st.platform_bg_twitch, "#1c1433");
    assert_eq!(hex_to_rgba("#0f172a80", 100.0), "rgba(15, 23, 42, 0.50)");
    assert_eq!(hex_to_rgba("#0f172a80", 50.0), "rgba(15, 23, 42, 0.25)");
    assert_eq!(hex_to_rgba("#0f172a", 86.0), "rgba(15, 23, 42, 0.86)");

    let legacy = parse_chat_tts_overlay_style(r##"{"bgColor":"#101828","eventTintOpacity":18}"##);
    assert!(legacy.event_type_colors);
    assert!(!legacy.platform_row_colors);
    assert_eq!(legacy.platform_bg_twitch, "#1c1433");
    assert_eq!(legacy.event_color_positive, "#34d399");
    assert_eq!(legacy.event_color_actionable, "#f59e0b");
    assert_eq!(legacy.event_color_mod, "#ef4444");

    let disabled = parse_chat_tts_overlay_style(
        r##"{"eventTypeColors":false,"platformRowColors":true,"platformBgTwitch":"#221144"}"##,
    );
    assert!(!disabled.event_type_colors);
    assert!(disabled.platform_row_colors);
    assert_eq!(disabled.platform_bg_twitch, "#221144");
    let disabled_css = disabled.generate_css();
    assert!(disabled_css
        .contains(".msg.plat-twitch { background: rgba(34, 17, 68, 0.86) !important; }"));
    assert!(!disabled_css.contains(".msg.ev-positive"));

    let both = parse_chat_tts_overlay_style(
        r##"{
        "platformRowColors":true,
        "eventTypeColors":true,
        "showCardBorders":false,
        "eventColorPositive":"#ff0044"
    }"##,
    );
    let both_css = both.generate_css();
    let plat_idx = both_css.find(".msg.plat-twitch").expect("plat");
    let no_border_idx = both_css
        .find("border-color: transparent !important; box-shadow: none !important;")
        .expect("no border");
    let ev_idx = both_css.find(".msg.ev-positive").expect("ev");
    assert!(ev_idx > plat_idx);
    assert!(ev_idx > no_border_idx);
    assert!(!both_css.contains(".msg.plat-twitch.ev-positive"));
    assert!(
        both_css.contains(".msg.ev-positive { background: rgba(255, 0, 68, 0.94) !important; }")
    );
    assert!(!both_css.contains("border-left"));

    let mut by_plat = parse_chat_tts_overlay_style(
        r##"{
        "eventTypeColors":true,
        "eventColorsByPlatform":true,
        "eventColorPositive":"#34d399",
        "platformEventColors":{
            "twitch":{"positive":"#9146ff"},
            "youtube":{"actionable":"#ff000080"},
            "unknown":{"positive":"#123456"}
        }
    }"##,
    );
    assert!(by_plat.event_colors_by_platform);
    assert!(!by_plat.platform_event_colors.contains_key("unknown"));
    assert_eq!(
        by_plat.event_accent_for_platform("twitch", "follow"),
        Some("#9146ff".to_string())
    );
    assert_eq!(
        by_plat.event_accent_for_platform("youtube", "follow"),
        Some("#34d399".to_string())
    );
    assert_eq!(
        by_plat.event_accent_for_platform("youtube", "redemption"),
        Some("#ff000080".to_string())
    );

    let by_plat_css = by_plat.generate_css();
    assert!(by_plat_css.contains(
        ".msg.plat-twitch.ev-positive { background: rgba(145, 70, 255, 0.94) !important; }"
    ));
    assert!(by_plat_css.contains(
        ".msg.plat-youtube.ev-actionable { background: rgba(255, 0, 0, 0.47) !important; }"
    ));
    assert!(!by_plat_css.contains("border-left"));

    by_plat.platform_row_colors = true;
    by_plat.platform_bg_twitch = "#221144".to_string();
    let by_plat_with_bg_css = by_plat.generate_css();
    assert!(by_plat_with_bg_css.contains(
        ".msg.plat-twitch.ev-positive { background: rgba(145, 70, 255, 0.94) !important; }"
    ));

    by_plat.event_colors_by_platform = false;
    assert_eq!(
        by_plat.event_accent_for_platform("twitch", "follow"),
        Some("#34d399".to_string())
    );
}

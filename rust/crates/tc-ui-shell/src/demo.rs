//! Realistic demo-mode seeding for `TownCrier-rs.exe --demo` and visual previews.

use std::collections::BTreeMap;

use tc_remote::{
    Capabilities, GpuInfo, InfoResponse as RemoteInfoResponse, ModelState, MODEL_KIND_TTS,
    MODEL_STATUS_READY, STATE_READY,
};
use tc_ui_kit::ToastKind;

use crate::TownCrierApp;

/// Seeds realistic live stream state across all tabs and header indicators when `--demo` is enabled.
pub fn seed_demo_state(app: &mut TownCrierApp) {
    // Enable platform visibility & demo channel metadata in the in-memory session snapshot
    let _ = app.session.update_config(|c| {
        c.bot.enabled = true;
        c.logging.enabled = true;
        c.tts.enabled = true;
        c.remote.enabled = true;
        c.remote.endpoint_url = "http://192.168.86.125:8770".to_string();
        c.remote.fallback_to_local = true;
        c.websocket.overlay_style_json = serde_json::json!({
            "bgColor": "#0f172a",
            "nameColor": "#38bdf8",
            "textColor": "#f8fafc",
            "transColor": "#bae6fd",
            "showPlatformTag": true,
            "platformBadgeMode": "both",
            "showUserAvatars": true,
            "useUserNameColors": true,
            "platformNameColors": false,
            "platformRowColors": true,
            "platformBgTwitch": "#1c1433",
            "platformBgYouTube": "#2a1219",
            "platformBgKick": "#102418",
            "platformBgTikTok": "#11222d",
            "eventTypeColors": true,
            "eventColorPositive": "#14532d",
            "eventColorActionable": "#78350f",
            "eventColorMod": "#7f1d1d",
            "showStatusIcon": true
        })
        .to_string();

        for (plat, chan) in [
            ("twitch", "mrpoundsign"),
            ("youtube", "@MrPoundSign"),
            ("kick", "mrpoundsign"),
            ("tiktok", "@mrpoundsign"),
        ] {
            let entry = c.platforms.entry(plat.to_string()).or_default();
            entry.enabled = true;
            entry.ever_enabled = true;
            entry.account_name = chan.to_string();
        }
    });

    app.sync_all_from_config();

    // Seed individual views
    app.dashboard.seed_demo_data();
    app.viewers.seed_demo_data();
    app.logs.seed_demo_data(250);
    app.bot.seed_demo_data();

    // Seed connected header platform status indicators
    app.set_platform_status("twitch", "connected", "#mrpoundsign");
    app.set_platform_status("youtube", "connected", "Live Stream");
    app.set_platform_status("kick", "connecting", "Joining channel...");
    app.set_platform_status("tiktok", "disconnected", "Offline");

    // Seed healthy LAN GPU remote worker badge
    let mut models = BTreeMap::new();
    models.insert(
        "tts:kokoro".to_string(),
        ModelState {
            kind: MODEL_KIND_TTS.to_string(),
            id: "kokoro".to_string(),
            display_name: "Kokoro-82M".to_string(),
            status: MODEL_STATUS_READY.to_string(),
            progress_pct: 100,
            loaded: true,
            provider: "CUDA".to_string(),
            ..Default::default()
        },
    );
    app.set_remote_status(
        true,
        RemoteInfoResponse {
            state: STATE_READY.to_string(),
            version: "1.4.0".to_string(),
            provider: "CUDA".to_string(),
            capabilities: Capabilities {
                tts: true,
                stt: true,
                translate: true,
                llm: false,
            },
            gpu: Some(GpuInfo {
                name: "NVIDIA GeForce RTX 2070 SUPER".to_string(),
                vram_used_mb: 1536,
                vram_total_mb: 8192,
            }),
            models,
            ..Default::default()
        },
        String::new(),
    );

    app.volume_draft = 0.85;
    app.ui_ctx
        .set_status("Demo mode active — live sample data loaded across all tabs.");
    app.ui_ctx.push_toast(
        ToastKind::Info,
        "Demo mode loaded with sample chat, viewers, and bot actions.",
    );
}

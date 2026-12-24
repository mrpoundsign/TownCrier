use tc_config::{Config, ViewerConfig, OVERRIDE_MODE_OFF, OVERRIDE_MODE_ON};

use crate::event::{Event, EventKind};
use crate::naturalize::naturalize_username;
use crate::router::Router;

#[test]
fn naturalize_username_cases() {
    let cases = [
        ("xX_DarkKnight99_Xx", "Dark Knight 99"),
        ("Sn1perWolf_TV", "Sniper Wolf"),
        ("Player9482", "Player"),
        ("JohnDoe4829", "John Doe"),
        ("john_doe_4829", "john doe"),
        ("TTV-night-owl", "night owl"),
        ("DarkKnightTTV", "Dark Knight"),
        ("TTVDarkKnight", "Dark Knight"),
        ("Sh4d0w_YT", "Shadow"),
        ("CoolStreamer_Live", "Cool Streamer"),
        ("LiveWire", "Live Wire"),
        ("TTSPlayer", "TTS Player"),
        ("L33tG4m3r", "Leet Gamer"),
        ("SN1PER", "SNIPER"),
        ("123456", "123456"),
        ("xX", "xX"),
        ("_TV", "TV"),
        ("さくら", "さくら"),
        ("さくら_TV", "さくら"),
        ("김철수", "김철수"),
        ("@MrPoundSign", "Mr Pound Sign"),
        ("IgorB-x8u", "Igor B"),
        ("___", "___"),
        ("   ", ""),
    ];
    for (input, want) in cases {
        assert_eq!(naturalize_username(input), want, "input={input:?}");
    }
}

#[test]
fn router_naturalize_names_and_nickname_precedence() {
    let router = Router::new();
    let mut cfg = Config::default();
    cfg.global_chat_rules.speak_names = true;
    cfg.global_chat_rules.naturalize_names = true;

    let ev = Event {
        platform: "twitch".into(),
        user_id: "u-dk".into(),
        user_name: "xx_darkknight99_xx".into(),
        display_name: "xX_DarkKnight99_Xx".into(),
        kind: EventKind::Message,
        text: "hello chat".into(),
        ..Default::default()
    };

    let res = router.resolve(Some(&ev), Some(&cfg));
    assert_eq!(res.text, "Dark Knight 99 says: hello chat");

    router.reset_speaker();
    if let Some(tw) = cfg.platforms.get_mut("twitch") {
        tw.overrides.naturalize_names_mode = OVERRIDE_MODE_OFF.into();
    }
    let res_raw = router.resolve(Some(&ev), Some(&cfg));
    assert_eq!(res_raw.text, "xX_DarkKnight99_Xx says: hello chat");

    router.reset_speaker();
    if let Some(tw) = cfg.platforms.get_mut("twitch") {
        tw.overrides.naturalize_names_mode = OVERRIDE_MODE_ON.into();
    }
    cfg.viewers.insert(
        "twitch:u-dk".into(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "u-dk".into(),
            nickname: "DK_The_Legend".into(),
            ..Default::default()
        },
    );
    let res_nick = router.resolve(Some(&ev), Some(&cfg));
    assert_eq!(res_nick.text, "DK_The_Legend says: hello chat");
}

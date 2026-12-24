use crate::event::{
    normalize_hex_color, normalize_twitch_emote_url, shift_emote_spans, strip_ctcp_action,
    EmoteSpan, Event, EventKind,
};

#[test]
fn normalize_twitch_emote_url_cases() {
    let cases = [
        (
            "https://static-cdn.jtvnw.net/emoticons/v2/25/static/dark/1.0",
            "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0",
        ),
        (
            "  https://static-cdn.jtvnw.net/emoticons/v2/emotesv2_abc123/static/light/2.0  ",
            "https://static-cdn.jtvnw.net/emoticons/v2/emotesv2_abc123/default/light/2.0",
        ),
        (
            "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0",
            "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0",
        ),
        (
            "https://files.kick.com/emotes/12345/fullsize",
            "https://files.kick.com/emotes/12345/fullsize",
        ),
    ];

    for (input, want) in cases {
        assert_eq!(normalize_twitch_emote_url(input), want, "input={input:?}");
    }
}

#[test]
fn emote_span_image_url() {
    let span_fallback = EmoteSpan {
        id: "25".into(),
        name: "Kappa".into(),
        ..Default::default()
    };
    assert_eq!(
        span_fallback.image_url("twitch"),
        "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0"
    );

    let span_legacy = EmoteSpan {
        id: "25".into(),
        name: "Kappa".into(),
        url: "https://static-cdn.jtvnw.net/emoticons/v2/25/static/dark/1.0".into(),
        ..Default::default()
    };
    assert_eq!(
        span_legacy.image_url("twitch"),
        "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0"
    );

    let span_kick = EmoteSpan {
        id: "42".into(),
        name: "KEKW".into(),
        ..Default::default()
    };
    assert_eq!(
        span_kick.image_url("kick"),
        "https://files.kick.com/emotes/42/fullsize"
    );
}

#[test]
fn emote_span_cheermote_json_round_trip() {
    let orig = EmoteSpan {
        start: 6,
        end: 14,
        id: "cheermote:cheer".into(),
        name: "Cheer100".into(),
        owner_id: "1001".into(),
        url: "https://d3aqoihi2n8ty8.cloudfront.net/actions/cheer/dark/animated/100/2.gif".into(),
        bits: 100,
        color: "#9c3ee8".into(),
    };

    let raw = serde_json::to_string(&orig).expect("serialize");
    assert!(
        !raw.contains("1001") && !raw.contains("owner_id"),
        "expected owner_id to be omitted from JSON, got {raw}"
    );

    let decoded: EmoteSpan = serde_json::from_str(&raw).expect("deserialize");
    let mut want = orig;
    want.owner_id.clear();
    assert_eq!(decoded, want);
}

#[test]
fn is_paid_or_event_like_returns_false() {
    let like_ev = Event {
        kind: EventKind::Like,
        platform: "tiktok".into(),
        count: 25,
        amount: 25.0,
        currency: "likes".into(),
        ..Default::default()
    };
    assert!(!like_ev.is_paid_or_event());

    let cheer_ev = Event {
        kind: EventKind::Cheer,
        platform: "twitch".into(),
        amount: 100.0,
        ..Default::default()
    };
    assert!(cheer_ev.is_paid_or_event());

    let redemp_ev = Event {
        kind: EventKind::Redemption,
        platform: "twitch".into(),
        reward_title: "Hydrate".into(),
        ..Default::default()
    };
    assert!(redemp_ev.is_paid_or_event());
}

#[test]
fn normalize_hex_color_cases() {
    let cases = [
        ("#53FC18", "#53fc18"),
        ("  #9146ff  ", "#9146ff"),
        ("FF0033", "#ff0033"),
        ("#fff", ""),
        ("#GGGGGG", ""),
        ("#123456; background:red", ""),
        ("", ""),
    ];
    for (input, want) in cases {
        assert_eq!(normalize_hex_color(input), want, "input={input:?}");
    }
}

#[test]
fn strip_ctcp_action_and_shift_emote_spans() {
    let cases = [
        ("hello world", "hello world", false, 0usize),
        (
            "\x01ACTION says \"Hello everyone!\"\x01",
            "says \"Hello everyone!\"",
            true,
            8,
        ),
        ("\x01ACTION waves", "waves", true, 8),
        ("\x01ACTION \x01", "", true, 8),
    ];
    for (input, want_text, want_action, want_runes) in cases {
        let (got_text, got_action, got_runes) = strip_ctcp_action(input);
        assert_eq!(
            (got_text, got_action, got_runes),
            (want_text, want_action, want_runes),
            "input={input:?}"
        );
    }

    let spans = vec![
        EmoteSpan {
            start: 0,
            end: 7,
            name: "bad".into(),
            ..Default::default()
        },
        EmoteSpan {
            start: 8,
            end: 13,
            id: "25".into(),
            name: "Kappa".into(),
            ..Default::default()
        },
        EmoteSpan {
            start: 14,
            end: 25,
            name: "out-of-bounds".into(),
            ..Default::default()
        },
    ];
    let shifted = shift_emote_spans(&spans, -8, Some(10));
    assert_eq!(shifted.len(), 1);
    assert_eq!(shifted[0].start, 0);
    assert_eq!(shifted[0].end, 5);
    assert_eq!(shifted[0].id, "25");
}

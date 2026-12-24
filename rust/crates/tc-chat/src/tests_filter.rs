use chrono::{Duration, TimeZone, Utc};

use crate::badwords::{default_bad_words, effective_blocked_words};
use crate::copypasta::CopypastaFilter;
use crate::event::{EmoteSpan, Event};
use crate::filter::{
    has_visible_text, strip_emote_spans, strip_twitch_emote_prefix, SanitizeOptions, Sanitizer,
};
use crate::router::resolve_spoken_name;

#[test]
fn sanitize_emotes() {
    let s = Sanitizer::new(300);
    let text = "Hello Kappa world";
    let spans = [EmoteSpan {
        start: 6,
        end: 11,
        id: "25".into(),
        name: "Kappa".into(),
        ..Default::default()
    }];

    assert_eq!(s.sanitize(text, &spans, false, &[]), "Hello world");
    assert_eq!(s.sanitize(text, &spans, true, &[]), "Hello Kappa world");
}

#[test]
fn sanitize_pure_emotes() {
    let s = Sanitizer::new(300);
    let text = "Kappa Kappa";
    let spans = [
        EmoteSpan {
            start: 0,
            end: 5,
            id: "25".into(),
            name: "Kappa".into(),
            ..Default::default()
        },
        EmoteSpan {
            start: 6,
            end: 11,
            id: "25".into(),
            name: "Kappa".into(),
            ..Default::default()
        },
    ];
    assert_eq!(s.sanitize(text, &spans, false, &[]), "");
}

#[test]
fn sanitize_emotes_with_unicode() {
    let s = Sanitizer::new(300);
    let text = "👋 Hello Kappa ✨";
    let spans = [EmoteSpan {
        start: 8,
        end: 13,
        id: "25".into(),
        name: "Kappa".into(),
        ..Default::default()
    }];

    assert_eq!(strip_emote_spans(text, &spans), "👋 Hello  ✨");
    assert_eq!(s.sanitize(text, &spans, false, &[]), "Hello");
    assert_eq!(s.sanitize(text, &spans, true, &[]), "👋 Hello Kappa ✨");
}

#[test]
fn sanitize_urls() {
    let s = Sanitizer::new(300);
    let cases = [
        (
            "Check this out https://twitch.tv/example it is cool",
            "Check this out link it is cool",
        ),
        ("Visit www.example.com for info", "Visit link for info"),
        (
            "Multiple http://foo.com and https://bar.org links",
            "Multiple link and link links",
        ),
    ];
    for (input, want) in cases {
        assert_eq!(s.sanitize(input, &[], false, &[]), want);
    }
}

#[test]
fn sanitize_spam() {
    let s = Sanitizer::new(300);
    let cases = [
        ("What is this????", "What is this?"),
        ("Wait WHAT!?!?!?", "Wait WHAT?!"),
        ("Hello.....", "Hello…"),
        (
            "hahahahah wwwwwww that was funny",
            "hahahahah w that was funny",
        ),
        ("looooooooool so coolllllll", "lool so cooll"),
    ];
    for (input, want) in cases {
        assert_eq!(s.sanitize(input, &[], false, &[]), want);
    }
}

#[test]
fn sanitize_blocklist() {
    let s = Sanitizer::new(300);
    let blocked = vec!["badword".into(), "curse".into()];
    assert_eq!(
        s.sanitize(
            "This contains badword and CuRsE words!",
            &[],
            false,
            &blocked
        ),
        "This contains *** and *** words!"
    );
}

#[test]
fn sanitize_truncation() {
    let s = Sanitizer::new(20);
    let long_text = "a".repeat(30);
    let got = s.sanitize(&long_text, &[], false, &[]);
    assert!(
        got.ends_with('…') || got.chars().count() <= 20,
        "got={got:?}"
    );

    let diverse = "abcdefghijklmnopqrstuvwxyz1234567890";
    assert_eq!(
        s.sanitize(diverse, &[], false, &[]),
        "abcdefghijklmnopqrst…"
    );
}

#[test]
fn default_bad_words_and_effective_blocked_words() {
    let defaults = default_bad_words();
    assert!(
        defaults.len() >= 50,
        "expected >= 50 default bad words, got {}",
        defaults.len()
    );

    let s = Sanitizer::new(300);
    let custom = vec!["spoilerword".to_string()];
    let effective = effective_blocked_words(true, &custom);
    assert_eq!(
        s.sanitize(
            "What the fuck is spoilerword in Scunthorpe class?",
            &[],
            false,
            &effective
        ),
        "What the *** is *** in Scunthorpe class?"
    );

    let custom_only = effective_blocked_words(false, &custom);
    assert_eq!(
        s.sanitize("What the fuck is spoilerword?", &[], false, &custom_only),
        "What the fuck is ***?"
    );
}

#[test]
fn sanitize_duplicate_words() {
    let s = Sanitizer::new(300);
    let cases = [
        ("what what what what", 2, "what what"),
        ("what, what, what, what!", 2, "what, what!"),
        ("No NO no No no NO!", 2, "No NO!"),
        ("stop stop stop stop", 1, "stop"),
        ("what what what what", 0, "what what what what"),
        ("it is what it is", 2, "it is what it is"),
    ];
    for (input, max_dup, want) in cases {
        let got = s.sanitize_with_options(
            input,
            &SanitizeOptions {
                speak_emotes: true,
                deduplicate_emotes: false,
                max_duplicate_words: max_dup,
                ..Default::default()
            },
        );
        assert_eq!(got, want, "input={input:?} max_dup={max_dup}");
    }
}

#[test]
fn sanitize_emote_and_emoji_deduplication() {
    let s = Sanitizer::new(300);
    let spans = [
        EmoteSpan {
            start: 0,
            end: 5,
            id: "25".into(),
            name: "Kappa".into(),
            ..Default::default()
        },
        EmoteSpan {
            start: 6,
            end: 11,
            id: "25".into(),
            name: "Kappa".into(),
            ..Default::default()
        },
        EmoteSpan {
            start: 12,
            end: 17,
            id: "25".into(),
            name: "Kappa".into(),
            ..Default::default()
        },
        EmoteSpan {
            start: 18,
            end: 23,
            id: "25".into(),
            name: "Kappa".into(),
            ..Default::default()
        },
    ];

    assert_eq!(
        s.sanitize("Kappa Kappa Kappa Kappa", &spans, true, &[]),
        "Kappa"
    );
    assert_eq!(s.sanitize("😂😂😂😂😂😂", &[], true, &[]), "😂");
    assert_eq!(s.sanitize("😂🔥😂🔥😂🔥", &[], true, &[]), "😂🔥");
    assert_eq!(
        s.sanitize("Hello 😂😂😂 how are you 😂😂😂", &[], true, &[]),
        "Hello 😂 how are you"
    );
    assert_eq!(
        s.sanitize("Hello 😂! Good to see you 😂!", &[], true, &[]),
        "Hello 😂! Good to see you 😂!"
    );

    let mixed_spans = [
        EmoteSpan {
            start: 0,
            end: 5,
            id: "25".into(),
            name: "Kappa".into(),
            ..Default::default()
        },
        EmoteSpan {
            start: 9,
            end: 14,
            id: "25".into(),
            name: "Kappa".into(),
            ..Default::default()
        },
    ];
    assert_eq!(
        s.sanitize("Kappa 😂 Kappa 😂", &mixed_spans, true, &[]),
        "Kappa 😂"
    );
}

#[test]
fn sanitize_zalgo_and_international_text() {
    let s = Sanitizer::new(300);
    let zalgo_input = "\u{0300}\u{0301}H\u{0300}\u{0301}\u{0302}\u{0303}\u{0304}\u{0305}e\u{0310}\u{0311}\u{0312}\u{0313}\u{0314}llo";
    let got_zalgo = s.sanitize_with_options(
        zalgo_input,
        &SanitizeOptions {
            strip_zalgo: true,
            ..Default::default()
        },
    );
    assert_eq!(got_zalgo, "H\u{0300}\u{0301}e\u{0310}\u{0311}llo");

    let intl = "Ti\u{0065}\u{0302}\u{0301}ng Vi\u{0065}\u{0323}\u{0302}t, Café, Español, Über";
    let got_intl = s.sanitize_with_options(
        intl,
        &SanitizeOptions {
            strip_zalgo: true,
            strip_ascii_art: true,
            ..Default::default()
        },
    );
    assert_eq!(got_intl, intl);
}

#[test]
fn sanitize_braille_and_ascii_art() {
    let s = Sanitizer::new(300);
    let braille = "⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿";
    assert_eq!(s.sanitize(braille, &[], false, &[]), "");

    let box_art = "┌──────────┐ █ Hello stream █ └──────────┘";
    assert_eq!(s.sanitize(box_art, &[], false, &[]), "Hello stream");

    let symbol_flood = r"/\_/\_/\_/\_/\_/\_/\_/\_/\_/\";
    assert_eq!(s.sanitize(symbol_flood, &[], false, &[]), "");

    let normal = "Wait really?! That was awesome!";
    assert_eq!(s.sanitize(normal, &[], false, &[]), normal);
}

#[test]
fn copypasta_filter() {
    let f = CopypastaFilter::new();
    let base = Utc.with_ymd_and_hms(2026, 11, 10, 12, 0, 0).unwrap();
    let window = Duration::seconds(30);

    for i in 0..5 {
        assert!(!f.is_duplicate("twitch", "GGs!", window, base + Duration::seconds(i)));
        assert!(!f.is_duplicate("twitch", "let's go", window, base + Duration::seconds(i)));
    }

    let pasta = "I saw the streamer at the grocery store yesterday and he told me to subscribe!";
    assert!(!f.is_duplicate("twitch", pasta, window, base));

    let variant =
        "i SAW the streamer at the grocery store yesterday, and he told me to SUBSCRIBE!!!";
    assert!(f.is_duplicate("twitch", variant, window, base + Duration::seconds(10)));
    assert!(!f.is_duplicate("youtube", pasta, window, base + Duration::seconds(12)));
    assert!(!f.is_duplicate("twitch", pasta, window, base + Duration::seconds(45)));
}

#[test]
fn sanitize_pause_punctuation_and_idempotency() {
    let s = Sanitizer::new(300);
    let cases = [
        ("all...blah", "all…blah"),
        ("all..blah", "all…blah"),
        ("all... blah", "all… blah"),
        ("Hello……", "Hello…"),
        ("Hello...…...", "Hello…"),
        ("Wait——what", "Wait—what"),
        ("Wait----what", "Wait--what"),
        ("3.14 and Mr. Smith", "3.14 and Mr. Smith"),
        ("well-known", "well-known"),
        ("what… what… what…", "what… what…"),
    ];
    for (input, want) in cases {
        let first = s.sanitize(input, &[], false, &[]);
        assert_eq!(first, want, "input={input:?}");
        let second = s.sanitize(&first, &[], false, &[]);
        assert_eq!(second, first, "not idempotent for {input:?}");
    }
}

#[test]
fn has_visible_text_and_spoken_name_fallback() {
    let cases = [
        ("", false),
        ("   \t\n", false),
        ("\u{FE0F}", false),
        ("\u{200B}\u{FE0F}", false),
        ("\u{3164}", false),
        ("\u{2800}", false),
        ("neukenleven", true),
        ("Sarah ✨", true),
        ("Νίκος", true),
        ("😎", true),
    ];
    for (input, want) in cases {
        assert_eq!(has_visible_text(input), want, "input={input:?}");
    }

    let got_name = resolve_spoken_name(
        &Event {
            platform: "tiktok".into(),
            user_name: "neukenleven".into(),
            display_name: "\u{FE0F}".into(),
            ..Default::default()
        },
        None,
    );
    assert_eq!(got_name, "neukenleven");
}

#[test]
fn strip_twitch_emote_prefix_cases() {
    let cases = [
        ("mrpouEnhance", "1001", "Enhance"),
        ("mrpouBigBrain", "1001", "Big Brain"),
        ("lirikHYPE", "2002", "HYPE"),
        ("mrpouGG", "1001", "GG"),
        ("ab3cWave", "3003", "Wave"),
        ("mrpouEnhance_HF", "1001", "Enhance"),
        ("mrpouBigBrain_BW", "1001", "Big Brain"),
        ("mrpouHype2025", "1001", "Hype"),
        ("mrpouHype2", "1001", "Hype 2"),
        ("Kappa", "", "Kappa"),
        ("mrpou1", "", "mrpou1"),
        ("cmonBruh", "0", "cmonBruh"),
        ("bleedPurple", "0", "bleedPurple"),
        ("customGlobalTest", "0", "customGlobalTest"),
        ("mrpouEnhance", "12345", "Enhance"),
        ("cmonBruh", "12345", "Bruh"),
        ("cmonBruh", "", "cmonBruh"),
        ("bleedPurple", "", "bleedPurple"),
        ("pastaThat", "", "pastaThat"),
        ("twitchRaid", "", "twitchRaid"),
        ("", "", ""),
    ];
    for (emote, owner, want) in cases {
        assert_eq!(
            strip_twitch_emote_prefix(emote, owner),
            want,
            "emote={emote:?} owner={owner:?}"
        );
    }
}

#[test]
fn sanitize_twitch_emote_prefix_stripping() {
    let s = Sanitizer::new(300);

    let msg = "Hey mrpouBigBrain mrpouBigBrain! Cool otherBigBrain!";
    let spans = vec![
        EmoteSpan {
            start: 4,
            end: 17,
            id: "e1".into(),
            name: "mrpouBigBrain".into(),
            owner_id: "1001".into(),
            ..Default::default()
        },
        EmoteSpan {
            start: 18,
            end: 31,
            id: "e1".into(),
            name: "mrpouBigBrain".into(),
            owner_id: "1001".into(),
            ..Default::default()
        },
        EmoteSpan {
            start: 38,
            end: 51,
            id: "e2".into(),
            name: "otherBigBrain".into(),
            owner_id: "2002".into(),
            ..Default::default()
        },
    ];
    assert_eq!(
        s.sanitize_with_options(
            msg,
            &SanitizeOptions {
                platform: "twitch".into(),
                emote_spans: spans,
                speak_emotes: true,
                deduplicate_emotes: true,
                strip_emote_prefixes: true,
                max_duplicate_words: 2,
                ..Default::default()
            }
        ),
        "Hey Big Brain! Cool Big Brain!"
    );

    let msg_repeat = "mrpouEnhance mrpouEnhance";
    let spans_repeat = vec![
        EmoteSpan {
            start: 0,
            end: 12,
            id: "e1".into(),
            name: "mrpouEnhance".into(),
            owner_id: "1001".into(),
            ..Default::default()
        },
        EmoteSpan {
            start: 13,
            end: 25,
            id: "e1".into(),
            name: "mrpouEnhance".into(),
            owner_id: "1001".into(),
            ..Default::default()
        },
    ];
    assert_eq!(
        s.sanitize_with_options(
            msg_repeat,
            &SanitizeOptions {
                platform: "twitch".into(),
                emote_spans: spans_repeat,
                speak_emotes: true,
                deduplicate_emotes: false,
                strip_emote_prefixes: true,
                ..Default::default()
            }
        ),
        "Enhance Enhance"
    );

    let msg_cheer = "mrpou100 mrpouEnhance";
    let spans_cheer = vec![
        EmoteSpan {
            start: 0,
            end: 8,
            id: "cheermote:mrpou".into(),
            name: "mrpou100".into(),
            bits: 100,
            ..Default::default()
        },
        EmoteSpan {
            start: 9,
            end: 21,
            id: "e1".into(),
            name: "mrpouEnhance".into(),
            owner_id: "1001".into(),
            ..Default::default()
        },
    ];
    assert_eq!(
        s.sanitize_with_options(
            msg_cheer,
            &SanitizeOptions {
                platform: "twitch".into(),
                emote_spans: spans_cheer,
                speak_emotes: true,
                deduplicate_emotes: true,
                strip_emote_prefixes: true,
                ..Default::default()
            }
        ),
        "mrpou100 Enhance"
    );

    let msg_cheer_dup = "Cheer100 hi Cheer100 Cheer100";
    let spans_cheer_dup = vec![
        EmoteSpan {
            start: 0,
            end: 8,
            id: "cheermote:cheer".into(),
            name: "Cheer100".into(),
            bits: 100,
            ..Default::default()
        },
        EmoteSpan {
            start: 12,
            end: 20,
            id: "cheermote:cheer".into(),
            name: "Cheer100".into(),
            bits: 100,
            ..Default::default()
        },
        EmoteSpan {
            start: 21,
            end: 29,
            id: "cheermote:cheer".into(),
            name: "Cheer100".into(),
            bits: 100,
            ..Default::default()
        },
    ];
    assert_eq!(
        s.sanitize_with_options(
            msg_cheer_dup,
            &SanitizeOptions {
                platform: "twitch".into(),
                emote_spans: spans_cheer_dup,
                speak_emotes: true,
                deduplicate_emotes: true,
                strip_emote_prefixes: true,
                max_duplicate_words: 2,
                ..Default::default()
            }
        ),
        "Cheer100 hi"
    );

    let msg_kick = "catJAM monkaS pepeLaugh";
    let spans_kick = vec![
        EmoteSpan {
            start: 0,
            end: 6,
            id: "1".into(),
            name: "catJAM".into(),
            ..Default::default()
        },
        EmoteSpan {
            start: 7,
            end: 13,
            id: "2".into(),
            name: "monkaS".into(),
            ..Default::default()
        },
        EmoteSpan {
            start: 14,
            end: 23,
            id: "3".into(),
            name: "pepeLaugh".into(),
            ..Default::default()
        },
    ];
    assert_eq!(
        s.sanitize_with_options(
            msg_kick,
            &SanitizeOptions {
                platform: "kick".into(),
                emote_spans: spans_kick,
                speak_emotes: true,
                deduplicate_emotes: true,
                strip_emote_prefixes: true,
                ..Default::default()
            }
        ),
        msg_kick
    );

    let single_span = [EmoteSpan {
        start: 3,
        end: 15,
        id: "e1".into(),
        name: "mrpouEnhance".into(),
        owner_id: "1001".into(),
        ..Default::default()
    }];
    assert_eq!(
        s.sanitize("Hi mrpouEnhance!", &single_span, false, &[]),
        "Hi !"
    );
    assert_eq!(
        s.sanitize_with_options(
            "Hi mrpouEnhance!",
            &SanitizeOptions {
                platform: "twitch".into(),
                emote_spans: single_span.to_vec(),
                speak_emotes: false,
                strip_emote_prefixes: true,
                ..Default::default()
            }
        ),
        "Hi !"
    );
}

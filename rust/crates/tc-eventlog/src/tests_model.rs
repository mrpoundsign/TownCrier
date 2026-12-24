use tc_config::LiveLogPreset;

use crate::{
    entry_matches_filter, filter_from_preset, Entry, EventOutcome, OutcomeFilterMode, QueryFilter,
    QuerySummary,
};

#[test]
fn query_summary_add_entry_and_clone() {
    let mut s = QuerySummary::default();

    // 1. Regular chat message, moderation event, and STT entry should be ignored
    s.add_entry(&Entry {
        kind: "message".into(),
        amount: 50.0,
        ..Default::default()
    });
    s.add_entry(&Entry {
        kind: "moderation".into(),
        amount: 10.0,
        ..Default::default()
    });
    s.add_entry(&Entry {
        kind: "stt".into(),
        amount: 25.0,
        ..Default::default()
    });
    assert_eq!(s.total_subs, 0);
    assert_eq!(s.total_bits, 0.0);
    assert_eq!(s.total_raids, 0);

    // 2. Add various alert types
    s.add_entry(&Entry {
        kind: "sub".into(),
        platform: "twitch".into(),
        ..Default::default()
    });
    s.add_entry(&Entry {
        kind: "resub".into(),
        platform: "twitch".into(),
        ..Default::default()
    });
    s.add_entry(&Entry {
        kind: "gift_sub".into(),
        platform: "twitch".into(),
        count: 5,
        ..Default::default()
    });
    s.add_entry(&Entry {
        kind: "cheer".into(),
        platform: "twitch".into(),
        amount: 250.0,
        ..Default::default()
    });
    s.add_entry(&Entry {
        kind: "gift".into(),
        platform: "kick".into(),
        amount: 100.0,
        ..Default::default()
    });
    s.add_entry(&Entry {
        kind: "gift".into(),
        platform: "tiktok".into(),
        amount: 50.0,
        ..Default::default()
    });
    s.add_entry(&Entry {
        kind: "super_chat".into(),
        platform: "youtube".into(),
        amount: 25.0,
        currency: "USD".into(),
        ..Default::default()
    });
    s.add_entry(&Entry {
        kind: "superchat".into(),
        platform: "youtube".into(),
        amount: 10.0,
        currency: "EUR".into(),
        ..Default::default()
    });
    s.add_entry(&Entry {
        kind: "raid".into(),
        platform: "twitch".into(),
        count: 42,
        ..Default::default()
    });
    s.add_entry(&Entry {
        kind: "follow".into(),
        platform: "twitch".into(),
        ..Default::default()
    });
    s.add_entry(&Entry {
        kind: "redemption".into(),
        platform: "twitch".into(),
        ..Default::default()
    });

    assert_eq!(s.total_subs, 2);
    assert_eq!(s.total_gift_subs, 5);
    assert_eq!(s.total_bits, 250.0);
    assert_eq!(s.total_kicks, 100.0);
    assert_eq!(s.total_diamonds, 50.0);
    assert_eq!(s.super_chat_by_curr.get("USD").copied(), Some(25.0));
    assert_eq!(s.super_chat_by_curr.get("EUR").copied(), Some(10.0));
    assert_eq!(s.total_raids, 1);
    assert_eq!(s.total_raid_viewers, 42);
    assert_eq!(s.total_follows, 1);
    assert_eq!(s.total_redemptions, 1);

    // 3. Clone independence
    let mut cloned = s.clone();
    cloned.super_chat_by_curr.insert("USD".into(), 999.0);
    cloned.total_subs = 100;

    assert_eq!(s.super_chat_by_curr.get("USD").copied(), Some(25.0));
    assert_eq!(s.total_subs, 2);
}

#[test]
fn query_summary_gift_currency_guard() {
    let mut s = QuerySummary::default();

    // TikTok gift (by platform or currency) increments total_diamonds
    s.add_entry(&Entry {
        kind: "gift".into(),
        platform: "tiktok".into(),
        amount: 25.0,
        ..Default::default()
    });
    s.accumulate_row("gift", "other", "DIAMONDS", 1, 15.0, 1);
    s.accumulate_row("gift", "other", "diamond", 1, 10.0, 1);

    // Kick and YouTube gifts increment their respective totals
    s.accumulate_row("gift", "kick", "KICKS", 1, 100.0, 1);
    s.accumulate_row("gift", "youtube", "JEWELS", 1, 30.0, 1);
    s.accumulate_row("gift", "other", "jewel", 1, 12.0, 1);

    // Unknown / Twitch gift must NOT fall through into total_diamonds
    s.add_entry(&Entry {
        kind: "gift".into(),
        platform: "twitch".into(),
        amount: 500.0,
        currency: "USD".into(),
        ..Default::default()
    });
    s.accumulate_row("gift", "unknown", "", 1, 999.0, 999);

    assert_eq!(s.total_diamonds, 50.0);
    assert_eq!(s.total_kicks, 100.0);
    assert_eq!(s.total_jewels, 42.0);
}

#[test]
fn filter_from_preset_matches_current_ui_labels() {
    let event_cases = [
        ("All Types", ""),
        ("Chat Only", "chat"),
        ("Alerts Only", "alerts"),
        ("Follows", "follow"),
        ("Subscriptions", "sub"),
        ("Cheers / Gifts", "cheer"),
        ("Raids / Hosts", "raid"),
        ("Redemptions", "redemption"),
        ("Moderation", "moderation"),
        ("Voice (STT)", "stt"),
        // Legacy labels from older app versions.
        ("Chat Messages Only", "chat"),
        ("Stream Alerts & Paid Only", "alerts"),
        ("Subs & Giftsubs", "sub"),
        ("Cheers / Super Chats / Gifts", "cheer"),
        ("Raids", "raid"),
        ("Channel Point Redemptions", "redemption"),
        ("Moderation Actions", "moderation"),
        ("chat", "chat"),
        ("alerts", "alerts"),
    ];
    for (label, want) in event_cases {
        let f = filter_from_preset(
            &LiveLogPreset {
                event_type: label.into(),
                ..Default::default()
            },
            0,
            &[],
            50,
        );
        assert_eq!(f.kind_filter, want, "EventType {label:?}");
    }

    let outcome_cases = [
        ("All Statuses", OutcomeFilterMode::All),
        ("Spoken Only", OutcomeFilterMode::SpokenOnly),
        (
            "Passed Filters (Spoken + Queue-Dropped)",
            OutcomeFilterMode::PassedFilters,
        ),
        (
            "Dropped in Queue (Stale / Panic / Mod / Skip)",
            OutcomeFilterMode::DroppedQueue,
        ),
        (
            "Filtered Out (Bot / Read Rules / Blocked)",
            OutcomeFilterMode::FilteredOut,
        ),
        ("Moderation Actions", OutcomeFilterMode::Moderation),
        // Legacy labels from older app versions.
        (
            "Passed Filters (Spoken + Queued)",
            OutcomeFilterMode::PassedFilters,
        ),
        (
            "Dropped in Queue (Stale / Panic / Skipped)",
            OutcomeFilterMode::DroppedQueue,
        ),
        (
            "Filtered Out (Bots / Rules / Thresholds)",
            OutcomeFilterMode::FilteredOut,
        ),
        ("All Events", OutcomeFilterMode::All),
        ("spoken_only", OutcomeFilterMode::SpokenOnly),
    ];
    for (label, want) in outcome_cases {
        let f = filter_from_preset(
            &LiveLogPreset {
                outcome: label.into(),
                ..Default::default()
            },
            0,
            &[],
            50,
        );
        assert_eq!(f.outcome_mode, want, "Outcome {label:?}");
    }

    // End-to-end: an "Alerts Only" preset must match alerts and reject plain chat.
    let alerts = filter_from_preset(
        &LiveLogPreset {
            event_type: "Alerts Only".into(),
            ..Default::default()
        },
        0,
        &[],
        50,
    );
    assert!(entry_matches_filter(
        &Entry {
            kind: "redemption".into(),
            ..Default::default()
        },
        &alerts
    ));
    assert!(entry_matches_filter(
        &Entry {
            kind: "raid".into(),
            ..Default::default()
        },
        &alerts
    ));
    assert!(!entry_matches_filter(
        &Entry {
            kind: "message".into(),
            ..Default::default()
        },
        &alerts
    ));
    assert!(!entry_matches_filter(
        &Entry {
            kind: "stt".into(),
            outcome: EventOutcome::Stt,
            ..Default::default()
        },
        &alerts
    ));

    // ShowSTT preset mapping & filtering
    let stt_opt = filter_from_preset(
        &LiveLogPreset {
            event_type: "All Types".into(),
            platform: "Twitch".into(),
            show_stt: true,
            ..Default::default()
        },
        0,
        &[],
        50,
    );
    assert!(stt_opt.show_stt);
    let stt_entry = Entry {
        kind: "stt".into(),
        platform: "stt".into(),
        outcome: EventOutcome::Stt,
        raw_text: "testing mic".into(),
        ..Default::default()
    };
    assert!(entry_matches_filter(&stt_entry, &stt_opt));
    assert!(!entry_matches_filter(
        &stt_entry,
        &filter_from_preset(
            &LiveLogPreset {
                event_type: "All Types".into(),
                ..Default::default()
            },
            0,
            &[],
            50,
        )
    ));
    let stt_only = filter_from_preset(
        &LiveLogPreset {
            event_type: "Voice (STT)".into(),
            platform: "Twitch".into(),
            show_stt: false,
            ..Default::default()
        },
        0,
        &[],
        50,
    );
    assert!(entry_matches_filter(&stt_entry, &stt_only));
    assert!(!entry_matches_filter(
        &Entry {
            kind: "message".into(),
            platform: "twitch".into(),
            ..Default::default()
        },
        &stt_only
    ));
}

#[test]
fn entry_matches_filter_excluded_users_platform_aware() {
    let f = QueryFilter {
        hide_bots: true,
        excluded_users: vec!["twitch:sery_bot".into(), "globalbot".into()],
        ..Default::default()
    };
    assert!(!entry_matches_filter(
        &Entry {
            platform: "twitch".into(),
            user_name: "sery_bot".into(),
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        &f
    ));
    assert!(entry_matches_filter(
        &Entry {
            platform: "youtube".into(),
            user_name: "sery_bot".into(),
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        &f
    ));
    assert!(!entry_matches_filter(
        &Entry {
            platform: "kick".into(),
            user_name: "GlobalBot".into(),
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        &f
    ));
}

use std::fs;
use std::path::Path;

use tc_chat::{Event, EventKind};
use tc_config::{Config, ViewerAccount, ViewerConfig};

use crate::{
    excluded_user_names, format_custom_bot_entry, is_broadcaster, parse_custom_bot_entry,
    should_ignore_broadcaster, Matcher, MAX_KNOWN_BOTS_BYTES,
};

#[test]
fn matcher_known_bots() {
    let m = Matcher::new().expect("failed to create matcher");
    let mut cfg = Config::default();

    // Nightbot is in known_bots.json
    let event = Event {
        platform: "twitch".to_string(),
        user_name: "nightbot".to_string(),
        ..Default::default()
    };

    assert!(
        m.should_ignore(&event, &cfg),
        "expected Nightbot to be ignored"
    );

    // Disable ignore_known_bots
    cfg.bots.ignore_known_bots = false;
    assert!(
        !m.should_ignore(&event, &cfg),
        "expected Nightbot not to be ignored when ignore_known_bots is false"
    );
}

#[test]
fn matcher_bot_signal() {
    let m = Matcher::new().expect("failed to create matcher");
    let cfg = Config::default();
    let event = Event {
        platform: "twitch".to_string(),
        user_name: "streamer".to_string(),
        is_bot_signal: true,
        ..Default::default()
    };

    assert!(
        m.should_ignore(&event, &cfg),
        "expected event with is_bot_signal to be ignored"
    );
}

#[test]
fn matcher_viewer_overrides() {
    let m = Matcher::new().expect("failed to create matcher");
    let mut cfg = Config::default();

    // Regular user ignored explicitly
    cfg.viewers.insert(
        "twitch:1234".to_string(),
        ViewerConfig {
            platform: "twitch".to_string(),
            user_id: "1234".to_string(),
            ignored: true,
            ..Default::default()
        },
    );

    let event_user = Event {
        platform: "twitch".to_string(),
        user_id: "1234".to_string(),
        user_name: "friendly_viewer".to_string(),
        ..Default::default()
    };
    assert!(
        m.should_ignore(&event_user, &cfg),
        "expected user with ignored=true to be ignored"
    );

    // Known bot explicitly allowed
    cfg.viewers.insert(
        "twitch:nightbot_id".to_string(),
        ViewerConfig {
            platform: "twitch".to_string(),
            user_id: "nightbot_id".to_string(),
            allowed: true,
            ..Default::default()
        },
    );

    let event_bot = Event {
        platform: "twitch".to_string(),
        user_id: "nightbot_id".to_string(),
        user_name: "nightbot".to_string(),
        ..Default::default()
    };
    assert!(
        !m.should_ignore(&event_bot, &cfg),
        "expected bot with allowed=true NOT to be ignored"
    );

    // Case-insensitive matching tests
    cfg.viewers.insert(
        "twitch:badactor".to_string(),
        ViewerConfig {
            platform: "twitch".to_string(),
            user_id: "BadActor".to_string(),
            ignored: true,
            ..Default::default()
        },
    );

    let event_case = Event {
        platform: "twitch".to_string(),
        user_id: String::new(),
        user_name: "badactor".to_string(),
        ..Default::default()
    };
    assert!(
        m.should_ignore(&event_case, &cfg),
        "expected lowercase username matching BadActor to be ignored"
    );

    let event_case_upper = Event {
        platform: "TWITCH".to_string(),
        user_id: "BADACTOR".to_string(),
        user_name: "BADACTOR".to_string(),
        ..Default::default()
    };
    assert!(
        m.should_ignore(&event_case_upper, &cfg),
        "expected uppercase username matching BadActor to be ignored"
    );
}

#[test]
fn matcher_add_remove_bot() {
    let m = Matcher::new().expect("failed to create matcher");

    assert!(
        !m.is_known_bot("custom_bot"),
        "expected custom_bot to not be in known bots initially"
    );

    m.add_bot("custom_bot");
    assert!(
        m.is_known_bot("custom_bot"),
        "expected custom_bot to be recognized after add_bot"
    );

    m.remove_bot("custom_bot");
    assert!(
        !m.is_known_bot("custom_bot"),
        "expected custom_bot to be removed after remove_bot"
    );
}

#[test]
fn is_broadcaster_and_should_ignore_broadcaster() {
    let mut cfg = Config::default();
    if let Some(tw) = cfg.platforms.get_mut("twitch") {
        tw.account_name = "StreamerJane".to_string();
    } else {
        panic!("default config missing twitch platform");
    }

    // Default ignore_broadcaster is false -> never ignored
    let ev_by_role = Event {
        platform: "twitch".to_string(),
        user_name: "someone_else".to_string(),
        roles: vec!["broadcaster".to_string()],
        kind: EventKind::Message,
        ..Default::default()
    };
    assert!(
        is_broadcaster(&ev_by_role, Some(&cfg)),
        "expected broadcaster role to match is_broadcaster"
    );
    assert!(
        !should_ignore_broadcaster(&ev_by_role, &cfg),
        "expected should_ignore_broadcaster=false when cfg.bots.ignore_broadcaster is false"
    );

    cfg.bots.ignore_broadcaster = true;

    for role in ["broadcaster", "owner", "streamer", "host"] {
        let ev = Event {
            platform: "twitch".to_string(),
            user_name: "viewer1".to_string(),
            roles: vec![role.to_string()],
            kind: EventKind::Message,
            ..Default::default()
        };
        assert!(
            should_ignore_broadcaster(&ev, &cfg),
            "expected role {role:?} to be ignored when ignore_broadcaster is true"
        );
    }

    // account_name match (case-insensitive, with or without '@')
    let ev_by_account = Event {
        platform: "twitch".to_string(),
        user_name: "@streamerjane".to_string(),
        kind: EventKind::Message,
        ..Default::default()
    };
    assert!(
        should_ignore_broadcaster(&ev_by_account, &cfg),
        "expected account_name match with @ prefix to be ignored"
    );

    // event.channel fallback match
    let ev_by_channel = Event {
        platform: "youtube".to_string(),
        channel: "@MyChannel".to_string(),
        user_name: "mychannel".to_string(),
        kind: EventKind::Message,
        ..Default::default()
    };
    assert!(
        should_ignore_broadcaster(&ev_by_channel, &cfg),
        "expected event.channel match to be ignored"
    );

    // Non-message events (e.g. redemption/sub) must not be ignored
    let ev_sub = Event {
        platform: "twitch".to_string(),
        user_name: "StreamerJane".to_string(),
        roles: vec!["broadcaster".to_string()],
        kind: EventKind::Sub,
        ..Default::default()
    };
    assert!(
        !should_ignore_broadcaster(&ev_sub, &cfg),
        "expected non-message broadcaster event not to be ignored"
    );

    // Viewer table allowed=true overrides ignore_broadcaster
    cfg.viewers.insert(
        "twitch:streamerjane".to_string(),
        ViewerConfig {
            platform: "twitch".to_string(),
            user_id: "streamerjane".to_string(),
            allowed: true,
            ..Default::default()
        },
    );
    assert!(
        !should_ignore_broadcaster(&ev_by_account, &cfg),
        "expected Viewer allowed=true to override ignore_broadcaster"
    );

    // Regular viewer is never matched as broadcaster
    let ev_viewer = Event {
        platform: "twitch".to_string(),
        user_name: "alice".to_string(),
        roles: vec!["subscriber".to_string()],
        kind: EventKind::Message,
        ..Default::default()
    };
    assert!(
        !should_ignore_broadcaster(&ev_viewer, &cfg),
        "expected normal viewer not to be treated as broadcaster"
    );
}

#[test]
fn per_platform_known_bots_and_custom_bots() {
    let m = Matcher::new().expect("failed to create matcher");
    let mut cfg = Config::default();

    // botrix is Kick-specific, not Twitch
    assert!(
        m.should_ignore(
            &Event {
                platform: "kick".to_string(),
                user_name: "BotRix".to_string(),
                ..Default::default()
            },
            &cfg
        ),
        "expected BotRix to be ignored on kick"
    );
    assert!(
        !m.should_ignore(
            &Event {
                platform: "twitch".to_string(),
                user_name: "BotRix".to_string(),
                ..Default::default()
            },
            &cfg
        ),
        "expected BotRix NOT to be ignored on twitch"
    );

    // sery_bot is Twitch-specific, not YouTube
    assert!(
        m.should_ignore(
            &Event {
                platform: "twitch".to_string(),
                user_name: "Sery_Bot".to_string(),
                ..Default::default()
            },
            &cfg
        ),
        "expected sery_bot to be ignored on twitch"
    );
    assert!(
        !m.should_ignore(
            &Event {
                platform: "youtube".to_string(),
                user_name: "Sery_Bot".to_string(),
                ..Default::default()
            },
            &cfg
        ),
        "expected sery_bot NOT to be ignored on youtube"
    );

    // custom_bots: plain username defaults to "all", "platform:username" is scoped
    cfg.bots.custom_bots = vec![
        "globalcustombot".to_string(),
        "youtube:@ytcustombot".to_string(),
    ];
    assert!(
        m.should_ignore(
            &Event {
                platform: "twitch".to_string(),
                user_name: "globalcustombot".to_string(),
                ..Default::default()
            },
            &cfg
        ),
        "expected plain custom bot to match twitch"
    );
    assert!(
        m.should_ignore(
            &Event {
                platform: "kick".to_string(),
                user_name: "globalcustombot".to_string(),
                ..Default::default()
            },
            &cfg
        ),
        "expected plain custom bot to match kick"
    );
    assert!(
        m.should_ignore(
            &Event {
                platform: "youtube".to_string(),
                user_name: "ytcustombot".to_string(),
                ..Default::default()
            },
            &cfg
        ),
        "expected youtube:ytcustombot to match youtube"
    );
    assert!(
        !m.should_ignore(
            &Event {
                platform: "twitch".to_string(),
                user_name: "ytcustombot".to_string(),
                ..Default::default()
            },
            &cfg
        ),
        "expected youtube:ytcustombot NOT to match twitch"
    );

    // excluded_user_names emits platform:username for scoped bots and plain username for global
    let excl = m.excluded_user_names(Some(&cfg));
    assert!(
        excl.contains(&"globalcustombot".to_string()),
        "expected globalcustombot in excluded_user_names, got {excl:?}"
    );
    assert!(
        excl.contains(&"youtube:ytcustombot".to_string()),
        "expected youtube:ytcustombot in excluded_user_names, got {excl:?}"
    );
    assert!(
        excl.contains(&"kick:botrix".to_string()),
        "expected kick:botrix in excluded_user_names, got {excl:?}"
    );
}

#[test]
fn check_and_update_and_cache() {
    let m = Matcher::new().expect("failed to create matcher");
    let base_ver = m.version();
    assert!(
        base_ver >= 1,
        "expected embedded version >= 1, got {base_ver}"
    );

    let payload =
        br#"{"version": 999, "platforms": {"twitch": ["newremote_bot"], "kick": ["kickremote_bot"]}}"#;

    let tmp_dir = tempfile::tempdir().expect("tempdir");
    let cache_path = tmp_dir.path().join("cache").join("known_bots.json");

    let (updated, ver) = m
        .check_and_update_with(
            "http://example.invalid/known_bots.json",
            Some(&cache_path),
            |_| Ok::<_, &str>(payload.to_vec()),
        )
        .expect("check_and_update_with failed");

    assert!(
        updated && ver == 999,
        "expected updated=true ver=999, got updated={updated} ver={ver}"
    );
    assert!(
        m.is_known_bot_for_platform("twitch", "newremote_bot"),
        "expected newremote_bot to be active on twitch after update"
    );
    assert!(
        !m.is_known_bot_for_platform("twitch", "kickremote_bot"),
        "expected kickremote_bot NOT to be active on twitch"
    );
    assert!(
        fs::metadata(&cache_path).is_ok(),
        "expected cache file to be written"
    );

    // Second matcher loads from cache without hitting network
    let m2 = Matcher::new().expect("failed to create second matcher");
    m2.load_cache(&cache_path).expect("load_cache failed");
    assert_eq!(m2.version(), 999, "expected m2 to load cached version 999");
    assert!(
        m2.is_known_bot_for_platform("kick", "kickremote_bot"),
        "expected m2 to know kickremote_bot on kick"
    );

    // Same version on server -> no update
    let (updated, ver) = m2
        .check_and_update_with(
            "http://example.invalid/known_bots.json",
            Some(&cache_path),
            |_| Ok::<_, &str>(payload.to_vec()),
        )
        .expect("same-version check_and_update_with failed");
    assert!(
        !updated && ver == 999,
        "expected no update when version matches, got updated={updated} ver={ver}"
    );

    // Offline/server error -> keeps existing list
    let err = m2
        .check_and_update_with(
            "http://example.invalid/known_bots.json",
            Some(&cache_path),
            |_| Err::<Vec<u8>, _>("connection refused"),
        )
        .expect_err("expected error when offline");
    assert!(!err.updated, "expected updated=false on fetch error");
    assert_eq!(
        err.version, 999,
        "expected version 999 preserved when offline"
    );
    assert_eq!(m2.version(), 999);
}

#[test]
fn parse_custom_bot_entry_and_empty_versioned_json() {
    let (plat, name) = parse_custom_bot_entry("foo:bar");
    assert_eq!(
        (plat.as_str(), name.as_str()),
        ("all", "foo:bar"),
        "expected unrecognized prefix to stay literal global name"
    );
    let (plat, name) = parse_custom_bot_entry("Twitch:@MyBot");
    assert_eq!(
        (plat.as_str(), name.as_str()),
        ("twitch", "mybot"),
        "expected twitch:mybot"
    );

    let m = Matcher::new().expect("Matcher::new");
    let err = m
        .check_and_update_with("http://example.invalid/known_bots.json", None, |_| {
            Ok::<_, &str>(br#"{"version": 999}"#.to_vec())
        })
        .expect_err("expected empty versioned JSON to be rejected");
    assert!(!err.updated);
    assert!(
        m.is_known_bot_for_platform("twitch", "nightbot"),
        "expected existing known bots to remain intact after rejected update"
    );
}

#[test]
fn format_and_edge_cases() {
    assert_eq!(format_custom_bot_entry("all", " @NightBot "), "nightbot");
    assert_eq!(format_custom_bot_entry("", "NightBot"), "nightbot");
    assert_eq!(
        format_custom_bot_entry("Twitch", "@Sery_Bot"),
        "twitch:sery_bot"
    );
    assert_eq!(format_custom_bot_entry("kick", "   "), "");

    // Missing cache file is a no-op
    let m = Matcher::new().expect("new");
    m.load_cache(Path::new("")).expect("empty cache path ok");
    let tmp = tempfile::tempdir().expect("tempdir");
    m.load_cache(&tmp.path().join("does_not_exist.json"))
        .expect("missing cache file ok");

    // Backfill cache when ver == cur_ver && ver > cached_ver
    let backfill_path = tmp.path().join("backfill.json");
    let same_ver_payload = format!(
        r#"{{"version": {}, "platforms": {{"twitch": ["nightbot"]}}}}"#,
        m.version()
    );
    let (updated, ver) = m
        .check_and_update_with("", Some(&backfill_path), |url| {
            assert_eq!(url, crate::DEFAULT_KNOWN_BOTS_URL);
            Ok::<_, &str>(same_ver_payload.as_bytes().to_vec())
        })
        .expect("backfill ok");
    assert!(!updated);
    assert_eq!(ver, m.version());
    assert!(
        backfill_path.exists(),
        "expected cache backfill file written"
    );

    // Oversized payload rejected
    let oversized = vec![b' '; MAX_KNOWN_BOTS_BYTES + 1];
    let err = m
        .apply_update_json(&oversized, None)
        .expect_err("oversized payload must be rejected");
    assert!(!err.updated);

    // Top-level excluded_user_names with allowed viewer override removes entry
    let mut cfg = Config::default();
    cfg.viewers.insert(
        "twitch:nightbot".to_string(),
        ViewerConfig {
            platform: "twitch".to_string(),
            user_id: "nightbot".to_string(),
            allowed: true,
            ..Default::default()
        },
    );
    cfg.viewers.insert(
        "multi:bad".to_string(),
        ViewerConfig {
            ignored: true,
            accounts: vec![ViewerAccount {
                platform: "kick".to_string(),
                user_id: "@BadKick".to_string(),
            }],
            ..Default::default()
        },
    );
    let excl = excluded_user_names(Some(&cfg));
    assert!(!excl.contains(&"twitch:nightbot".to_string()));
    assert!(excl.contains(&"kick:badkick".to_string()));
    assert!(excl.contains(&"youtube:nightbot".to_string()));

    // Legacy array JSON format
    let legacy_file = tmp.path().join("legacy.json");
    fs::write(&legacy_file, r#"["LegacyBot", "@OtherBot"]"#).expect("write legacy");
    let m_legacy = Matcher::new().expect("new");
    // Legacy version is 0, so it does not downgrade embedded version >= 1
    m_legacy.load_cache(&legacy_file).expect("load legacy ok");
    assert!(m_legacy.version() >= 1);

    // Platform-scoped add/remove
    m_legacy.add_bot_for_platform("kick", "@KickOnlyBot");
    assert!(m_legacy.is_known_bot_for_platform("kick", "kickonlybot"));
    assert!(!m_legacy.is_known_bot_for_platform("twitch", "kickonlybot"));
    assert!(m_legacy.is_known_bot_for_platform("all", "kickonlybot"));
    assert!(m_legacy.is_known_bot("kickonlybot"));
    m_legacy.remove_bot_for_platform("kick", "kickonlybot");
    assert!(!m_legacy.is_known_bot("kickonlybot"));

    // Empty-platform event matches scoped known bots, NOT scoped custom bots
    let mut cfg2 = Config::default();
    cfg2.bots.custom_bots = vec!["twitch:onlytwitch".to_string()];
    assert!(m_legacy.should_ignore(
        &Event {
            user_name: "botrix".to_string(),
            ..Default::default()
        },
        &cfg2
    ));
    assert!(!m_legacy.should_ignore(
        &Event {
            user_name: "onlytwitch".to_string(),
            ..Default::default()
        },
        &cfg2
    ));
}

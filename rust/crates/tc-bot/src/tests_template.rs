use std::collections::HashMap;
use std::sync::Arc;

use chrono::{DateTime, FixedOffset, TimeZone};
use parking_lot::Mutex;

use crate::store::Store;
use crate::template::{interpolate, TemplateContext};

#[test]
fn interpolate_single_pass_and_lookups() {
    let st = Store::open(":memory:").expect("open");
    st.set_global_var("counter", "int", "42", false).unwrap();
    st.set_global_var("phase", "string", "boss", true).unwrap();
    st.set_user_var("twitch", "u1", "lurkCount", "int", "7")
        .unwrap();

    let mut args = HashMap::new();
    args.insert("user".into(), "alice".into());
    args.insert(
        "rawInput".into(),
        "%global.counter% shouldn't re-expand".into(),
    );
    args.insert("arg0".into(), "hello".into());

    let ctx = TemplateContext {
        args: Some(&args),
        store: Some(&st),
        platform: "twitch",
        user_id: "u1",
        ..Default::default()
    };

    let out = interpolate(
        "Hi %user% (%arg0%), count=%global.counter%, phase=%global.phase%, lurk=%user.lurkCount%, roll=%random(5,5)%, pick=%pick(only)% | %rawInput%",
        &ctx,
    );
    assert_eq!(
        out,
        "Hi alice (hello), count=42, phase=boss, lurk=7, roll=5, pick=only | %global.counter% shouldn't re-expand"
    );
    assert_eq!(interpolate("100% legit %nope", &ctx), "100% legit %nope");
}

#[test]
fn interpolate_obs_tokens_single_pass() {
    let mut args = HashMap::new();
    args.insert("user".into(), "alice".into());
    let lookup_obs = |key: &str| -> Option<String> {
        match key {
            "scene" => Some("Enhance %user%".into()),
            "previous_scene" => Some("Main".into()),
            "preview_scene" => Some("BRB".into()),
            "connected" => Some("true".into()),
            _ => None,
        }
    };
    let ctx = TemplateContext {
        args: Some(&args),
        lookup_obs: Some(&lookup_obs),
        ..Default::default()
    };

    let got = interpolate(
        "cur=%obs.scene%|alt=%obsScene%|prev=%obs.previousScene%|pre=%obs.previewScene%|conn=%obs.connected%",
        &ctx,
    );
    assert_eq!(
        got,
        "cur=Enhance %user%|alt=Enhance %user%|prev=Main|pre=BRB|conn=true"
    );
}

#[test]
fn interpolate_session_and_action_tokens() {
    let st = Store::open(":memory:").unwrap();
    st.set_global_var("total", "int", "99", false).unwrap();
    st.set_global_var("deaths", "int", "3", true).unwrap();

    let mut av = HashMap::new();
    av.insert("localMsg".into(), "hi %global.total%".into());
    av.insert("step".into(), "2".into());

    let ctx = TemplateContext {
        store: Some(&st),
        action_vars: Some(&av),
        ..Default::default()
    };

    let out = interpolate(
        "g=%global.total% s=%session.deaths% a=%action.step% l=%local.localMsg% miss=%action.missing%",
        &ctx,
    );
    assert_eq!(out, "g=99 s=3 a=2 l=hi %global.total% miss=");
}

#[test]
fn interpolate_list_accessors() {
    let st = Store::open(":memory:").unwrap();
    st.set_global_var(
        "vip_shoutouts",
        "list",
        r#"["GZClayground","FriendTwo"]"#,
        false,
    )
    .unwrap();
    st.set_global_var("shouted_out", "list", r#"["GZClayground"]"#, true)
        .unwrap();
    st.set_user_var("twitch", "u1", "notes", "list", r#"["first","second"]"#)
        .unwrap();

    let mut av = HashMap::new();
    av.insert("picks".into(), r#"["onlyOne"]"#.into());

    let ctx = TemplateContext {
        store: Some(&st),
        action_vars: Some(&av),
        platform: "twitch",
        user_id: "u1",
        ..Default::default()
    };

    let got = interpolate(
        "gc=%global.vip_shoutouts.count%|gl=%global.vip_shoutouts.length%|gj=%global.vip_shoutouts.join%|g0=%global.vip_shoutouts[0]%|g1=%global.vip_shoutouts[1]%|goob=%global.vip_shoutouts[99]%|sc=%session.shouted_out.count%|ar=%action.picks.random%|uc=%user.notes.count%|uj=%user.notes.join%|miss=%session.missing.count%",
        &ctx,
    );
    assert_eq!(
        got,
        "gc=2|gl=2|gj=GZClayground, FriendTwo|g0=GZClayground|g1=FriendTwo|goob=|sc=1|ar=onlyOne|uc=2|uj=first, second|miss=0"
    );
}

#[test]
fn interpolate_channel_info_tokens() {
    let st = Store::open(":memory:").unwrap();
    st.set_user_var("twitch", "u1", "game", "string", "Custom Stored Game")
        .unwrap();

    let calls = Arc::new(Mutex::new(Vec::<String>::new()));
    let calls_cb = Arc::clone(&calls);
    let lookup_ci = move |subject: &str, field: &str| -> Option<String> {
        calls_cb.lock().push(format!("{subject}:{field}"));
        match format!("{subject}.{field}").as_str() {
            "user.streamTitle" => Some("Title with %global.nope%".into()),
            "user.category" => Some("Just Chatting".into()),
            "targetUser.streamTitle" => Some("Target Title".into()),
            "targetUser.category" => Some("Retro".into()),
            _ => None,
        }
    };

    let ctx = TemplateContext {
        store: Some(&st),
        platform: "twitch",
        user_id: "u1",
        lookup_channel_info: Some(&lookup_ci),
        ..Default::default()
    };

    let got = interpolate(
        "ut=%user.streamTitle%|uc=%user.category%|tt=%targetUser.streamTitle%|tc=%targetUser.category%|ug=%user.game%",
        &ctx,
    );
    assert_eq!(
        got,
        "ut=Title with %global.nope%|uc=Just Chatting|tt=Target Title|tc=Retro|ug=Custom Stored Game"
    );
    assert_eq!(
        *calls.lock(),
        vec![
            "user:streamTitle",
            "user:category",
            "targetUser:streamTitle",
            "targetUser:category",
        ]
    );
}

#[test]
fn interpolate_tilde_globals_date_time_and_current_scene() {
    let st = Store::open(":memory:").unwrap();
    st.set_global_var("deaths", "int", "7", false).unwrap();
    st.set_global_var("streak", "string", "boss~raw~%user%", true)
        .unwrap();
    st.set_global_var("vips", "list", r#"["Alice","Bob"]"#, false)
        .unwrap();

    let offset = FixedOffset::west_opt(7 * 3600).unwrap();
    let fixed: DateTime<FixedOffset> = offset.with_ymd_and_hms(2026, 4, 24, 15, 4, 5).unwrap();
    let mut args = HashMap::new();
    args.insert("user".into(), "alice".into());
    args.insert("rawInput".into(), "~deaths~ should stay literal".into());

    let now_fn = move || fixed;
    let lookup_obs = |key: &str| -> Option<String> {
        match key {
            "scene" => Some("Gameplay".into()),
            "previous_scene" => Some("Starting".into()),
            _ => None,
        }
    };
    let ctx = TemplateContext {
        args: Some(&args),
        store: Some(&st),
        now_func: Some(&now_fn),
        lookup_obs: Some(&lookup_obs),
        ..Default::default()
    };

    let got = interpolate(
        "d=~deaths~ s=~streak~ vip0=~vips[0]~ lit=~unknown~ sp=~not a global~ | %rawInput% | dt=%date% fmt=%date:yyyy-MM-dd% t=%time% tf=%time:HH:mm:ss% lt=%longtime% ut=%unixtime% fdt=%filedatetime% ud=%utcdate% udf=%utcdate:yyyy-MM-dd% utm=%utctime% utf=%utctime:HH:mm% | sc=%currentScene% prev=%previousScene%",
        &ctx,
    );
    let want = "d=7 s=boss~raw~%user% vip0=Alice lit=~unknown~ sp=~not a global~ | ~deaths~ should stay literal | dt=2026/04/24 fmt=2026-04-24 t=15:04 tf=15:04:05 lt=15:04:05 ut=1777068245 fdt=2026-04-24_15-04-05 ud=2026/04/24 udf=2026-04-24 utm=22:04 utf=22:04 | sc=Gameplay prev=Starting";
    assert_eq!(got, want);

    assert_eq!(
        interpolate("50% ~deaths~ and ~%user%", &ctx),
        "50% 7 and ~alice"
    );
}

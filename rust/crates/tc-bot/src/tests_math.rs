use std::collections::{BTreeMap, HashMap};
use std::sync::Arc;

use parking_lot::Mutex;
use tc_config::{default_config, BotActionDef, BotSubActionDef};

use crate::engine::{Engine, HostBridge};
use crate::math::eval_math_expressions;
use crate::store::Store;
use crate::subactions::eval_condition;
use crate::template::{interpolate, TemplateContext};

#[test]
fn eval_math_expressions_cases() {
    let cases = [
        ("basic_precedence", "Sum = $math(2 + 3 * 4)$", "Sum = 14"),
        (
            "f_to_c_freezing",
            "32°F is $math(round((32-32)/1.8,1))$°C",
            "32°F is 0°C",
        ),
        (
            "c_to_f_boiling",
            "100°C is $math(round(100*1.8+32,1))$°F",
            "100°C is 212°F",
        ),
        (
            "floz_to_ml",
            "10 fl oz is $math(round(10*29.57344,1))$ mL",
            "10 fl oz is 295.7 mL",
        ),
        (
            "negative_40",
            "-40°C is $math(round(-40*1.8+32,1))$°F",
            "-40°C is -40°F",
        ),
        (
            "floor_ceil_abs_sqrt",
            "$math(floor(3.9))$ $math(ceil(3.1))$ $math(abs(-7))$ $math(sqrt(16))$",
            "3 4 7 4",
        ),
        (
            "min_max_pow_mod",
            "$math(min(5,2,9))$ $math(max(1,8,3))$ $math(pow(2,5))$ $math(2^3)$ $math(10%3)$",
            "2 8 32 8 1",
        ),
        ("hash_modulo_alias", "$math(125 # 60)$ $math(10#3)$", "5 1"),
        ("case_insensitive_tag", "$MATH(1 + 2)$", "3"),
        ("div_zero_preserved", "$math(10/0)$", "$math(10/0)$"),
        (
            "empty_operand_preserved",
            "$math(round((*1.8)+32,1))$",
            "$math(round((*1.8)+32,1))$",
        ),
        ("unterminated_preserved", "$math(1+2", "$math(1+2"),
    ];
    for (name, input, want) in cases {
        assert_eq!(eval_math_expressions(input), want, "case {name}");
    }
}

#[test]
fn interpolate_with_math_and_tokens() {
    let mut args = HashMap::new();
    args.insert("numValue".into(), "68".into());
    let ctx = TemplateContext {
        args: Some(&args),
        ..Default::default()
    };
    assert_eq!(
        interpolate(
            "%numValue%°F is $math(round((%numValue%-32)/1.8,1))$°C",
            &ctx
        ),
        "68°F is 20°C"
    );
    assert_eq!(
        interpolate("Result: $math(6*7)$", &TemplateContext::default()),
        "Result: 42"
    );
}

#[test]
fn eval_condition_regex() {
    assert!(eval_condition("12 floz", "regex", "floz", true));
    assert!(eval_condition("12 FLOZ", "regex", "floz", true));
    assert!(!eval_condition("12 ml", "regex", "floz", true));

    assert!(eval_condition("12 FLOZ", "regex", "(?I)floz", false));

    assert!(!eval_condition("12 FLOZ", "regex", "floz", false));
    assert!(eval_condition("12 floz", "regex", "floz", false));

    assert!(eval_condition("12 ml", "not_regex", "floz", true));
    assert!(!eval_condition("12 floz", "not_regex", "floz", true));

    assert!(!eval_condition("abc", "regex", "[unclosed", true));
    assert!(eval_condition("abc", "not_regex", "[unclosed", true));
    assert!(!eval_condition("abc", "regex", "", true));
}

#[tokio::test]
async fn streamerbot_remote_action_sub_action() {
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    let mut params = BTreeMap::new();
    params.insert("target".into(), "%targetUser%".into());
    params.insert("sum".into(), "$math(2+3)$".into());
    cfg.bot.actions = vec![BotActionDef {
        id: "act-remote".into(),
        name: "Remote SB".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "sa-sb".into(),
            kind: "streamerbot_action".into(),
            enabled: true,
            target_action_id: "SB %arg0%".into(),
            params,
            ..Default::default()
        }],
        ..Default::default()
    }];

    let got_target = Arc::new(Mutex::new(String::new()));
    let got_args = Arc::new(Mutex::new(HashMap::<String, String>::new()));
    let st = Store::open(":memory:").unwrap();

    let cfg_cb = cfg.clone();
    let t_cb = Arc::clone(&got_target);
    let a_cb = Arc::clone(&got_args);
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            run_streamerbot_action: Some(Arc::new(move |target, args| {
                *t_cb.lock() = target;
                *a_cb.lock() = args;
                Box::pin(async { Ok(()) })
            })),
            ..Default::default()
        },
    );

    let mut input = HashMap::new();
    input.insert("user".into(), "alice".into());
    input.insert("arg0".into(), "Shoutout".into());
    input.insert("targetUser".into(), "bob".into());
    let res = eng.test_action_by_id("act-remote", input).await.unwrap();
    assert_eq!(res.status, "completed");
    assert_eq!(*got_target.lock(), "SB Shoutout");
    {
        let args = got_args.lock();
        assert_eq!(args.get("user").map(String::as_str), Some("alice"));
        assert_eq!(args.get("target").map(String::as_str), Some("bob"));
        assert_eq!(args.get("sum").map(String::as_str), Some("5"));
    }
    eng.close().await.unwrap();
}

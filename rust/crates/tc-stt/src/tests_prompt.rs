//! Ported tests from Go `pkg/stt/prompt_test.go`.
//!
//! Go `Test*` inventory checklist (4 / 4):
//! - [x] TestSanitizePromptAndBuildPrompt
//! - [x] TestIsPromptEcho
//! - [x] TestApplyVocabularyAliases
//! - [x] TestSplitAndDeriveCamelCaseAliasesAndPrecedence

use tc_config::STTVocabularyAlias;

use crate::prompt::{
    apply_vocabulary_aliases, build_prompt, effective_vocabulary_aliases, is_prompt_echo,
    sanitize_prompt, split_camel_case, PromptBuildInput, MAX_PROMPT_BYTES,
};

#[test]
fn test_sanitize_prompt_and_build_prompt() {
    let dirty = "  MrPoundsign,\n\tTownCrier\0   CrowdDJ  ";
    assert_eq!(sanitize_prompt(dirty), "MrPoundsign, TownCrier CrowdDJ");

    // Multibyte UTF-8 truncation must stay valid UTF-8 and <= MAX_PROMPT_BYTES.
    let long_jp = "こんにちは世界 ".repeat(40);
    let trunc = sanitize_prompt(&long_jp);
    assert!(trunc.len() <= MAX_PROMPT_BYTES, "len={}", trunc.len());
    assert!(std::str::from_utf8(trunc.as_bytes()).is_ok());

    let (prompt, echo_terms) = build_prompt(&PromptBuildInput {
        custom_terms: vec![
            "MrPoundsign".to_string(),
            "TownCrier".to_string(),
            "mrpoundsign".to_string(),
        ],
        canonical_aliases: vec!["CrowdDJ".to_string(), "Proxmox".to_string()],
        auto_seed_voice_phrases: vec![
            "octo".to_string(),
            "say hello".to_string(),
            "TownCrier".to_string(),
        ],
        auto_seed_chatters: vec![
            "@ab".to_string(),
            "12345".to_string(),
            "@viewerOne".to_string(),
            "ViewerOne".to_string(),
            "p2".to_string(),
        ],
        recent_speech: "one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen seventeen eighteen nineteen twenty twentyone twentytwo".to_string(),
    });

    assert_eq!(
        echo_terms,
        vec!["MrPoundsign", "CrowdDJ", "Proxmox", "viewerOne"]
    );
    assert!(prompt.len() <= MAX_PROMPT_BYTES, "prompt={prompt:?}");
    assert!(
        prompt.starts_with("MrPoundsign, TownCrier, CrowdDJ, Proxmox, octo, say hello, viewerOne."),
        "unexpected prompt prefix: {prompt:?}"
    );
    assert!(
        !is_prompt_echo("octo, say hello.", &echo_terms),
        "wake phrase + voice command should never be rejected by is_prompt_echo"
    );
    assert!(
        !is_prompt_echo("TownCrier, say hello.", &echo_terms),
        "overlapping custom/voice phrase TownCrier must remain exempted from is_prompt_echo"
    );
    assert!(
        !prompt.contains(" one ") && !prompt.contains(" two "),
        "expected rolling speech tail trimmed to last 20 words, got {prompt:?}"
    );
    assert!(
        prompt.contains("three four") && prompt.ends_with("twentyone twentytwo"),
        "expected tail words preserved, got {prompt:?}"
    );
}

#[test]
fn test_is_prompt_echo() {
    let glossary = vec![
        "MrPoundsign".to_string(),
        "TownCrier".to_string(),
        "CrowdDJ".to_string(),
        "hey octo".to_string(),
    ];

    // Single spoken term must NEVER be rejected.
    assert!(!is_prompt_echo("TownCrier", &glossary));
    assert!(!is_prompt_echo("hey octo", &glossary));

    // Normal speech mentioning glossary terms must NOT be rejected.
    assert!(!is_prompt_echo(
        "Shoutout to MrPoundsign for building TownCrier!",
        &glossary
    ));

    // Verbatim multi-term regurgitation on silence MUST be caught.
    assert!(is_prompt_echo(
        "MrPoundsign, TownCrier, CrowdDJ.",
        &glossary
    ));
    assert!(is_prompt_echo("hey octo, TownCrier", &glossary));
}

#[test]
fn test_apply_vocabulary_aliases() {
    let aliases = vec![
        STTVocabularyAlias {
            spoken: "cryer".to_string(),
            canonical: "Crier".to_string(),
        },
        STTVocabularyAlias {
            spoken: "town cryer".to_string(),
            canonical: "TownCrier".to_string(),
        },
        STTVocabularyAlias {
            spoken: "procks mocks".to_string(),
            canonical: "Proxmox".to_string(),
        },
    ];

    let input = "Welcome to town cryer and procks mocks on Town Cryer's PC, cryers!";
    let got = apply_vocabulary_aliases(input, &aliases);
    assert_eq!(
        got,
        "Welcome to TownCrier and Proxmox on TownCrier's PC, cryers!"
    );
}

#[test]
fn test_split_and_derive_camel_case_aliases_and_precedence() {
    assert_eq!(
        split_camel_case("TownCrier"),
        Some(vec!["Town".to_string(), "Crier".to_string()])
    );
    assert_eq!(
        split_camel_case("CrowdDJ"),
        Some(vec!["Crowd".to_string(), "DJ".to_string()])
    );
    assert_eq!(
        split_camel_case("OBSStudio"),
        Some(vec!["OBS".to_string(), "Studio".to_string()])
    );
    assert_eq!(
        split_camel_case("MrPoundsign"),
        Some(vec!["Mr".to_string(), "Poundsign".to_string()])
    );
    assert_eq!(
        split_camel_case("iPhone"),
        Some(vec!["i".to_string(), "Phone".to_string()])
    );
    for non_camel in ["Proxmox", "Go", "Rust", "USB", "Foo Bar"] {
        assert_eq!(split_camel_case(non_camel), None, "term={non_camel}");
    }

    let eff = effective_vocabulary_aliases(
        &[
            "TownCrier".to_string(),
            "CrowdDJ".to_string(),
            "OBSStudio".to_string(),
            "MrPoundsign".to_string(),
            "iPhone".to_string(),
            "Proxmox".to_string(),
            "Go".to_string(),
            "Rust".to_string(),
        ],
        &[],
    );
    let got = apply_vocabulary_aliases(
        "Using town crier, town-crier, crowd dj, crowd-dj, obs-studio, OBS studio, mr poundsign, Mr. Poundsign, i phone; go proxmox!",
        &eff,
    );
    assert_eq!(
        got,
        "Using TownCrier, TownCrier, CrowdDJ, CrowdDJ, OBSStudio, OBSStudio, MrPoundsign, MrPoundsign, iPhone; go proxmox!"
    );

    // Explicit user alias overrides derived CamelCase alias on collision.
    let override_aliases = effective_vocabulary_aliases(
        &["TownCrier".to_string()],
        &[STTVocabularyAlias {
            spoken: "town crier".to_string(),
            canonical: "TownCrierCustom".to_string(),
        }],
    );
    let res = apply_vocabulary_aliases("Welcome to town crier and town-crier!", &override_aliases);
    assert_eq!(res, "Welcome to TownCrierCustom and TownCrier!");
}

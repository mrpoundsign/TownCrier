//! Multi-provider livestream chat translation, offline language detection,
//! ignore-phrase matching with elongation tolerance, two-tier L1/L2 caching,
//! cascading priority failover, round-robin load balancing, and exponential backoff.
//!
//! Ported from Go `pkg/translate`.
//!
//! # Go `Test*` Parity Checklist (18 tests)
//!
//! ## `race_test.go` (1)
//! - [x] `TestTranslationCacheConcurrentReadWriteClearRace` -> `tests_race::translation_cache_concurrent_read_write_clear_race`
//!
//! ## `remote_test.go` (3)
//! - [x] `TestRemoteTranslateProviderAndWait` -> `tests_remote::remote_translate_provider_and_wait`
//! - [x] `TestRemoteTranslateHonorsLongerContextDeadline` -> `tests_remote::remote_translate_honors_longer_context_deadline`
//! - [x] `TestRemoteTranslateAlwaysFirstInRoundRobin` -> `tests_remote::remote_translate_always_first_in_round_robin`
//!
//! ## `translate_test.go` (14)
//! - [x] `TestShouldTranslate` -> `tests_translate::should_translate`
//! - [x] `TestMyMemoryGoogleCloudDeepLAndCache` -> `tests_translate::mymemory_google_cloud_deepl_and_cache`
//! - [x] `TestLibreTranslateAndOllamaProviders` -> `tests_translate::libretranslate_and_ollama_providers`
//! - [x] `TestUniversalTargetLanguageShortCircuit` -> `tests_translate::universal_target_language_short_circuit`
//! - [x] `TestTranslateChainPriorityFallbackBackoffAndRoundRobin` -> `tests_translate::translate_chain_priority_fallback_backoff_and_round_robin`
//! - [x] `TestSplitSentencesAndTwoTierCache` -> `tests_translate::split_sentences_and_two_tier_cache`
//! - [x] `TestIsMixedTaglishAndTranslateMulti` -> `tests_translate::is_mixed_taglish_and_translate_multi`
//! - [x] `TestTranslateMultiSpanishAndRoundRobinPivot` -> `tests_translate::translate_multi_spanish_and_round_robin_pivot`
//! - [x] `TestExpandIgnorePhrases` -> `tests_translate::expand_ignore_phrases`
//! - [x] `TestShouldTranslateWithIgnorePhrasesAndElongation` -> `tests_translate::should_translate_with_ignore_phrases_and_elongation`
//! - [x] `TestTranslateChainIgnoreOverridesCachedSentence` -> `tests_translate::translate_chain_ignore_overrides_cached_sentence`
//! - [x] `TestOllamaTwoLinePromptAndParser` -> `tests_translate::ollama_two_line_prompt_and_parser`
//! - [x] `TestLoadOllamaPromptConfigAndCustomOverride` -> `tests_translate::load_ollama_prompt_config_and_custom_override`
//! - [x] `TestDefaultOllamaFewShotPerTarget` -> `tests_translate::default_ollama_few_shot_per_target`

#![forbid(unsafe_code)]

pub mod cache;
pub mod deepl;
pub mod detect;
pub mod error;
pub mod google;
mod html;
pub mod ignore;
pub mod libretranslate;
pub mod mymemory;
pub mod ollama;
pub mod remote;
pub mod translator;
mod unicode_script;

pub use cache::*;
pub use detect::*;
pub use error::*;
pub use ignore::*;
pub use ollama::{load_ollama_prompt_config, OllamaFewShotExample, OllamaPromptConfig};
pub use translator::*;

#[cfg(test)]
mod tests_race;
#[cfg(test)]
mod tests_remote;
#[cfg(test)]
mod tests_translate;

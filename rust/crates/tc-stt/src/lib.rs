//! Offline speech-to-text recognition, Silero VAD segmentation, Whisper
//! hallucination/language filtering, initial prompt builder, model downloading,
//! `towncrier-whisper` subprocess runner, dynamic `sherpa-onnx` FFI bindings,
//! remote STT client, and hybrid failover engine.
//!
//! Ported from Go `pkg/stt`.

#![deny(unsafe_code)]

pub mod devices;
pub mod engine;
pub mod error;
pub mod failover_engine;
pub mod filter;
pub mod model_manager;
pub mod partial;
pub mod prompt;
pub mod remote_engine;
pub mod sherpa_whisper;
pub mod whisper_cpp;

pub use devices::*;
pub use engine::*;
pub use error::*;
pub use failover_engine::*;
pub use filter::*;
pub use model_manager::*;
pub use partial::*;
pub use prompt::*;
pub use remote_engine::*;
pub use sherpa_whisper::*;
pub use whisper_cpp::*;

#[cfg(test)]
mod tests_prompt;
#[cfg(test)]
mod tests_race;
#[cfg(test)]
mod tests_remote_failover;
#[cfg(test)]
mod tests_stt;

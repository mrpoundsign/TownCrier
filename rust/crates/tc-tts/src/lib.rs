//! Offline neural TTS engine, voice catalogs, custom/auto blending, ONNX metadata
//! inspection, model downloading, chunking, remote client, and hybrid failover.
//!
//! Ported from Go `pkg/tts`.

#![deny(unsafe_code)]

pub mod audit;
pub mod auto_blend;
pub mod blend;
pub mod chunker;
pub mod engine;
pub mod error;
pub mod failover_engine;
pub mod hardware;
pub mod model_manager;
pub mod multi_engine;
pub mod onnx_metadata;
pub mod presets;
pub mod remote_engine;
pub mod sherpa;
pub mod sync_adapter;

pub use audit::*;
pub use auto_blend::*;
pub use blend::*;
pub use chunker::*;
pub use engine::*;
pub use error::*;
pub use failover_engine::*;
pub use hardware::*;
pub use model_manager::*;
pub use multi_engine::*;
pub use onnx_metadata::*;
pub use presets::*;
pub use remote_engine::*;
pub use sherpa::*;
pub use sync_adapter::*;

#[cfg(test)]
mod tests_auto_blend;
#[cfg(test)]
mod tests_blend;
#[cfg(test)]
mod tests_provider;
#[cfg(test)]
mod tests_remote_failover;
#[cfg(test)]
mod tests_tts;

//! TownCrier configuration schema, persistence, backups, and bot variable refactoring.
//!
//! Ported from Go `pkg/config`.

#![forbid(unsafe_code)]

pub mod backup;
pub mod bot;
pub mod bot_var_refactor;
pub mod config;
pub mod error;
pub mod store;
mod time_util;

pub use backup::*;
pub use bot::*;
pub use bot_var_refactor::*;
pub use config::*;
pub use error::*;
pub use store::*;

#[cfg(test)]
mod tests_backup;
#[cfg(test)]
mod tests_bot;
#[cfg(test)]
mod tests_config;
#[cfg(test)]
mod tests_remote;
#[cfg(test)]
mod tests_store;

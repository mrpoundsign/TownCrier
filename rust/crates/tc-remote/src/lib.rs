//! TownCrier remote processing worker protocol, HTTP client/server, LAN UDP
//! discovery, and GPU priority gate.
//!
//! Ported from Go `pkg/remote`.

#![forbid(unsafe_code)]

pub mod client;
pub mod discovery;
pub mod priority_gate;
pub mod protocol;
pub mod server;

pub use client::*;
pub use discovery::*;
pub use priority_gate::*;
pub use protocol::*;
pub use server::*;

#[cfg(test)]
mod tests_priority_gate;
#[cfg(test)]
mod tests_remote;

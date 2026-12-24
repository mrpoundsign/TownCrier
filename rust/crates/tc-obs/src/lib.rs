#![forbid(unsafe_code)]

//! Pure-Rust OBS Studio WebSocket v5 client ported from `internal/bot/obs`.

mod actions;
mod client;
mod error;

#[cfg(test)]
mod tests;

pub use actions::{DiscoverySnapshot, FilterInfo, InputInfo, SceneItemInfo, SceneItemTransform};
pub use client::{
    compute_auth, Client, ClientStatus, ConnectionState, Event, EventCallback, StatusCallback,
    DEFAULT_HOST, DEFAULT_PORT,
};
pub use error::ObsError;

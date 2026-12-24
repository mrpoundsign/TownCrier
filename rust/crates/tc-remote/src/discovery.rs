//! UDP LAN discovery responder and scanner for TownCrier remote workers.
//!
//! Ported from Go `pkg/remote/discovery.go`.

use std::collections::{BTreeMap, BTreeSet};
use std::net::{Ipv4Addr, SocketAddr, SocketAddrV4};
use std::sync::Arc;
use std::time::Duration;

use tokio::net::UdpSocket;
use tokio::sync::watch;

use crate::{
    DiscoveryBeacon, RemoteError, DEFAULT_DISCOVERY_PORT, DISCOVERY_MAGIC, LEGACY_DISCOVERY_MAGIC,
    PEER_DISCOVERY_MAGIC,
};

/// Listens on UDP `0.0.0.0:<discovery_port>` for [`DISCOVERY_MAGIC`] or
/// [`LEGACY_DISCOVERY_MAGIC`] probes and replies with the JSON-encoded beacon from `beacon_fn`.
pub async fn start_discovery_responder(
    cancel: watch::Receiver<bool>,
    discovery_port: u16,
    beacon_fn: Arc<dyn Fn() -> DiscoveryBeacon + Send + Sync>,
) -> Result<(), RemoteError> {
    start_discovery_responder_with_filter(
        cancel,
        discovery_port,
        beacon_fn,
        |probe| probe == DISCOVERY_MAGIC || probe == LEGACY_DISCOVERY_MAGIC,
        "primary",
    )
    .await
}

/// Listens on UDP `0.0.0.0:<discovery_port>` ONLY for [`PEER_DISCOVERY_MAGIC`] probes
/// so peer workers remain invisible to desktop client scans.
pub async fn start_peer_discovery_responder(
    cancel: watch::Receiver<bool>,
    discovery_port: u16,
    beacon_fn: Arc<dyn Fn() -> DiscoveryBeacon + Send + Sync>,
) -> Result<(), RemoteError> {
    start_discovery_responder_with_filter(
        cancel,
        discovery_port,
        beacon_fn,
        |probe| probe == PEER_DISCOVERY_MAGIC,
        "peer",
    )
    .await
}

async fn start_discovery_responder_with_filter<F>(
    mut cancel: watch::Receiver<bool>,
    discovery_port: u16,
    beacon_fn: Arc<dyn Fn() -> DiscoveryBeacon + Send + Sync>,
    accept_probe: F,
    default_role: &'static str,
) -> Result<(), RemoteError>
where
    F: Fn(&str) -> bool + Send + Sync + 'static,
{
    if discovery_port == 0 {
        return Ok(());
    }
    let sock = UdpSocket::bind(SocketAddrV4::new(Ipv4Addr::UNSPECIFIED, discovery_port)).await?;

    tokio::spawn(async move {
        let mut buf = [0u8; 512];
        loop {
            tokio::select! {
                _ = cancel.changed() => {
                    if *cancel.borrow() {
                        break;
                    }
                }
                res = sock.recv_from(&mut buf) => {
                    let (n, addr) = match res {
                        Ok(v) => v,
                        Err(_) => {
                            if *cancel.borrow() {
                                break;
                            }
                            continue;
                        }
                    };
                    let probe = match std::str::from_utf8(&buf[..n]) {
                        Ok(s) => s.trim(),
                        Err(_) => continue,
                    };
                    if !accept_probe(probe) {
                        continue;
                    }
                    let mut beacon = beacon_fn();
                    if beacon.role.trim().is_empty() {
                        beacon.role = default_role.to_string();
                    }
                    if let Ok(payload) = serde_json::to_vec(&beacon) {
                        let _ = sock.send_to(&payload, addr).await;
                    }
                }
            }
        }
    });

    Ok(())
}

/// Broadcasts a UDP discovery probe on the LAN and returns all responding
/// TownCrier remote workers within `timeout`.
pub async fn discover_servers(
    discovery_port: u16,
    timeout: Duration,
) -> Result<Vec<DiscoveryBeacon>, RemoteError> {
    discover_with_magic(discovery_port, timeout, DISCOVERY_MAGIC).await
}

/// Broadcasts a peer-only UDP discovery probe on the LAN and returns all responding
/// TownCrier peer workers within `timeout`.
pub async fn discover_peer_servers(
    discovery_port: u16,
    timeout: Duration,
) -> Result<Vec<DiscoveryBeacon>, RemoteError> {
    discover_with_magic(discovery_port, timeout, PEER_DISCOVERY_MAGIC).await
}

async fn discover_with_magic(
    discovery_port: u16,
    timeout: Duration,
    magic: &str,
) -> Result<Vec<DiscoveryBeacon>, RemoteError> {
    let port = if discovery_port == 0 {
        DEFAULT_DISCOVERY_PORT
    } else {
        discovery_port
    };
    let timeout = if timeout.is_zero() {
        Duration::from_millis(1500)
    } else {
        timeout
    };

    let sock = UdpSocket::bind(SocketAddrV4::new(Ipv4Addr::UNSPECIFIED, 0)).await?;
    let _ = sock.set_broadcast(true);

    for dst in lan_broadcast_targets(port) {
        let _ = sock.send_to(magic.as_bytes(), dst).await;
    }

    let deadline = tokio::time::Instant::now() + timeout;
    let mut seen: BTreeMap<String, DiscoveryBeacon> = BTreeMap::new();
    let mut buf = vec![0u8; 16384];

    loop {
        let now = tokio::time::Instant::now();
        if now >= deadline {
            break;
        }
        let remaining = deadline - now;
        let (n, addr) = match tokio::time::timeout(remaining, sock.recv_from(&mut buf)).await {
            Ok(Ok(v)) => v,
            _ => break,
        };
        let mut beacon: DiscoveryBeacon = match serde_json::from_slice(&buf[..n]) {
            Ok(b) => b,
            Err(_) => continue,
        };
        let ip = match addr {
            SocketAddr::V4(v4) => *v4.ip(),
            SocketAddr::V6(_) => continue,
        };
        if beacon.port == 0 {
            continue;
        }
        let url = format!("http://{ip}:{}", beacon.port);
        beacon.url = url.clone();
        seen.insert(url, beacon);
    }

    let mut out: Vec<DiscoveryBeacon> = seen.into_values().collect();
    out.sort_by(|a, b| a.name.cmp(&b.name).then_with(|| a.url.cmp(&b.url)));
    Ok(out)
}

fn lan_broadcast_targets(port: u16) -> Vec<SocketAddrV4> {
    let mut seen = BTreeSet::new();
    let mut addrs = Vec::new();
    let mut add = |ip: Ipv4Addr| {
        if seen.insert(ip) {
            addrs.push(SocketAddrV4::new(ip, port));
        }
    };
    add(Ipv4Addr::BROADCAST);
    // Limited broadcast (255.255.255.255) covers standard LAN discovery without unsafe FFI.
    addrs
}

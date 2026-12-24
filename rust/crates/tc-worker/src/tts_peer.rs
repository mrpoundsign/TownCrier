//! Composite TTS backend routing local families locally and remaining families
//! to static or LAN-discovered peer-only workers over HTTP.
//!
//! Ported from Go `internal/worker/tts_peer.go`.

use std::collections::{BTreeMap, HashSet};
use std::io::Cursor;
use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use parking_lot::RwLock;
use tc_config::CustomVoiceBlend;
use tc_remote::{
    blend_content_id, discover_peer_servers, infer_tts_family_from_voice, model_key,
    normalize_endpoint, read_pcm_frame, Client, EnsureModelsRequest, InfoResponse, ModelState,
    ModelUpdateInfo, ProgressCallback, RemoteError, SynthesizeRequest, TtsBackend, MODEL_KIND_TTS,
    MODEL_STATUS_ERROR, MODEL_STATUS_NOT_INSTALLED, MODEL_STATUS_READY, STATE_READY,
};
use tc_tts::{model_spec_by_id, MODEL_KOKORO, MODEL_KOKORO_INTL};
use tokio::sync::watch;
use tokio::task::JoinHandle;
use url::Url;

use crate::backends::{default_logf, LogFunc};

const PEER_DISCOVERY_INTERVAL: Duration = Duration::from_secs(30);
const PEER_ENSURE_POLL_DELAY: Duration = Duration::from_millis(250);

struct TtsPeerEntry {
    url: String,
    name: String,
    is_static: bool,
    client: Client,
}

struct PeerState {
    peers: BTreeMap<String, Arc<TtsPeerEntry>>,
    blends: Vec<CustomVoiceBlend>,
    closed: bool,
    cancel_tx: Option<watch::Sender<bool>>,
    discover_handle: Option<JoinHandle<()>>,
}

/// Implements [`TtsBackend`] by serving configured local TTS families on this worker
/// and transparently routing remaining peer-supported TTS families over HTTP.
pub struct CompositeTtsBackend {
    local: Option<Arc<dyn TtsBackend>>,
    own_local: bool,
    local_allowed: Vec<String>,
    local_allowed_set: HashSet<String>,
    peer_token: String,
    self_port: u16,
    self_ips: HashSet<String>,
    logf: LogFunc,
    runtime_handle: Option<tokio::runtime::Handle>,
    state: Arc<RwLock<PeerState>>,
}

impl CompositeTtsBackend {
    /// Wraps `local` with HTTP routing to static `peer_urls` and/or LAN-discovered
    /// peer-only workers.
    #[allow(clippy::too_many_arguments)]
    pub async fn new(
        local: Option<Arc<dyn TtsBackend>>,
        local_allowed: &[String],
        peer_urls: &[String],
        peer_token: &str,
        discover_peers: bool,
        discovery_port: u16,
        self_port: u16,
        logf: Option<LogFunc>,
    ) -> Arc<Self> {
        Self::new_with_ownership(
            local,
            true,
            local_allowed,
            peer_urls,
            peer_token,
            discover_peers,
            discovery_port,
            self_port,
            logf,
        )
        .await
    }

    #[allow(clippy::too_many_arguments)]
    pub(crate) async fn new_with_ownership(
        local: Option<Arc<dyn TtsBackend>>,
        own_local: bool,
        local_allowed: &[String],
        peer_urls: &[String],
        peer_token: &str,
        discover_peers: bool,
        discovery_port: u16,
        self_port: u16,
        logf: Option<LogFunc>,
    ) -> Arc<Self> {
        let logf = logf.unwrap_or_else(default_logf);
        let (norm_local, local_set) = normalize_composite_families(local_allowed);
        let token = peer_token.trim().to_string();
        let self_ips = collect_self_ips();

        let mut peers = BTreeMap::new();
        for raw_url in peer_urls {
            let Ok(norm_url) = normalize_endpoint(raw_url) else {
                continue;
            };
            if norm_url.is_empty() || is_self_url(&norm_url, self_port, &self_ips) {
                continue;
            }
            if peers.contains_key(&norm_url) {
                continue;
            }
            match Client::new(&norm_url, &token).await {
                Ok(client) => {
                    (logf)(&format!(
                        "[Worker-TTS-Peer] Registered static TTS peer: {norm_url}"
                    ));
                    peers.insert(
                        norm_url.clone(),
                        Arc::new(TtsPeerEntry {
                            name: host_from_endpoint(&norm_url),
                            url: norm_url,
                            is_static: true,
                            client,
                        }),
                    );
                }
                Err(err) => {
                    (logf)(&format!(
                        "[Worker-TTS-Peer] Failed to initialize static peer {norm_url}: {err}"
                    ));
                }
            }
        }

        let this = Arc::new(Self {
            local,
            own_local,
            local_allowed: norm_local,
            local_allowed_set: local_set,
            peer_token: token,
            self_port,
            self_ips,
            logf,
            runtime_handle: tokio::runtime::Handle::try_current().ok(),
            state: Arc::new(RwLock::new(PeerState {
                peers,
                blends: Vec::new(),
                closed: false,
                cancel_tx: None,
                discover_handle: None,
            })),
        });

        if discover_peers && discovery_port > 0 {
            let (tx, rx) = watch::channel(false);
            let bg = this.clone();
            let handle = tokio::spawn(async move {
                bg.peer_discovery_loop(rx, discovery_port).await;
            });
            let mut st = this.state.write();
            st.cancel_tx = Some(tx);
            st.discover_handle = Some(handle);
        }

        this
    }

    /// Runs an async future synchronously via a scoped thread driving the captured runtime handle.
    fn block_on_sync<F, T>(&self, fut: F) -> T
    where
        F: std::future::Future<Output = T> + Send,
        T: Send,
    {
        let handle = self.runtime_handle.clone();
        std::thread::scope(|s| {
            s.spawn(move || {
                if let Some(h) = handle {
                    h.block_on(fut)
                } else {
                    tokio::runtime::Builder::new_current_thread()
                        .enable_all()
                        .build()
                        .expect("build temp runtime")
                        .block_on(fut)
                }
            })
            .join()
            .expect("peer sync bridge thread panicked")
        })
    }

    async fn peer_discovery_loop(
        self: Arc<Self>,
        mut cancel: watch::Receiver<bool>,
        discovery_port: u16,
    ) {
        self.discover_peers_once(discovery_port).await;
        let mut ticker = tokio::time::interval(PEER_DISCOVERY_INTERVAL);
        ticker.tick().await;
        loop {
            tokio::select! {
                _ = cancel.changed() => {
                    if *cancel.borrow() {
                        break;
                    }
                }
                _ = ticker.tick() => {
                    self.discover_peers_once(discovery_port).await;
                }
            }
        }
    }

    async fn discover_peers_once(&self, discovery_port: u16) {
        let Ok(beacons) = discover_peer_servers(discovery_port, Duration::from_millis(1200)).await
        else {
            return;
        };
        for b in beacons {
            if !b.capabilities.tts {
                continue;
            }
            if !b.role.is_empty() && !b.role.eq_ignore_ascii_case("peer") {
                continue;
            }
            let Ok(norm_url) = normalize_endpoint(&b.url) else {
                continue;
            };
            if norm_url.is_empty() || is_self_url(&norm_url, self.self_port, &self.self_ips) {
                continue;
            }
            {
                let st = self.state.read();
                if st.closed || st.peers.contains_key(&norm_url) {
                    continue;
                }
            }
            let Ok(client) = Client::new(&norm_url, &self.peer_token).await else {
                continue;
            };
            let name = first_non_empty(&[&b.name, &host_from_endpoint(&norm_url)]);
            let entry = Arc::new(TtsPeerEntry {
                url: norm_url.clone(),
                name: name.clone(),
                is_static: false,
                client,
            });
            let blends_copy = {
                let mut st = self.state.write();
                if st.closed || st.peers.contains_key(&norm_url) {
                    None
                } else {
                    st.peers.insert(norm_url.clone(), entry.clone());
                    Some(st.blends.clone())
                }
            };
            let Some(blends_copy) = blends_copy else {
                entry.client.close().await;
                continue;
            };
            (self.logf)(&format!(
                "[Worker-TTS-Peer] Discovered peer-only TTS worker {name:?} at {norm_url} (models={:?})",
                b.allowed_tts_models
            ));
            if !blends_copy.is_empty() {
                self.sync_blends_to_peer(&entry, &blends_copy).await;
            }
        }
    }

    fn sorted_peers(&self) -> Vec<Arc<TtsPeerEntry>> {
        let mut out: Vec<Arc<TtsPeerEntry>> = self.state.read().peers.values().cloned().collect();
        out.sort_by(|a, b| {
            b.is_static
                .cmp(&a.is_static)
                .then_with(|| a.url.cmp(&b.url))
        });
        out
    }

    fn is_local_family(&self, fam: &str) -> bool {
        if self.local_allowed_set.is_empty() {
            return true;
        }
        self.local_allowed_set
            .contains(&normalize_composite_family(fam))
    }

    fn select_peer_for_family(&self, fam: &str) -> Option<Arc<TtsPeerEntry>> {
        let norm = normalize_composite_family(fam);
        if norm.is_empty() {
            return None;
        }
        let mut fallback = None;
        for p in self.sorted_peers() {
            let (conn, info, _) = p.client.status();
            if !conn || !peer_supports_family(&info, &norm) {
                continue;
            }
            if peer_has_family_ready(&info, &norm) {
                return Some(p);
            }
            if fallback.is_none() {
                fallback = Some(p);
            }
        }
        fallback
    }

    fn lookup_blend(&self, voice_id: &str) -> Option<CustomVoiceBlend> {
        let clean = voice_id.trim();
        if clean.is_empty() {
            return None;
        }
        let st = self.state.read();
        for b in &st.blends {
            if b.id.trim().eq_ignore_ascii_case(clean)
                || blend_content_id(b).eq_ignore_ascii_case(clean)
            {
                return Some(b.clone());
            }
        }
        None
    }

    async fn sync_blends_to_peer(&self, peer: &TtsPeerEntry, blends: &[CustomVoiceBlend]) {
        let (conn, info, _) = peer.client.status();
        if !conn {
            return;
        }
        let peer_fams = peer_allowed_families(&info);
        if peer_fams.is_empty() {
            return;
        }
        let peer_blends = filter_blends_for_families(blends, &peer_fams);
        let mut keep_loaded = Vec::new();
        for fam in &info.loaded_families {
            let norm = normalize_composite_family(fam);
            if !norm.is_empty() && !self.is_local_family(&norm) {
                keep_loaded.push(norm);
            }
        }
        let _ = tokio::time::timeout(
            Duration::from_secs(5),
            peer.client.ensure_models(EnsureModelsRequest {
                tts_models: keep_loaded,
                custom_blends: peer_blends,
                ..Default::default()
            }),
        )
        .await;
    }

    /// Closes peer discovery, peer HTTP clients, and the local backend (if owned).
    pub async fn close_async(&self) -> Result<(), String> {
        let (cancel_tx, handle, peers) = {
            let mut st = self.state.write();
            if st.closed {
                return Ok(());
            }
            st.closed = true;
            let cancel = st.cancel_tx.take();
            let handle = st.discover_handle.take();
            let peers: Vec<Arc<TtsPeerEntry>> = st.peers.values().cloned().collect();
            (cancel, handle, peers)
        };
        if let Some(tx) = cancel_tx {
            let _ = tx.send(true);
        }
        if let Some(h) = handle {
            let _ = h.await;
        }
        for p in peers {
            p.client.close().await;
        }
        if self.own_local {
            if let Some(ref local) = self.local {
                return local.close();
            }
        }
        Ok(())
    }
}

#[async_trait]
impl TtsBackend for CompositeTtsBackend {
    fn allowed_tts_models(&self) -> Option<Vec<String>> {
        if self.local_allowed.is_empty() {
            return None;
        }
        let mut seen = HashSet::new();
        let mut out = Vec::new();
        for fam in &self.local_allowed {
            if seen.insert(fam.clone()) {
                out.push(fam.clone());
            }
        }
        for p in self.sorted_peers() {
            let (conn, info, _) = p.client.status();
            if !conn {
                continue;
            }
            for fam in peer_allowed_families(&info) {
                if seen.insert(fam.clone()) {
                    out.push(fam);
                }
            }
        }
        Some(out)
    }

    fn synthesize(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
    ) -> Result<(Vec<f32>, u32), String> {
        let fam = infer_tts_family_from_voice(voice_id);
        if self.is_local_family(&fam) {
            let Some(ref local) = self.local else {
                return Err("TTS model not found".to_string());
            };
            return local.synthesize(text, voice_id, speed);
        }
        let peer = self
            .select_peer_for_family(&fam)
            .ok_or_else(|| format!("no connected peer TTS worker supports family {fam:?}"))?;
        let payload = SynthesizeRequest {
            text: text.to_string(),
            voice_id: voice_id.to_string(),
            speed,
            stream: false,
            blend: self.lookup_blend(voice_id),
        };
        let raw = serde_json::to_vec(&payload).map_err(|e| e.to_string())?;
        self.block_on_sync(async move {
            let resp = tokio::time::timeout(
                Duration::from_secs(90),
                peer.client.do_stream_request(
                    reqwest::Method::POST,
                    "/v1/tts/synthesize",
                    Some(axum::body::Bytes::from(raw)),
                    Some("application/json"),
                    &[],
                ),
            )
            .await
            .map_err(|_| "peer synthesis timed out".to_string())?
            .map_err(|e| e.to_string())?;

            let resp = check_peer_synth_response(&peer.client, resp).await?;
            let body = resp.bytes().await.map_err(|e| e.to_string())?;
            let mut cursor = Cursor::new(body);
            match read_pcm_frame(&mut cursor)
                .map_err(|e| format!("read peer {} PCM frame: {e}", peer.name))?
            {
                Some((samples, sr)) => Ok((samples, sr)),
                None => Err(format!("read peer {} PCM frame: unexpected EOF", peer.name)),
            }
        })
    }

    fn synthesize_stream(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        on_chunk: &mut dyn FnMut(&[f32], u32) -> bool,
    ) -> Result<(), String> {
        let fam = infer_tts_family_from_voice(voice_id);
        if self.is_local_family(&fam) {
            let Some(ref local) = self.local else {
                return Err("TTS model not found".to_string());
            };
            return local.synthesize_stream(text, voice_id, speed, on_chunk);
        }
        let peer = self
            .select_peer_for_family(&fam)
            .ok_or_else(|| format!("no connected peer TTS worker supports family {fam:?}"))?;
        let payload = SynthesizeRequest {
            text: text.to_string(),
            voice_id: voice_id.to_string(),
            speed,
            stream: true,
            blend: self.lookup_blend(voice_id),
        };
        let raw = serde_json::to_vec(&payload).map_err(|e| e.to_string())?;
        let body_bytes = self.block_on_sync(async move {
            let resp = tokio::time::timeout(
                Duration::from_secs(120),
                peer.client.do_stream_request(
                    reqwest::Method::POST,
                    "/v1/tts/synthesize",
                    Some(axum::body::Bytes::from(raw)),
                    Some("application/json"),
                    &[],
                ),
            )
            .await
            .map_err(|_| "peer stream synthesis timed out".to_string())?
            .map_err(|e| e.to_string())?;

            let resp = check_peer_synth_response(&peer.client, resp).await?;
            resp.bytes().await.map_err(|e| e.to_string())
        })?;

        let mut cursor = Cursor::new(body_bytes);
        loop {
            match read_pcm_frame(&mut cursor).map_err(|e| format!("read peer stream frame: {e}"))? {
                Some((samples, sr)) => {
                    if samples.is_empty() {
                        continue;
                    }
                    if !on_chunk(&samples, sr) {
                        return Ok(());
                    }
                }
                None => return Ok(()),
            }
        }
    }

    async fn ensure_model(
        &self,
        family: &str,
        on_progress: Option<ProgressCallback>,
    ) -> Result<ModelState, String> {
        let fam = normalize_composite_family(family);
        if self.is_local_family(&fam) {
            let Some(ref local) = self.local else {
                return Err("TTS model not found".to_string());
            };
            return local.ensure_model(&fam, on_progress).await;
        }
        let peer = self
            .select_peer_for_family(&fam)
            .ok_or_else(|| format!("no connected peer TTS worker supports family {fam:?}"))?;
        let peer_blends = {
            let st = self.state.read();
            filter_blends_for_families(&st.blends, std::slice::from_ref(&fam))
        };
        let info = peer
            .client
            .ensure_models(EnsureModelsRequest {
                tts_models: vec![fam.clone()],
                custom_blends: peer_blends,
                ..Default::default()
            })
            .await
            .map_err(|e| format!("peer {} ensure {fam}: {e}", peer.name))?;

        let key = model_key(MODEL_KIND_TTS, &fam);
        if let Some(ref cb) = on_progress {
            if let Some(st) = info.models.get(&key) {
                cb(
                    st.progress_pct,
                    &format!(
                        "Peer {}: {}",
                        peer.name,
                        first_non_empty(&[&st.status, "queued"])
                    ),
                );
            } else {
                cb(0, &format!("Peer {}: queued {fam}", peer.name));
            }
        }

        let mut last_pct = -1i32;
        let mut last_status = String::new();
        loop {
            let cur_info = peer.client.info();
            if let Some(st) = cur_info.models.get(&key) {
                if st.status == MODEL_STATUS_READY {
                    return Ok(annotate_peer_model_state(st.clone(), &peer.name));
                }
                if st.status == MODEL_STATUS_ERROR {
                    let msg = first_non_empty(&[&st.error, "peer model installation failed"]);
                    return Err(format!("peer {} {fam} failed: {msg}", peer.name));
                }
                if let Some(ref cb) = on_progress {
                    if st.progress_pct != last_pct || st.status != last_status {
                        last_pct = st.progress_pct;
                        last_status = st.status.clone();
                        cb(
                            st.progress_pct,
                            &format!(
                                "Peer {}: {} {}",
                                peer.name,
                                st.status,
                                first_non_empty(&[&st.display_name, &fam])
                            ),
                        );
                    }
                }
            } else if cur_info.state == STATE_READY && peer_has_family_ready(&cur_info, &fam) {
                return Ok(annotate_peer_model_state(
                    ModelState {
                        kind: MODEL_KIND_TTS.to_string(),
                        id: fam.clone(),
                        display_name: display_name_for_tts_family(&fam),
                        status: MODEL_STATUS_READY.to_string(),
                        progress_pct: 100,
                        loaded: true,
                        ..Default::default()
                    },
                    &peer.name,
                ));
            }

            tokio::time::sleep(PEER_ENSURE_POLL_DELAY).await;
            if let Err(err) = peer.client.refresh_info(Duration::from_secs(4)).await {
                if err.is_offline() || matches!(err, RemoteError::Unauthorized) {
                    return Err(format!(
                        "peer {} offline while ensuring {fam}: {err}",
                        peer.name
                    ));
                }
            }
        }
    }

    fn inspect_models(&self) -> Vec<ModelState> {
        let mut out = Vec::new();
        let mut local_seen = HashSet::new();
        if let Some(ref local) = self.local {
            for mut m in local.inspect_models() {
                let norm = normalize_composite_family(&m.id);
                if norm.is_empty() || !local_seen.insert(norm.clone()) {
                    continue;
                }
                m.id = norm;
                out.push(m);
            }
        }

        let mut peer_best: BTreeMap<String, ModelState> = BTreeMap::new();
        let mut peer_order = Vec::new();
        for p in self.sorted_peers() {
            let (conn, info, _) = p.client.status();
            if !conn {
                continue;
            }
            for fam in peer_allowed_families(&info) {
                if self.is_local_family(&fam) || local_seen.contains(&fam) {
                    continue;
                }
                let mut cand = info
                    .models
                    .get(&model_key(MODEL_KIND_TTS, &fam))
                    .cloned()
                    .unwrap_or_else(|| ModelState {
                        kind: MODEL_KIND_TTS.to_string(),
                        id: fam.clone(),
                        display_name: display_name_for_tts_family(&fam),
                        status: MODEL_STATUS_NOT_INSTALLED.to_string(),
                        loaded: false,
                        ..Default::default()
                    });
                cand.kind = MODEL_KIND_TTS.to_string();
                cand.id = fam.clone();
                cand = annotate_peer_model_state(cand, &p.name);

                match peer_best.get(&fam) {
                    None => {
                        peer_order.push(fam.clone());
                        peer_best.insert(fam, cand);
                    }
                    Some(prev) => {
                        if prev.status != MODEL_STATUS_READY && cand.status == MODEL_STATUS_READY {
                            peer_best.insert(fam, cand);
                        }
                    }
                }
            }
        }
        for fam in peer_order {
            if let Some(st) = peer_best.remove(&fam) {
                out.push(st);
            }
        }
        out
    }

    fn sync_blends(&self, blends: &[CustomVoiceBlend]) -> Result<(), String> {
        self.state.write().blends = blends.to_vec();
        let mut first_err: Option<String> = None;
        if let Some(ref local) = self.local {
            let res = if self.local_allowed.is_empty() {
                local.sync_blends(blends)
            } else {
                let local_blends = filter_blends_for_families(blends, &self.local_allowed);
                local.sync_blends(&local_blends)
            };
            if let Err(err) = res {
                first_err = Some(err);
            }
        }
        let peers = self.sorted_peers();
        if !peers.is_empty() {
            let owned_blends = blends.to_vec();
            let state = self.state.clone();
            let local_allowed_set = self.local_allowed_set.clone();
            let spawn_sync = async move {
                let _ = state;
                for p in peers {
                    let (conn, info, _) = p.client.status();
                    if !conn {
                        continue;
                    }
                    let peer_fams = peer_allowed_families(&info);
                    if peer_fams.is_empty() {
                        continue;
                    }
                    let peer_blends = filter_blends_for_families(&owned_blends, &peer_fams);
                    let keep_loaded: Vec<String> = info
                        .loaded_families
                        .iter()
                        .map(|f| normalize_composite_family(f))
                        .filter(|f| {
                            !f.is_empty()
                                && !local_allowed_set.is_empty()
                                && !local_allowed_set.contains(f)
                        })
                        .collect();
                    let _ = tokio::time::timeout(
                        Duration::from_secs(5),
                        p.client.ensure_models(EnsureModelsRequest {
                            tts_models: keep_loaded,
                            custom_blends: peer_blends,
                            ..Default::default()
                        }),
                    )
                    .await;
                }
            };
            if let Some(ref h) = self.runtime_handle {
                h.spawn(spawn_sync);
            }
        }
        match first_err {
            Some(e) => Err(e),
            None => Ok(()),
        }
    }

    async fn check_updates(&self) -> Result<Vec<ModelUpdateInfo>, String> {
        let mut out = Vec::new();
        let mut seen = HashSet::new();
        let mut first_err: Option<String> = None;

        if let Some(ref local) = self.local {
            match local.check_updates().await {
                Ok(local_updates) => {
                    for mut u in local_updates {
                        let norm = normalize_composite_family(&u.id);
                        if norm.is_empty()
                            || !self.is_local_family(&norm)
                            || !seen.insert(norm.clone())
                        {
                            continue;
                        }
                        u.id = norm;
                        out.push(u);
                    }
                }
                Err(err) => first_err = Some(err),
            }
        }

        for p in self.sorted_peers() {
            let (conn, _, _) = p.client.status();
            if !conn {
                continue;
            }
            let p_info =
                match tokio::time::timeout(Duration::from_secs(15), p.client.check_updates()).await
                {
                    Ok(Ok(info)) => info,
                    Ok(Err(e)) => {
                        if first_err.is_none() {
                            first_err = Some(e.to_string());
                        }
                        continue;
                    }
                    Err(_) => {
                        if first_err.is_none() {
                            first_err = Some(format!("peer {} check_updates timed out", p.name));
                        }
                        continue;
                    }
                };
            for fam in peer_allowed_families(&p_info) {
                if self.is_local_family(&fam) || seen.contains(&fam) {
                    continue;
                }
                let Some(st) = p_info.models.get(&model_key(MODEL_KIND_TTS, &fam)) else {
                    continue;
                };
                seen.insert(fam.clone());
                out.push(ModelUpdateInfo {
                    id: fam.clone(),
                    display_name: first_non_empty(&[
                        &st.display_name,
                        &display_name_for_tts_family(&fam),
                    ]),
                    update_available: st.update_available,
                    reason: st.update_reason.clone(),
                });
            }
        }

        if let Some(e) = first_err {
            if out.is_empty() {
                return Err(e);
            }
        }
        Ok(out)
    }

    async fn apply_updates(
        &self,
        families: &[String],
        on_progress: Option<ProgressCallback>,
    ) -> Result<(), String> {
        let mut local_fams = Vec::new();
        let mut peer_needed: BTreeMap<String, Arc<TtsPeerEntry>> = BTreeMap::new();
        for raw in families {
            let fam = normalize_composite_family(raw);
            if fam.is_empty() {
                continue;
            }
            if self.is_local_family(&fam) {
                if !local_fams.contains(&fam) {
                    local_fams.push(fam);
                }
                continue;
            }
            if let Some(p) = self.select_peer_for_family(&fam) {
                peer_needed.insert(p.url.clone(), p);
            }
        }

        let mut first_err: Option<String> = None;
        if !local_fams.is_empty() {
            if let Some(ref local) = self.local {
                if let Err(err) = local.apply_updates(&local_fams, on_progress.clone()).await {
                    first_err = Some(err);
                }
            }
        }
        for p in peer_needed.values() {
            if let Some(ref cb) = on_progress {
                cb(50, &format!("Updating peer {}", p.name));
            }
            if let Err(err) = p.client.apply_updates().await {
                if first_err.is_none() {
                    first_err = Some(err.to_string());
                }
            }
        }
        match first_err {
            Some(e) => Err(e),
            None => Ok(()),
        }
    }

    fn voices(&self) -> Vec<String> {
        let mut seen = HashSet::new();
        let mut out = Vec::new();
        let mut add = |v: &str| {
            let clean = v.trim();
            if !clean.is_empty() && seen.insert(clean.to_string()) {
                out.push(clean.to_string());
            }
        };
        if let Some(ref local) = self.local {
            for v in local.voices() {
                add(&v);
            }
        }
        for p in self.sorted_peers() {
            let (conn, info, _) = p.client.status();
            if !conn {
                continue;
            }
            for v in &info.voices {
                if self.is_local_family(&infer_tts_family_from_voice(v)) {
                    continue;
                }
                add(v);
            }
        }
        out
    }

    fn num_speakers(&self) -> i32 {
        let voices = self.voices();
        if !voices.is_empty() {
            return voices.len() as i32;
        }
        self.local.as_ref().map(|l| l.num_speakers()).unwrap_or(0)
    }

    fn loaded_families(&self) -> Vec<String> {
        let mut seen = HashSet::new();
        let mut out = Vec::new();
        let mut add = |f: &str| {
            let norm = normalize_composite_family(f);
            if !norm.is_empty() && seen.insert(norm.clone()) {
                out.push(norm);
            }
        };
        if let Some(ref local) = self.local {
            for f in local.loaded_families() {
                add(&f);
            }
        }
        for p in self.sorted_peers() {
            let (conn, info, _) = p.client.status();
            if !conn {
                continue;
            }
            for f in &info.loaded_families {
                if !self.is_local_family(f) {
                    add(f);
                }
            }
        }
        out
    }

    fn provider(&self) -> String {
        let local_prov = self
            .local
            .as_ref()
            .map(|l| l.provider().trim().to_string())
            .unwrap_or_default();
        let mut peer_descs = Vec::new();
        for p in self.sorted_peers() {
            let (conn, info, _) = p.client.status();
            if !conn {
                continue;
            }
            let fams = peer_allowed_families(&info);
            if !fams.is_empty() {
                peer_descs.push(format!("{} [{}]", p.name, fams.join(",")));
            } else {
                peer_descs.push(p.name.clone());
            }
        }
        if peer_descs.is_empty() {
            return local_prov;
        }
        if local_prov.is_empty() {
            format!("Peers: {}", peer_descs.join(", "))
        } else {
            format!("{local_prov} + Peers({})", peer_descs.join("; "))
        }
    }

    fn close(&self) -> Result<(), String> {
        let (cancel_tx, peers) = {
            let mut st = self.state.write();
            if st.closed {
                return Ok(());
            }
            st.closed = true;
            let cancel = st.cancel_tx.take();
            let peers: Vec<Arc<TtsPeerEntry>> = st.peers.values().cloned().collect();
            (cancel, peers)
        };
        if let Some(tx) = cancel_tx {
            let _ = tx.send(true);
        }
        if let Some(ref h) = self.runtime_handle {
            for p in peers {
                let cli = p.client.clone();
                h.spawn(async move {
                    cli.close().await;
                });
            }
        }
        if self.own_local {
            if let Some(ref local) = self.local {
                return local.close();
            }
        }
        Ok(())
    }
}

async fn check_peer_synth_response(
    cli: &Client,
    resp: reqwest::Response,
) -> Result<reqwest::Response, String> {
    if resp.status().is_success() {
        return Ok(resp);
    }
    let status = resp.status();
    let body = resp.bytes().await.unwrap_or_default();
    let limited = &body[..body.len().min(4 << 20)];
    if status == reqwest::StatusCode::SERVICE_UNAVAILABLE {
        if let Ok(info) = serde_json::from_slice::<InfoResponse>(limited) {
            if !info.state.is_empty() {
                cli.update_info_from_response(info);
            }
        }
        return Err(RemoteError::ModelNotReady.to_string());
    }
    if let Ok(err_obj) = serde_json::from_slice::<serde_json::Value>(limited) {
        if let Some(msg) = err_obj.get("error").and_then(|v| v.as_str()) {
            if !msg.trim().is_empty() {
                return Err(msg.to_string());
            }
        }
    }
    let raw_msg = String::from_utf8_lossy(limited).trim().to_string();
    if !raw_msg.is_empty() {
        Err(raw_msg)
    } else {
        Err(format!("peer HTTP {}", status.as_u16()))
    }
}

fn normalize_composite_family(fam: &str) -> String {
    let norm = fam.trim().to_ascii_lowercase();
    if norm == MODEL_KOKORO_INTL {
        MODEL_KOKORO.to_string()
    } else {
        norm
    }
}

fn normalize_composite_families(raw: &[String]) -> (Vec<String>, HashSet<String>) {
    let mut out = Vec::new();
    let mut set = HashSet::new();
    for entry in raw {
        let norm = normalize_composite_family(entry);
        if norm.is_empty() || !set.insert(norm.clone()) {
            continue;
        }
        out.push(norm);
    }
    (out, set)
}

fn collect_self_ips() -> HashSet<String> {
    let mut ips = HashSet::new();
    ips.insert("127.0.0.1".to_string());
    ips.insert("::1".to_string());
    ips.insert("localhost".to_string());
    for addr in crate::config::local_bound_addresses(8770) {
        if let Ok(u) = Url::parse(&addr.url) {
            if let Some(h) = u.host_str() {
                ips.insert(h.to_ascii_lowercase());
            }
        }
    }
    ips
}

fn host_from_endpoint(endpoint: &str) -> String {
    Url::parse(endpoint)
        .ok()
        .and_then(|u| u.host_str().map(|s| s.to_string()))
        .filter(|s| !s.trim().is_empty())
        .unwrap_or_else(|| endpoint.to_string())
}

fn is_self_url(endpoint: &str, self_port: u16, self_ips: &HashSet<String>) -> bool {
    if self_port == 0 {
        return false;
    }
    let Ok(u) = Url::parse(endpoint) else {
        return false;
    };
    let Some(host) = u.host_str() else {
        return false;
    };
    let Some(port) = u.port() else {
        return false;
    };
    if port != self_port {
        return false;
    }
    self_ips.contains(&host.trim().to_ascii_lowercase())
}

fn first_non_empty(vals: &[&str]) -> String {
    for v in vals {
        let t = v.trim();
        if !t.is_empty() {
            return t.to_string();
        }
    }
    String::new()
}

fn peer_allowed_families(info: &InfoResponse) -> Vec<String> {
    if !info.capabilities.tts {
        return Vec::new();
    }
    if !info.allowed_tts_models.is_empty() {
        return normalize_composite_families(&info.allowed_tts_models).0;
    }
    let mut raw = Vec::new();
    for m in info.models.values() {
        if m.kind == MODEL_KIND_TTS && !m.id.trim().is_empty() {
            raw.push(m.id.clone());
        }
    }
    raw.extend(info.loaded_families.iter().cloned());
    normalize_composite_families(&raw).0
}

fn peer_supports_family(info: &InfoResponse, fam: &str) -> bool {
    let norm = normalize_composite_family(fam);
    if norm.is_empty() || !info.capabilities.tts {
        return false;
    }
    peer_allowed_families(info).iter().any(|f| f == &norm)
}

fn peer_has_family_ready(info: &InfoResponse, fam: &str) -> bool {
    let norm = normalize_composite_family(fam);
    if let Some(st) = info.models.get(&model_key(MODEL_KIND_TTS, &norm)) {
        if st.status == MODEL_STATUS_READY {
            return true;
        }
    }
    info.loaded_families
        .iter()
        .any(|lf| normalize_composite_family(lf) == norm)
}

fn display_name_for_tts_family(fam: &str) -> String {
    model_spec_by_id(fam)
        .map(|s| s.short_name.to_string())
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| fam.to_string())
}

fn annotate_peer_model_state(mut st: ModelState, peer_name: &str) -> ModelState {
    let prov = st.provider.trim();
    let suffix = format!(" (peer: {peer_name})");
    if prov.is_empty() {
        st.provider = format!("CPU{suffix}");
    } else if !prov.contains("peer:") {
        st.provider = format!("{prov}{suffix}");
    }
    if st.display_name.trim().is_empty() {
        st.display_name = display_name_for_tts_family(&st.id);
    }
    st
}

fn filter_blends_for_families(
    blends: &[CustomVoiceBlend],
    allowed: &[String],
) -> Vec<CustomVoiceBlend> {
    if blends.is_empty() || allowed.is_empty() {
        return Vec::new();
    }
    let allowed_set: HashSet<String> = allowed
        .iter()
        .map(|f| normalize_composite_family(f))
        .collect();
    blends
        .iter()
        .filter(|b| {
            let mut fam = normalize_composite_family(&b.family);
            if fam.is_empty() {
                fam = MODEL_KOKORO.to_string();
            }
            allowed_set.contains(&fam)
        })
        .cloned()
        .collect()
}

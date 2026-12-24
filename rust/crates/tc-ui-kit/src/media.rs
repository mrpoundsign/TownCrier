//! LRU-bounded async image caches for user avatars, chat emotes (with GIF animation timing),
//! and plugin/curated icons. Enforces HTTPS-only (unless `allow_http` for loopback tests) and size caps.
//!
//! Mirrors Go `internal/ui/avatar_cache.go`, `emote_cache.go`, `emote_anim.go`, and `plugin_image_cache.go`.

use std::collections::HashSet;
use std::io::Cursor;
use std::num::NonZeroUsize;
use std::sync::Arc;
use std::time::{Duration, Instant};

use egui::{ColorImage, Context, TextureHandle, TextureOptions};
use image::codecs::gif::GifDecoder;
use image::{AnimationDecoder, ImageReader};
use lru::LruCache;
use parking_lot::Mutex;
use url::Url;

pub const AVATAR_CACHE_MAX_ENTRIES: usize = 256;
pub const EMOTE_CACHE_MAX_ENTRIES: usize = 512;
pub const PLUGIN_IMAGE_CACHE_MAX_ENTRIES: usize = 64;
pub const MAX_IMAGE_DOWNLOAD_BYTES: usize = 2 * 1024 * 1024;
pub const MAX_ANIM_FRAMES: usize = 120;

/// Single decoded animation frame with display duration.
#[derive(Clone)]
pub struct AnimFrame {
    pub image: ColorImage,
    pub delay: Duration,
}

/// Decoded static or animated image stored inside an LRU cache.
#[derive(Clone)]
pub enum CachedImage {
    Static(ColorImage),
    Animated(Vec<AnimFrame>),
}

impl CachedImage {
    pub fn first_frame(&self) -> &ColorImage {
        match self {
            Self::Static(img) => img,
            Self::Animated(frames) => &frames[0].image,
        }
    }

    pub fn byte_size(&self) -> usize {
        match self {
            Self::Static(img) => img.pixels().len() * 4,
            Self::Animated(frames) => frames.iter().map(|f| f.image.pixels().len() * 4).sum(),
        }
    }

    pub fn is_animated(&self) -> bool {
        matches!(self, Self::Animated(frames) if frames.len() > 1)
    }
}

/// Validates an external image URL (HTTPS-only unless `allow_http` is enabled for loopback tests).
pub fn validate_image_url(raw: &str, allow_http: bool) -> Result<Url, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Err("empty image URL".into());
    }
    let parsed = Url::parse(trimmed).map_err(|e| format!("invalid image URL: {e}"))?;
    let scheme = parsed.scheme().to_ascii_lowercase();
    if scheme != "https" && !(allow_http && scheme == "http") {
        return Err("image URLs must use https://".into());
    }
    if parsed.host_str().unwrap_or("").is_empty() {
        return Err("image URL missing host".into());
    }
    if !parsed.username().is_empty() || parsed.password().is_some() {
        return Err("embedded credentials in image URLs are disallowed".into());
    }
    Ok(parsed)
}

/// Decodes PNG, JPEG, WebP, or animated GIF bytes into a [`CachedImage`].
pub fn decode_image_bytes(bytes: &[u8]) -> Result<CachedImage, String> {
    if bytes.is_empty() {
        return Err("empty image payload".into());
    }
    if bytes.len() > MAX_IMAGE_DOWNLOAD_BYTES {
        return Err("image exceeds maximum allowed size".into());
    }

    // Attempt animated GIF decode first when magic bytes match GIF87a/GIF89a
    if bytes.starts_with(b"GIF87a") || bytes.starts_with(b"GIF89a") {
        if let Ok(decoder) = GifDecoder::new(Cursor::new(bytes)) {
            let mut frames = Vec::new();
            for frame_res in decoder.into_frames().take(MAX_ANIM_FRAMES) {
                let frame = frame_res.map_err(|e| format!("gif frame decode failed: {e}"))?;
                let (num, denom) = frame.delay().numer_denom_ms();
                let ms = num.checked_div(denom).unwrap_or(100).max(20);
                let rgba = frame.into_buffer();
                let size = [rgba.width() as usize, rgba.height() as usize];
                let pixels = rgba.into_raw();
                frames.push(AnimFrame {
                    image: ColorImage::from_rgba_unmultiplied(size, &pixels),
                    delay: Duration::from_millis(ms as u64),
                });
            }
            if frames.len() > 1 {
                return Ok(CachedImage::Animated(frames));
            }
            if let Some(single) = frames.into_iter().next() {
                return Ok(CachedImage::Static(single.image));
            }
        }
    }

    let dyn_img = ImageReader::new(Cursor::new(bytes))
        .with_guessed_format()
        .map_err(|e| format!("image format guess failed: {e}"))?
        .decode()
        .map_err(|e| format!("image decode failed: {e}"))?;
    let rgba = dyn_img.to_rgba8();
    let size = [rgba.width() as usize, rgba.height() as usize];
    let pixels = rgba.into_raw();
    Ok(CachedImage::Static(ColorImage::from_rgba_unmultiplied(
        size, &pixels,
    )))
}

/// Computes the current frame index for an animated emote given elapsed time.
pub fn animation_frame_index(delays: &[Duration], elapsed: Duration) -> usize {
    if delays.is_empty() {
        return 0;
    }
    let total_ms: u64 = delays.iter().map(|d| d.as_millis() as u64).sum();
    if total_ms == 0 {
        return 0;
    }
    let mut pos = (elapsed.as_millis() as u64) % total_ms;
    for (idx, d) in delays.iter().enumerate() {
        let dm = (d.as_millis() as u64).max(1);
        if pos < dm {
            return idx;
        }
        pos -= dm;
    }
    delays.len() - 1
}

/// Thread-safe LRU cache holding decoded images and lazy GPU texture handles.
pub struct ImageCache {
    name: &'static str,
    allow_http: bool,
    entries: Mutex<LruCache<String, CachedImage>>,
    textures: Mutex<LruCache<String, Vec<TextureHandle>>>,
    inflight: Mutex<HashSet<String>>,
    started_at: Instant,
    client: reqwest::Client,
}

impl ImageCache {
    pub fn new(name: &'static str, max_entries: usize) -> Self {
        let cap = NonZeroUsize::new(max_entries.max(1)).unwrap_or(NonZeroUsize::MIN);
        let client = reqwest::Client::builder()
            .timeout(Duration::from_secs(8))
            .build()
            .unwrap_or_default();
        Self {
            name,
            allow_http: false,
            entries: Mutex::new(LruCache::new(cap)),
            textures: Mutex::new(LruCache::new(cap)),
            inflight: Mutex::new(HashSet::new()),
            started_at: Instant::now(),
            client,
        }
    }

    /// Enables HTTP loopback downloads (strictly for local `httptest` / mock server tests).
    pub fn with_allow_http(mut self, allow: bool) -> Self {
        self.allow_http = allow;
        self
    }

    pub fn name(&self) -> &'static str {
        self.name
    }

    pub fn len(&self) -> usize {
        self.entries.lock().len()
    }

    pub fn is_empty(&self) -> bool {
        self.len() == 0
    }

    /// Directly inserts a pre-decoded image (useful for tests and embedded assets).
    pub fn insert(&self, key: impl Into<String>, img: CachedImage) {
        let key = key.into();
        self.textures.lock().pop(&key);
        self.entries.lock().put(key, img);
    }

    /// Returns a cloned decoded image if cached.
    pub fn get_image(&self, key: &str) -> Option<CachedImage> {
        self.entries.lock().get(key).cloned()
    }

    /// Returns a GPU texture handle for `key` (picking the active animation frame when animated),
    /// or triggers an async background fetch on `rt` and returns `None` until ready.
    pub fn get_or_fetch_texture(
        self: &Arc<Self>,
        ctx: &Context,
        rt: &tokio::runtime::Handle,
        url: &str,
    ) -> Option<TextureHandle> {
        let trimmed = url.trim();
        if trimmed.is_empty() {
            return None;
        }

        if let Some(cached) = self.entries.lock().get(trimmed).cloned() {
            let mut tex_map = self.textures.lock();
            if let Some(handles) = tex_map.get(trimmed) {
                if let CachedImage::Animated(ref frames) = cached {
                    let delays: Vec<Duration> = frames.iter().map(|f| f.delay).collect();
                    let idx = animation_frame_index(&delays, self.started_at.elapsed())
                        .min(handles.len().saturating_sub(1));
                    ctx.request_repaint_after(Duration::from_millis(33));
                    return Some(handles[idx].clone());
                }
                return handles.first().cloned();
            }

            let handles = match cached {
                CachedImage::Static(img) => {
                    vec![ctx.load_texture(
                        format!("{}:{trimmed}", self.name),
                        img,
                        TextureOptions::LINEAR,
                    )]
                }
                CachedImage::Animated(frames) => frames
                    .into_iter()
                    .enumerate()
                    .map(|(i, f)| {
                        ctx.load_texture(
                            format!("{}:{trimmed}#{i}", self.name),
                            f.image,
                            TextureOptions::LINEAR,
                        )
                    })
                    .collect(),
            };
            let first = handles.first().cloned();
            tex_map.put(trimmed.to_string(), handles);
            return first;
        }

        // Skip external network fetches during unit tests unless explicitly allowed via allow_http
        if cfg!(test) && !self.allow_http {
            return None;
        }
        if validate_image_url(trimmed, self.allow_http).is_err() {
            return None;
        }
        {
            let mut inflight = self.inflight.lock();
            if !inflight.insert(trimmed.to_string()) {
                return None;
            }
        }

        let cache = Arc::clone(self);
        let key = trimmed.to_string();
        let repaint_ctx = ctx.clone();
        rt.spawn(async move {
            let fetched = cache.download(&key).await;
            cache.inflight.lock().remove(&key);
            if let Ok(img) = fetched {
                cache.entries.lock().put(key, img);
                repaint_ctx.request_repaint();
            }
        });
        None
    }

    async fn download(&self, url: &str) -> Result<CachedImage, String> {
        let resp = self
            .client
            .get(url)
            .send()
            .await
            .map_err(|e| format!("image request failed: {e}"))?;
        if !resp.status().is_success() {
            return Err(format!("image HTTP {}", resp.status()));
        }
        let bytes = resp
            .bytes()
            .await
            .map_err(|e| format!("image read failed: {e}"))?;
        decode_image_bytes(&bytes)
    }

    pub fn clear(&self) {
        self.entries.lock().clear();
        self.textures.lock().clear();
        self.inflight.lock().clear();
    }
}

/// Shared image cache bundle (avatars, emotes, plugin/curated icons).
#[derive(Clone)]
pub struct MediaCaches {
    pub avatars: Arc<ImageCache>,
    pub emotes: Arc<ImageCache>,
    pub plugins: Arc<ImageCache>,
}

impl Default for MediaCaches {
    fn default() -> Self {
        Self::new()
    }
}

impl MediaCaches {
    pub fn new() -> Self {
        Self {
            avatars: Arc::new(ImageCache::new("avatar", AVATAR_CACHE_MAX_ENTRIES)),
            emotes: Arc::new(ImageCache::new("emote", EMOTE_CACHE_MAX_ENTRIES)),
            plugins: Arc::new(ImageCache::new("plugin", PLUGIN_IMAGE_CACHE_MAX_ENTRIES)),
        }
    }
}

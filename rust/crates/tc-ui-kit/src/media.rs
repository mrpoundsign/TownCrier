//! LRU-bounded async image caches for user avatars, chat emotes (with GIF animation timing),
//! and plugin/curated icons. Enforces HTTPS-only (unless `allow_http` for loopback tests) and size caps.
//!
//! Mirrors Go `internal/ui/avatar_cache.go`, `emote_cache.go`, `emote_anim.go`, and `plugin_image_cache.go`.

use std::collections::HashSet;
use std::io::Cursor;
use std::num::NonZeroUsize;
use std::sync::{Arc, OnceLock};
use std::time::{Duration, Instant};

use egui::{
    Align2, Color32, ColorImage, Context, FontId, RichText, Sense, Stroke, TextureHandle,
    TextureOptions, Ui, Vec2,
};
use image::codecs::gif::GifDecoder;
use image::{AnimationDecoder, ImageReader};
use lru::LruCache;
use parking_lot::Mutex;
use tc_chat::{shift_emote_spans, strip_ctcp_action, EmoteSpan};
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

fn trim_svg_bytes(bytes: &[u8]) -> &[u8] {
    let stripped = bytes.strip_prefix(&[0xEF, 0xBB, 0xBF]).unwrap_or(bytes);
    stripped
        .iter()
        .position(|b| !b.is_ascii_whitespace())
        .map(|i| &stripped[i..])
        .unwrap_or(&[])
}

/// Detects whether raw image bytes represent an SVG document (skipping optional UTF-8 BOM
/// and leading ASCII whitespace).
pub fn is_svg_bytes(bytes: &[u8]) -> bool {
    let trimmed = trim_svg_bytes(bytes);
    if trimmed.is_empty() {
        return false;
    }
    let head_len = trimmed.len().min(1024);
    let head = String::from_utf8_lossy(&trimmed[..head_len]).to_ascii_lowercase();
    head.starts_with("<svg")
        || head.starts_with("<!doctype svg")
        || (head.starts_with("<?xml") && head.contains("<svg"))
}

fn shared_font_resolver() -> &'static resvg::usvg::FontdbResolver {
    static FONT_RESOLVER: OnceLock<resvg::usvg::FontdbResolver> = OnceLock::new();
    FONT_RESOLVER.get_or_init(resvg::usvg::FontdbResolver::system)
}

/// Rasterizes SVG bytes via pure-Rust `resvg` into a premultiplied `egui::ColorImage`.
///
/// Uses a lazy `FontdbResolver::system()` so system fonts are only scanned if an SVG actually
/// contains `<text>` elements.
pub fn rasterize_svg_bytes(
    bytes: &[u8],
    target_px: Option<(u32, u32)>,
) -> Result<ColorImage, String> {
    let bytes = trim_svg_bytes(bytes);
    if bytes.is_empty() {
        return Err("empty SVG payload".into());
    }
    if bytes.len() > MAX_IMAGE_DOWNLOAD_BYTES {
        return Err("SVG exceeds maximum allowed size".into());
    }

    let opts = resvg::usvg::Options::default();
    let resolvers = resvg::usvg::Resolvers {
        font: shared_font_resolver(),
        ..Default::default()
    };

    let tree = resvg::usvg::Tree::from_data(bytes, &opts, &resolvers)
        .map_err(|e| format!("SVG parse failed: {e}"))?;
    let svg_size = tree.size();
    let svg_w = svg_size.width().max(1.0);
    let svg_h = svg_size.height().max(1.0);

    let (out_w, out_h, sx, sy, tx, ty) = if let Some((tw, th)) = target_px {
        let tw = tw.clamp(1, 1024);
        let th = th.clamp(1, 1024);
        let scale = (tw as f32 / svg_w).min(th as f32 / svg_h);
        let rw = svg_w * scale;
        let rh = svg_h * scale;
        let ox = (tw as f32 - rw) * 0.5;
        let oy = (th as f32 - rh) * 0.5;
        (tw, th, scale, scale, ox, oy)
    } else {
        let max_dim = svg_w.max(svg_h);
        let mut scale = if max_dim < 48.0 {
            (48.0 / max_dim).min(2.0).max(48.0 / max_dim)
        } else {
            1.0
        };
        if max_dim * scale > 512.0 {
            scale = 512.0 / max_dim;
        }
        let tw = (svg_w * scale).round().clamp(1.0, 512.0) as u32;
        let th = (svg_h * scale).round().clamp(1.0, 512.0) as u32;
        (tw, th, tw as f32 / svg_w, th as f32 / svg_h, 0.0, 0.0)
    };

    let mut pixmap = resvg::tiny_skia::Pixmap::new(out_w, out_h)
        .ok_or_else(|| format!("failed to allocate {out_w}x{out_h} SVG pixmap"))?;
    let transform = resvg::tiny_skia::Transform::from_scale(sx, sy).post_translate(tx, ty);
    resvg::render(&tree, transform, &mut pixmap.as_mut());

    // CRITICAL: tiny-skia outputs premultiplied RGBA pixels.
    Ok(ColorImage::from_rgba_premultiplied(
        [out_w as usize, out_h as usize],
        pixmap.data(),
    ))
}

/// Applies a smooth 1px-antialiased circular alpha mask to a premultiplied `ColorImage`.
pub fn apply_circular_mask(img: &ColorImage) -> ColorImage {
    let w = img.width();
    let h = img.height();
    if w == 0 || h == 0 {
        return img.clone();
    }
    let cx = w as f32 * 0.5;
    let cy = h as f32 * 0.5;
    let radius = cx.min(cy);
    let src = img.pixels();
    let mut rgba = Vec::with_capacity(w * h * 4);
    for y in 0..h {
        let dy = (y as f32 + 0.5) - cy;
        for x in 0..w {
            let dx = (x as f32 + 0.5) - cx;
            let dist = (dx * dx + dy * dy).sqrt();
            let coverage = (radius + 0.5 - dist).clamp(0.0, 1.0);
            let p = src[y * w + x];
            if coverage <= 0.0 {
                rgba.extend_from_slice(&[0, 0, 0, 0]);
            } else if coverage < 1.0 {
                rgba.extend_from_slice(&[
                    (p.r() as f32 * coverage).round() as u8,
                    (p.g() as f32 * coverage).round() as u8,
                    (p.b() as f32 * coverage).round() as u8,
                    (p.a() as f32 * coverage).round() as u8,
                ]);
            } else {
                rgba.extend_from_slice(&[p.r(), p.g(), p.b(), p.a()]);
            }
        }
    }
    ColorImage::from_rgba_premultiplied([w, h], &rgba)
}

/// Decodes SVG, PNG, JPEG, WebP, or animated GIF bytes into a [`CachedImage`].
pub fn decode_image_bytes(bytes: &[u8]) -> Result<CachedImage, String> {
    if bytes.is_empty() {
        return Err("empty image payload".into());
    }
    if bytes.len() > MAX_IMAGE_DOWNLOAD_BYTES {
        return Err("image exceeds maximum allowed size".into());
    }

    if is_svg_bytes(bytes) {
        return Ok(CachedImage::Static(rasterize_svg_bytes(bytes, None)?));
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

/// Computes the remaining time until the next GIF frame boundary, clamped to `16ms..=500ms`.
pub fn next_animation_frame_delay(delays: &[Duration], elapsed: Duration) -> Duration {
    if delays.is_empty() {
        return Duration::from_millis(100);
    }
    let total_ms: u64 = delays.iter().map(|d| (d.as_millis() as u64).max(1)).sum();
    if total_ms == 0 {
        return Duration::from_millis(100);
    }
    let mut pos = (elapsed.as_millis() as u64) % total_ms;
    for d in delays {
        let dm = (d.as_millis() as u64).max(1);
        if pos < dm {
            return Duration::from_millis((dm - pos).clamp(16, 500));
        }
        pos -= dm;
    }
    Duration::from_millis(100)
}

/// Thread-safe LRU cache holding decoded images and lazy GPU texture handles.
pub struct ImageCache {
    name: &'static str,
    allow_http: bool,
    circular_mask: bool,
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
            circular_mask: false,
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

    /// Applies an antialiased circular alpha mask once during texture upload (used for avatars).
    pub fn with_circular_mask(mut self, enabled: bool) -> Self {
        self.circular_mask = enabled;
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

    /// Synchronously returns (and lazily uploads) a GPU texture handle if `key` is already
    /// cached. Does not require a Tokio runtime and never initiates network I/O.
    pub fn get_texture_cached(
        &self,
        ctx: &Context,
        key: &str,
        animate: bool,
    ) -> Option<TextureHandle> {
        let trimmed = key.trim();
        if trimmed.is_empty() {
            return None;
        }
        let cached = self.entries.lock().get(trimmed).cloned()?;
        let mut tex_map = self.textures.lock();
        if let Some(handles) = tex_map.get(trimmed) {
            if let CachedImage::Animated(ref frames) = cached {
                if !animate {
                    return handles.first().cloned();
                }
                let delays: Vec<Duration> = frames.iter().map(|f| f.delay).collect();
                let elapsed = self.started_at.elapsed();
                let idx =
                    animation_frame_index(&delays, elapsed).min(handles.len().saturating_sub(1));
                ctx.request_repaint_after(next_animation_frame_delay(&delays, elapsed));
                return Some(handles[idx].clone());
            }
            return handles.first().cloned();
        }

        let mask = self.circular_mask;
        let handles: Vec<TextureHandle> = match cached {
            CachedImage::Static(img) => {
                let final_img = if mask { apply_circular_mask(&img) } else { img };
                vec![ctx.load_texture(
                    format!("{}:{trimmed}", self.name),
                    final_img,
                    TextureOptions::LINEAR,
                )]
            }
            CachedImage::Animated(frames) => frames
                .into_iter()
                .enumerate()
                .map(|(i, f)| {
                    let final_img = if mask {
                        apply_circular_mask(&f.image)
                    } else {
                        f.image
                    };
                    ctx.load_texture(
                        format!("{}:{trimmed}#{i}", self.name),
                        final_img,
                        TextureOptions::LINEAR,
                    )
                })
                .collect(),
        };
        let first = handles.first().cloned();
        tex_map.put(trimmed.to_string(), handles);
        first
    }

    /// Returns a GPU texture handle for `key` (picking the active animation frame when animated),
    /// or triggers an async background fetch on `rt` and returns `None` until ready.
    pub fn get_or_fetch_texture(
        self: &Arc<Self>,
        ctx: &Context,
        rt: &tokio::runtime::Handle,
        url: &str,
    ) -> Option<TextureHandle> {
        self.get_or_fetch_texture_animated(ctx, rt, url, true)
    }

    /// Variant of [`Self::get_or_fetch_texture`] that lets callers disable GIF animation.
    pub fn get_or_fetch_texture_animated(
        self: &Arc<Self>,
        ctx: &Context,
        rt: &tokio::runtime::Handle,
        url: &str,
        animate: bool,
    ) -> Option<TextureHandle> {
        let trimmed = url.trim();
        if trimmed.is_empty() {
            return None;
        }
        if let Some(handle) = self.get_texture_cached(ctx, trimmed, animate) {
            return Some(handle);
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
            avatars: Arc::new(
                ImageCache::new("avatar", AVATAR_CACHE_MAX_ENTRIES).with_circular_mask(true),
            ),
            emotes: Arc::new(ImageCache::new("emote", EMOTE_CACHE_MAX_ENTRIES)),
            plugins: Arc::new(ImageCache::new("plugin", PLUGIN_IMAGE_CACHE_MAX_ENTRIES)),
        }
    }
}

/// Segment produced when splitting a chat message around rune-indexed [`EmoteSpan`]s.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum MessageSegment<'a> {
    Text(&'a str),
    Emote {
        name: &'a str,
        url: String,
        bits: i32,
        color: &'a str,
    },
}

/// Strips optional CTCP `/me` framing, shifts rune-indexed emote spans accordingly, and splits
/// the message into interleaved text and emote segments. Overlapping or out-of-bounds spans are
/// safely ignored.
pub fn split_message_with_emotes<'a>(
    raw_text: &'a str,
    platform: &str,
    spans: &'a [EmoteSpan],
) -> (Vec<MessageSegment<'a>>, bool) {
    let (body, is_ctcp_action, prefix_runes) = strip_ctcp_action(raw_text);
    if body.is_empty() {
        return (Vec::new(), is_ctcp_action);
    }
    if spans.is_empty() {
        return (vec![MessageSegment::Text(body)], is_ctcp_action);
    }

    let char_count = body.chars().count();
    let shifted = if prefix_runes > 0 {
        shift_emote_spans(spans, -(prefix_runes as isize), Some(char_count))
    } else {
        spans.to_vec()
    };

    // Map Unicode scalar indices -> byte offsets in `body`.
    let mut char_to_byte: Vec<usize> = Vec::with_capacity(char_count + 1);
    for (byte_idx, _) in body.char_indices() {
        char_to_byte.push(byte_idx);
    }
    char_to_byte.push(body.len());

    let mut ordered: Vec<(usize, &EmoteSpan)> = shifted
        .iter()
        .enumerate()
        .filter(|(_, sp)| sp.start < sp.end && sp.end <= char_count)
        .collect();
    ordered.sort_by_key(|(i, sp)| (sp.start, *i));

    let mut segments = Vec::new();
    let mut cursor_rune = 0usize;
    let norm_plat = platform.trim().to_ascii_lowercase();

    for (_, sp) in ordered {
        if sp.start < cursor_rune {
            continue;
        }
        if sp.start > cursor_rune {
            let chunk = &body[char_to_byte[cursor_rune]..char_to_byte[sp.start]];
            if !chunk.is_empty() {
                segments.push(MessageSegment::Text(chunk));
            }
        }
        let span_text = &body[char_to_byte[sp.start]..char_to_byte[sp.end]];
        let name_str = if !sp.name.is_empty() {
            let orig = spans
                .iter()
                .find(|s| s.id == sp.id && s.name == sp.name)
                .map(|s| s.name.as_str())
                .unwrap_or(span_text);
            orig
        } else {
            span_text
        };
        let color_str = if !sp.color.is_empty() {
            spans
                .iter()
                .find(|s| s.id == sp.id && s.color == sp.color)
                .map(|s| s.color.as_str())
                .unwrap_or("")
        } else {
            ""
        };
        segments.push(MessageSegment::Emote {
            name: name_str,
            url: sp.image_url(&norm_plat),
            bits: sp.bits,
            color: color_str,
        });
        cursor_rune = sp.end;
    }

    if cursor_rune < char_count {
        let tail = &body[char_to_byte[cursor_rune]..body.len()];
        if !tail.is_empty() {
            segments.push(MessageSegment::Text(tail));
        }
    }

    (segments, is_ctcp_action)
}

/// Renders a chat message inline with static or animated GIF emotes fetched via `emotes_cache`.
///
/// Only schedules animated GIF repaints when the emote texture is actually visible on screen and
/// `animate_emotes` is `true`. Falls back to the emote's text name while loading or uncached.
#[allow(clippy::too_many_arguments)]
pub fn render_message_with_emotes(
    ui: &mut Ui,
    raw_text: &str,
    platform: &str,
    spans: &[EmoteSpan],
    is_action: bool,
    font_px: f32,
    text_color: Color32,
    emotes_cache: &Arc<ImageCache>,
    rt: Option<&tokio::runtime::Handle>,
    animate_emotes: bool,
    truncate_plain: bool,
) {
    let (segments, ctcp_action) = split_message_with_emotes(raw_text, platform, spans);
    let italic = is_action || ctcp_action;

    if segments.is_empty() {
        return;
    }

    let has_emotes = segments
        .iter()
        .any(|s| matches!(s, MessageSegment::Emote { .. }));
    if !has_emotes {
        let text = match &segments[0] {
            MessageSegment::Text(t) => *t,
            _ => raw_text,
        };
        let mut rt_text = RichText::new(text).size(font_px).color(text_color);
        if italic {
            rt_text = rt_text.italics();
        }
        let mut lbl = egui::Label::new(rt_text);
        if truncate_plain {
            lbl = lbl.truncate();
        } else {
            lbl = lbl.wrap();
        }
        ui.add(lbl);
        return;
    }

    let emote_h = (font_px * 1.45).clamp(18.0, 36.0);
    let prev_space = ui.spacing().item_spacing.x;
    ui.spacing_mut().item_spacing.x = 2.0;

    for seg in segments {
        match seg {
            MessageSegment::Text(chunk) => {
                let mut rt_text = RichText::new(chunk).size(font_px).color(text_color);
                if italic {
                    rt_text = rt_text.italics();
                }
                ui.label(rt_text);
            }
            MessageSegment::Emote {
                name,
                url,
                bits,
                color,
            } => {
                let is_visible = ui.is_rect_visible(egui::Rect::from_min_size(
                    ui.cursor().min,
                    Vec2::new(emote_h, emote_h),
                ));
                let tex = if !url.is_empty() && is_visible {
                    if let Some(handle) = rt {
                        emotes_cache.get_or_fetch_texture_animated(
                            ui.ctx(),
                            handle,
                            &url,
                            animate_emotes,
                        )
                    } else {
                        emotes_cache.get_texture_cached(ui.ctx(), &url, animate_emotes)
                    }
                } else {
                    None
                };

                if let Some(handle) = tex {
                    let nat = handle.resolution_vec2();
                    let aspect = if nat.y > 0.0 { nat.x / nat.y } else { 1.0 };
                    let w = (emote_h * aspect).clamp(emote_h * 0.6, emote_h * 3.0);
                    let resp = ui.add(
                        egui::Image::new(&handle)
                            .fit_to_exact_size(Vec2::new(w, emote_h))
                            .sense(Sense::hover()),
                    );
                    if !name.is_empty() {
                        resp.on_hover_text(name);
                    }
                } else {
                    let mut rt_text = RichText::new(name).size(font_px).color(text_color);
                    if italic {
                        rt_text = rt_text.italics();
                    }
                    ui.label(rt_text);
                }

                if bits > 0 {
                    let bit_col = crate::theme::parse_hex_color(color).unwrap_or(text_color);
                    ui.label(
                        RichText::new(bits.to_string())
                            .size((font_px - 1.5).max(9.0))
                            .strong()
                            .color(bit_col),
                    );
                }
            }
        }
    }

    ui.spacing_mut().item_spacing.x = prev_space;
}

/// Renders a circular user avatar via `avatars_cache` with a 1px accent ring, falling back
/// cleanly to a colored monogram circle while loading or when `avatar_url` is empty.
#[allow(clippy::too_many_arguments)]
pub fn render_avatar(
    ui: &mut Ui,
    avatar_url: &str,
    display_name: &str,
    accent: Color32,
    size_px: f32,
    avatars_cache: &Arc<ImageCache>,
    rt: Option<&tokio::runtime::Handle>,
) -> egui::Response {
    let size = size_px.clamp(14.0, 64.0);
    let (rect, resp) = ui.allocate_exact_size(Vec2::splat(size), Sense::hover());
    if !ui.is_rect_visible(rect) {
        return resp;
    }

    let trimmed = avatar_url.trim();
    let tex = if !trimmed.is_empty() {
        if let Some(handle) = rt {
            avatars_cache.get_or_fetch_texture(ui.ctx(), handle, trimmed)
        } else {
            avatars_cache.get_texture_cached(ui.ctx(), trimmed, false)
        }
    } else {
        None
    };

    let painter = ui.painter();
    let radius = size * 0.5;
    let center = rect.center();
    if let Some(handle) = tex {
        painter.image(
            handle.id(),
            rect,
            egui::Rect::from_min_max(egui::pos2(0.0, 0.0), egui::pos2(1.0, 1.0)),
            Color32::WHITE,
        );
        painter.circle_stroke(center, radius - 0.5, Stroke::new(1.0, accent));
    } else {
        let initial = display_name
            .chars()
            .next()
            .map(|c| c.to_ascii_uppercase())
            .unwrap_or('?');
        let fill = Color32::from_rgba_unmultiplied(accent.r(), accent.g(), accent.b(), 55);
        painter.circle(center, radius - 0.5, fill, Stroke::new(1.0, accent));
        painter.text(
            center,
            Align2::CENTER_CENTER,
            initial.to_string(),
            FontId::proportional((size * 0.52).max(9.0)),
            accent,
        );
    }

    resp
}

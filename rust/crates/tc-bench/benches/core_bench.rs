use criterion::{black_box, criterion_group, criterion_main, Criterion};
use std::sync::Arc;
use tc_audio::{pan_mono_to_stereo, spatialize_mono_to_stereo, SpatialOptions, SpatialPosition};
use tc_chat::{Event, EventKind, Router, SanitizeOptions, Sanitizer};
use tc_config::Config;
use tc_proto::control::v1::{server_envelope, ServerEnvelope, StateSnapshot, TtsOutputMode};
use tc_proto::Message;
use tc_queue::{Item, Queue};

fn bench_core(c: &mut Criterion) {
    let mut cfg = Config::default();
    cfg.global_chat_rules.default_voice = "af_heart".into();
    cfg.safety.blocked_words = vec!["badword".into()];
    let sanitizer = Sanitizer::new(300);
    let router = Router::new();
    let ev = Event {
        id: "m1".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "alice".into(),
        display_name: "Alice".into(),
        text: "Heeeeeyyy!! awesomeeeeee!!".into(),
        ..Default::default()
    };
    let opts = SanitizeOptions {
        deduplicate_emotes: true,
        max_duplicate_words: 2,
        blocked_words: cfg.safety.blocked_words.clone(),
        strip_zalgo: true,
        strip_ascii_art: true,
        ..Default::default()
    };
    c.bench_function("chat_filter_and_route", |b| {
        b.iter(|| {
            black_box(sanitizer.sanitize_with_options(black_box(&ev.text), &opts));
            black_box(router.resolve(Some(&ev), Some(&cfg)));
        })
    });

    let tone: Vec<f32> = (0..2400)
        .map(|i| (2.0 * std::f32::consts::PI * 440.0 * (i as f32) / 24000.0).sin() * 0.5)
        .collect();
    c.bench_function("audio_pan_2400", |b| {
        b.iter(|| black_box(pan_mono_to_stereo(black_box(&tone), 1.0, 0.35)))
    });
    let sp = SpatialOptions {
        position: SpatialPosition {
            azimuth_deg: -35.0,
            elevation_deg: 10.0,
            distance_m: 1.5,
        },
        room_ambience: 0.25,
        gain: 1.0,
    };
    c.bench_function("audio_spatial_2400", |b| {
        b.iter(|| black_box(spatialize_mono_to_stereo(black_box(&tone), 24000, &sp)))
    });

    let env = ServerEnvelope {
        request_id: "r1".into(),
        ok: true,
        error: String::new(),
        payload: Some(server_envelope::Payload::State(StateSnapshot {
            tts_enabled: true,
            output_mode: TtsOutputMode::AlwaysOn as i32,
            ..Default::default()
        })),
    };
    c.bench_function("protobuf_roundtrip", |b| {
        b.iter(|| {
            let raw = black_box(&env).encode_to_vec();
            black_box(ServerEnvelope::decode(raw.as_slice()).unwrap())
        })
    });

    let cfg_arc = Arc::new(cfg);
    let q = Queue::new(None, None, Some(Arc::new(move || Arc::clone(&cfg_arc))));
    c.bench_function("queue_enqueue_clear_100", |b| {
        b.iter(|| {
            for i in 0..100 {
                let _ = q.enqueue(Item {
                    id: format!("q-{i}"),
                    text: "hi".into(),
                    priority: i % 2,
                    ..Default::default()
                });
            }
            q.clear();
        })
    });
}

criterion_group!(benches, bench_core);
criterion_main!(benches);

//! Synchronous [`Engine`] and [`StreamingEngine`] adapter over an [`AsyncEngine`].
//!
//! Bridges async remote/failover TTS engines (`RemoteEngine`, `FailoverEngine`) into
//! synchronous `tc_queue::EngineHandle` callers without requiring `on_chunk: Send`.

use std::sync::{mpsc, Arc};

use crate::engine::{AsyncEngine, Engine, StreamCallback, StreamingEngine};
use crate::error::Result;

/// Wraps an [`AsyncEngine`] so it implements synchronous [`Engine`] and [`StreamingEngine`]
/// using a caller-supplied Tokio runtime handle.
pub struct SyncAsyncEngine<E: AsyncEngine + 'static> {
    inner: Arc<E>,
    rt: tokio::runtime::Handle,
}

impl<E: AsyncEngine + 'static> SyncAsyncEngine<E> {
    /// Creates a new adapter backed by `inner` executing futures on `rt`.
    pub fn new(inner: Arc<E>, rt: tokio::runtime::Handle) -> Self {
        Self { inner, rt }
    }

    /// Returns the wrapped [`AsyncEngine`].
    pub fn inner(&self) -> &Arc<E> {
        &self.inner
    }

    fn block_on<F: std::future::Future>(&self, fut: F) -> F::Output {
        if let Ok(curr) = tokio::runtime::Handle::try_current() {
            if curr.runtime_flavor() == tokio::runtime::RuntimeFlavor::MultiThread {
                return tokio::task::block_in_place(|| self.rt.block_on(fut));
            }
        }
        self.rt.block_on(fut)
    }
}

impl<E: AsyncEngine + 'static> Engine for SyncAsyncEngine<E> {
    fn synthesize(&self, text: &str, voice_id: &str, speed: f32) -> Result<(Vec<f32>, u32)> {
        self.block_on(self.inner.synthesize(text, voice_id, speed))
    }

    fn voices(&self) -> Vec<String> {
        self.inner.voices()
    }

    fn num_speakers(&self) -> usize {
        self.inner.num_speakers()
    }

    fn close(&self) -> Result<()> {
        self.inner.close()
    }

    fn provider(&self) -> String {
        self.inner.provider()
    }
}

impl<E: AsyncEngine + 'static> StreamingEngine for SyncAsyncEngine<E> {
    fn synthesize_stream(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        on_chunk: StreamCallback<'_>,
    ) -> Result<()> {
        let (tx, rx) = mpsc::sync_channel::<Result<(Vec<f32>, u32)>>(4);
        let engine = Arc::clone(&self.inner);
        let text_owned = text.to_string();
        let voice_owned = voice_id.to_string();

        self.rt.spawn(async move {
            let res = engine
                .synthesize_stream(
                    &text_owned,
                    &voice_owned,
                    speed,
                    &mut |samples: &[f32], sr: u32| tx.send(Ok((samples.to_vec(), sr))).is_ok(),
                )
                .await;
            if let Err(err) = res {
                let _ = tx.send(Err(err));
            }
        });

        let drain = || {
            for item in rx {
                match item {
                    Ok((pcm, sr)) => {
                        if !on_chunk(&pcm, sr) {
                            break;
                        }
                    }
                    Err(err) => return Err(err),
                }
            }
            Ok(())
        };

        if let Ok(curr) = tokio::runtime::Handle::try_current() {
            if curr.runtime_flavor() == tokio::runtime::RuntimeFlavor::MultiThread {
                return tokio::task::block_in_place(drain);
            }
        }
        drain()
    }
}

#[cfg(test)]
mod tests {
    use std::sync::atomic::{AtomicUsize, Ordering};

    use async_trait::async_trait;

    use super::*;
    use crate::error::TtsError;

    struct FakeAsyncEngine {
        chunks_emitted: AtomicUsize,
        fail: bool,
    }

    #[async_trait]
    impl AsyncEngine for FakeAsyncEngine {
        async fn synthesize(
            &self,
            text: &str,
            voice_id: &str,
            speed: f32,
        ) -> Result<(Vec<f32>, u32)> {
            if self.fail {
                return Err(TtsError::Invalid("synthetic failure".into()));
            }
            assert!(!voice_id.is_empty());
            assert!(speed > 0.0);
            Ok((vec![text.len() as f32, 0.25], 24_000))
        }

        async fn synthesize_stream(
            &self,
            _text: &str,
            _voice_id: &str,
            _speed: f32,
            on_chunk: &mut (dyn for<'a> FnMut(&'a [f32], u32) -> bool + Send),
        ) -> Result<()> {
            if self.fail {
                return Err(TtsError::Invalid("stream failure".into()));
            }
            for i in 1..=12 {
                self.chunks_emitted.fetch_add(1, Ordering::SeqCst);
                if !on_chunk(&[i as f32], 24_000) {
                    break;
                }
            }
            Ok(())
        }

        fn voices(&self) -> Vec<String> {
            vec!["af_bella".into()]
        }

        fn num_speakers(&self) -> usize {
            1
        }

        fn provider(&self) -> String {
            "RemoteFake".into()
        }

        fn close(&self) -> Result<()> {
            Ok(())
        }
    }

    #[test]
    fn synthesize_and_stream_from_plain_thread() {
        let rt = tokio::runtime::Builder::new_multi_thread()
            .worker_threads(2)
            .enable_all()
            .build()
            .unwrap();
        let fake = Arc::new(FakeAsyncEngine {
            chunks_emitted: AtomicUsize::new(0),
            fail: false,
        });
        let adapter = SyncAsyncEngine::new(Arc::clone(&fake), rt.handle().clone());

        assert_eq!(adapter.voices(), vec!["af_bella"]);
        assert_eq!(adapter.num_speakers(), 1);
        assert_eq!(adapter.provider(), "RemoteFake");

        let (pcm, sr) = adapter.synthesize("hello", "af_bella", 1.0).unwrap();
        assert_eq!(sr, 24_000);
        assert_eq!(pcm, vec![5.0, 0.25]);

        let mut received = Vec::new();
        adapter
            .synthesize_stream("hello", "af_bella", 1.0, &mut |samples, rate| {
                assert_eq!(rate, 24_000);
                received.push(samples[0]);
                true
            })
            .unwrap();
        assert_eq!(received, (1..=12).map(|i| i as f32).collect::<Vec<_>>());
    }

    #[test]
    fn stream_early_abort_and_tokio_worker_thread() {
        let rt = tokio::runtime::Builder::new_multi_thread()
            .worker_threads(2)
            .enable_all()
            .build()
            .unwrap();
        let fake = Arc::new(FakeAsyncEngine {
            chunks_emitted: AtomicUsize::new(0),
            fail: false,
        });
        let adapter = SyncAsyncEngine::new(Arc::clone(&fake), rt.handle().clone());

        rt.block_on(async {
            let (pcm, sr) = adapter.synthesize("hi", "af_bella", 1.0).unwrap();
            assert_eq!(sr, 24_000);
            assert_eq!(pcm[0], 2.0);

            let mut received = Vec::new();
            adapter
                .synthesize_stream("hi", "af_bella", 1.0, &mut |samples, _rate| {
                    received.push(samples[0]);
                    received.len() < 2
                })
                .unwrap();
            assert_eq!(received, vec![1.0, 2.0]);
        });
        assert!(
            fake.chunks_emitted.load(Ordering::SeqCst) < 12,
            "producer should stop early when consumer drops channel"
        );
    }

    #[test]
    fn stream_propagates_error() {
        let rt = tokio::runtime::Builder::new_multi_thread()
            .worker_threads(2)
            .enable_all()
            .build()
            .unwrap();
        let fake = Arc::new(FakeAsyncEngine {
            chunks_emitted: AtomicUsize::new(0),
            fail: true,
        });
        let adapter = SyncAsyncEngine::new(fake, rt.handle().clone());

        let err = adapter
            .synthesize_stream("hi", "af_bella", 1.0, &mut |_, _| true)
            .unwrap_err();
        assert!(err.to_string().contains("stream failure"));
    }
}

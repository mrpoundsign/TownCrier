//! Ported from Go `pkg/translate/race_test.go`.

use std::sync::Arc;

use crate::TranslationCache;

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn translation_cache_concurrent_read_write_clear_race() {
    let dir = tempfile::tempdir().expect("tempdir");
    let disk_path = dir.path().join("translations.json");
    let disk_path_str = disk_path.to_string_lossy().to_string();
    let cache = Arc::new(TranslationCache::new(&disk_path_str));

    let mut handles = Vec::new();

    for worker in 0..3 {
        let c = Arc::clone(&cache);
        handles.push(tokio::spawn(async move {
            for i in 0..40 {
                let src = format!("hola amigo {}", i % 15);
                let dst = format!("hello friend {}", i % 15);
                let _ = c.store("en", &src, &dst, "es", &format!("prov-{worker}"));
                let _ = c.lookup("en", &src);
                let _ = c.peek("en", &src);
            }
        }));
    }

    {
        let c = Arc::clone(&cache);
        handles.push(tokio::spawn(async move {
            for _ in 0..30 {
                let _ = c.stats();
            }
        }));
    }

    {
        let c = Arc::clone(&cache);
        let p = disk_path_str.clone();
        handles.push(tokio::spawn(async move {
            for i in 0..10 {
                if i % 5 == 4 {
                    let _ = c.clear();
                }
                c.set_disk_path(&p);
            }
        }));
    }

    for h in handles {
        h.await.expect("task join");
    }
}

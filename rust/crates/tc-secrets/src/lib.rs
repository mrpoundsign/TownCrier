//! Secure credential persistence with an in-memory store and OS keyring backend.
//!
//! Port of Go package `pkg/secrets`.
//!
//! # Go `Test*` Checklist (`pkg/secrets/keyring_test.go`)
//! - [x] `TestMemoryStore`
//! - [x] `TestKeyringStoreWithFallback`
//! - [x] `TestKeyringStoreReadCache`
//! - [x] `TestStoreConcurrency`
#![forbid(unsafe_code)]

use std::collections::{HashMap, HashSet};

use parking_lot::RwLock;
use thiserror::Error;

/// Default OS keyring service name for TownCrier.
pub const SERVICE_NAME: &str = "TownCrier";

/// Legacy OS keyring service name migrated automatically on lookup.
pub const LEGACY_SERVICE_NAME: &str = "OctochorpeBot";

/// Errors returned by secret store operations.
#[derive(Debug, Clone, PartialEq, Eq, Error)]
pub enum SecretError {
    /// Requested secret does not exist in the store.
    #[error("secret not found")]
    NotFound,
    /// Retrieving a secret from the underlying backend failed.
    #[error("retrieve secret {key:?}: {message}")]
    Retrieve { key: String, message: String },
    /// Underlying keyring provider reported an error.
    #[error("keyring backend error: {0}")]
    Backend(String),
}

/// Interface for secure credential persistence.
pub trait SecretStore: Send + Sync {
    /// Stores a secret value under `key`.
    fn set(&self, key: &str, secret: &str) -> Result<(), SecretError>;
    /// Retrieves the secret stored under `key`.
    fn get(&self, key: &str) -> Result<String, SecretError>;
    /// Removes the secret stored under `key`.
    fn delete(&self, key: &str) -> Result<(), SecretError>;
}

/// Thread-safe in-memory secret store.
#[derive(Debug, Default)]
pub struct MemoryStore {
    secrets: RwLock<HashMap<String, String>>,
}

/// Alias for [`MemoryStore`].
pub type MemoryKeyring = MemoryStore;

impl MemoryStore {
    /// Creates a new empty in-memory secret store.
    pub fn new() -> Self {
        Self::default()
    }
}

impl SecretStore for MemoryStore {
    fn set(&self, key: &str, secret: &str) -> Result<(), SecretError> {
        self.secrets
            .write()
            .insert(key.to_string(), secret.to_string());
        Ok(())
    }

    fn get(&self, key: &str) -> Result<String, SecretError> {
        self.secrets
            .read()
            .get(key)
            .cloned()
            .ok_or(SecretError::NotFound)
    }

    fn delete(&self, key: &str) -> Result<(), SecretError> {
        self.secrets.write().remove(key);
        Ok(())
    }
}

/// Abstracts the underlying OS credential manager for testability.
pub trait KeyringProvider: Send + Sync {
    /// Persists a credential in the provider.
    fn set(&self, service: &str, user: &str, password: &str) -> Result<(), SecretError>;
    /// Reads a credential from the provider.
    fn get(&self, service: &str, user: &str) -> Result<String, SecretError>;
    /// Deletes a credential from the provider.
    fn delete(&self, service: &str, user: &str) -> Result<(), SecretError>;
}

/// Platform keyring provider.
///
/// Uses native Windows Credential Manager on Windows and an isolated pure-Rust
/// in-memory fallback on non-Windows platforms (no `dbus-1`/`libsecret`).
#[derive(Debug, Default)]
pub struct OsKeyringProvider {
    #[cfg(not(windows))]
    entries: RwLock<HashMap<(String, String), String>>,
}

impl OsKeyringProvider {
    /// Creates a new platform keyring provider.
    pub fn new() -> Self {
        Self::default()
    }
}

/// Returns the Windows Credential Manager `TargetName` matching Go's
/// `github.com/zalando/go-keyring` format (`"{service}:{user}"`).
#[allow(dead_code)]
fn windows_go_target_name(service: &str, user: &str) -> String {
    format!("{service}:{user}")
}

/// Decodes a Windows Credential Manager secret blob written by either Go's
/// `go-keyring` (raw UTF-8 bytes) or Rust's `keyring::Entry::set_password` (UTF-16LE).
#[allow(dead_code)]
fn decode_windows_credential_bytes(bytes: &[u8]) -> Result<String, SecretError> {
    if bytes.is_empty() {
        return Ok(String::new());
    }
    if !bytes.contains(&0) {
        if let Ok(utf8) = String::from_utf8(bytes.to_vec()) {
            return Ok(utf8);
        }
    }
    if bytes.len().is_multiple_of(2) {
        let mut units: Vec<u16> = bytes
            .as_chunks::<2>()
            .0
            .iter()
            .map(|&pair| u16::from_le_bytes(pair))
            .collect();
        while units.last() == Some(&0) {
            units.pop();
        }
        if let Ok(utf16) = String::from_utf16(&units) {
            return Ok(utf16);
        }
    }
    String::from_utf8(bytes.to_vec())
        .map_err(|e| SecretError::Backend(format!("invalid credential encoding: {e}")))
}

#[cfg(windows)]
impl KeyringProvider for OsKeyringProvider {
    fn set(&self, service: &str, user: &str, password: &str) -> Result<(), SecretError> {
        let target = windows_go_target_name(service, user);
        let entry = keyring::Entry::new_with_target(&target, service, user)
            .map_err(|e| SecretError::Backend(e.to_string()))?;
        entry
            .set_secret(password.as_bytes())
            .map_err(|e| SecretError::Backend(e.to_string()))
    }

    fn get(&self, service: &str, user: &str) -> Result<String, SecretError> {
        let target = windows_go_target_name(service, user);
        let go_entry = keyring::Entry::new_with_target(&target, service, user)
            .map_err(|e| SecretError::Backend(e.to_string()))?;
        match go_entry.get_secret() {
            Ok(bytes) => return decode_windows_credential_bytes(&bytes),
            Err(keyring::Error::NoEntry) => {}
            Err(e) => return Err(SecretError::Backend(e.to_string())),
        }

        // Fall back to keyring-rs's default `{user}.{service}` target name.
        let legacy_entry =
            keyring::Entry::new(service, user).map_err(|e| SecretError::Backend(e.to_string()))?;
        match legacy_entry.get_secret() {
            Ok(bytes) => decode_windows_credential_bytes(&bytes),
            Err(keyring::Error::NoEntry) => Err(SecretError::NotFound),
            Err(e) => Err(SecretError::Backend(e.to_string())),
        }
    }

    fn delete(&self, service: &str, user: &str) -> Result<(), SecretError> {
        let target = windows_go_target_name(service, user);
        let go_entry = keyring::Entry::new_with_target(&target, service, user)
            .map_err(|e| SecretError::Backend(e.to_string()))?;
        let primary_res = go_entry.delete_credential();

        let legacy_res = keyring::Entry::new(service, user)
            .ok()
            .map(|e| e.delete_credential());

        match (primary_res, legacy_res) {
            (Ok(()), _) | (Err(keyring::Error::NoEntry), Some(Ok(()))) => Ok(()),
            (Err(keyring::Error::NoEntry), _) => Err(SecretError::NotFound),
            (Err(e), _) => Err(SecretError::Backend(e.to_string())),
        }
    }
}

#[cfg(not(windows))]
impl KeyringProvider for OsKeyringProvider {
    fn set(&self, service: &str, user: &str, password: &str) -> Result<(), SecretError> {
        self.entries.write().insert(
            (service.to_string(), user.to_string()),
            password.to_string(),
        );
        Ok(())
    }

    fn get(&self, service: &str, user: &str) -> Result<String, SecretError> {
        self.entries
            .read()
            .get(&(service.to_string(), user.to_string()))
            .cloned()
            .ok_or(SecretError::NotFound)
    }

    fn delete(&self, service: &str, user: &str) -> Result<(), SecretError> {
        self.entries
            .write()
            .remove(&(service.to_string(), user.to_string()))
            .ok_or(SecretError::NotFound)?;
        Ok(())
    }
}

#[derive(Debug, Default)]
struct KeyringCache {
    values: HashMap<String, String>,
    not_found: HashSet<String>,
}

/// Interacts with the OS credential manager with in-memory read caching and fallback.
pub struct KeyringStore {
    service: String,
    provider: Box<dyn KeyringProvider>,
    fallback: MemoryStore,
    cache: RwLock<KeyringCache>,
}

impl KeyringStore {
    /// Creates a new [`KeyringStore`] backed by [`OsKeyringProvider`] and an in-memory fallback.
    ///
    /// An empty `service` defaults to [`SERVICE_NAME`].
    pub fn new(service: impl Into<String>) -> Self {
        Self::with_provider(service, Box::new(OsKeyringProvider::new()))
    }

    /// Creates a new [`KeyringStore`] with a custom [`KeyringProvider`].
    ///
    /// An empty `service` defaults to [`SERVICE_NAME`].
    pub fn with_provider(service: impl Into<String>, provider: Box<dyn KeyringProvider>) -> Self {
        let raw = service.into();
        let service = if raw.is_empty() {
            SERVICE_NAME.to_string()
        } else {
            raw
        };
        Self {
            service,
            provider,
            fallback: MemoryStore::new(),
            cache: RwLock::new(KeyringCache::default()),
        }
    }

    /// Returns the configured keyring service name.
    pub fn service(&self) -> &str {
        &self.service
    }
}

impl Default for KeyringStore {
    fn default() -> Self {
        Self::new(SERVICE_NAME)
    }
}

impl SecretStore for KeyringStore {
    fn set(&self, key: &str, secret: &str) -> Result<(), SecretError> {
        {
            let mut cache = self.cache.write();
            cache.values.insert(key.to_string(), secret.to_string());
            cache.not_found.remove(key);
        }

        if self.provider.set(&self.service, key, secret).is_err() {
            // Store in fallback if OS keyring fails.
            let _ = self.fallback.set(key, secret);
        }
        Ok(())
    }

    fn get(&self, key: &str) -> Result<String, SecretError> {
        {
            let cache = self.cache.read();
            if let Some(val) = cache.values.get(key) {
                return Ok(val.clone());
            }
            if cache.not_found.contains(key) {
                return Err(SecretError::NotFound);
            }
        }

        let err = match self.provider.get(&self.service, key) {
            Ok(val) => {
                let mut cache = self.cache.write();
                cache.values.insert(key.to_string(), val.clone());
                cache.not_found.remove(key);
                return Ok(val);
            }
            Err(e) => e,
        };

        // If using the default service name and not found, check legacy service name for migration.
        if self.service == SERVICE_NAME && matches!(err, SecretError::NotFound) {
            if let Ok(legacy_val) = self.provider.get(LEGACY_SERVICE_NAME, key) {
                let _ = self.provider.set(&self.service, key, &legacy_val);
                let mut cache = self.cache.write();
                cache.values.insert(key.to_string(), legacy_val.clone());
                cache.not_found.remove(key);
                return Ok(legacy_val);
            }
        }

        // Try fallback store.
        if let Ok(fallback_val) = self.fallback.get(key) {
            let mut cache = self.cache.write();
            cache.values.insert(key.to_string(), fallback_val.clone());
            cache.not_found.remove(key);
            return Ok(fallback_val);
        }

        if matches!(err, SecretError::NotFound) {
            let mut cache = self.cache.write();
            cache.not_found.insert(key.to_string());
            return Err(SecretError::NotFound);
        }

        Err(SecretError::Retrieve {
            key: key.to_string(),
            message: err.to_string(),
        })
    }

    fn delete(&self, key: &str) -> Result<(), SecretError> {
        {
            let mut cache = self.cache.write();
            cache.values.remove(key);
            cache.not_found.insert(key.to_string());
        }

        let _ = self.fallback.delete(key);
        let _ = self.provider.delete(&self.service, key);
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use std::sync::Arc;
    use std::thread;

    use parking_lot::Mutex;

    use super::*;

    #[derive(Default)]
    struct FakeState {
        entries: HashMap<(String, String), String>,
        get_hits: usize,
        fail_err: Option<String>,
    }

    #[derive(Clone, Default)]
    struct FakeKeyringProvider {
        state: Arc<Mutex<FakeState>>,
    }

    impl FakeKeyringProvider {
        fn new() -> Self {
            Self::default()
        }

        fn get_hits(&self) -> usize {
            self.state.lock().get_hits
        }

        fn set_fail_err(&self, err: Option<&str>) {
            self.state.lock().fail_err = err.map(str::to_string);
        }

        fn seed(&self, service: &str, user: &str, password: &str) {
            self.state.lock().entries.insert(
                (service.to_string(), user.to_string()),
                password.to_string(),
            );
        }

        fn raw_get(&self, service: &str, user: &str) -> Option<String> {
            self.state
                .lock()
                .entries
                .get(&(service.to_string(), user.to_string()))
                .cloned()
        }
    }

    impl KeyringProvider for FakeKeyringProvider {
        fn set(&self, service: &str, user: &str, password: &str) -> Result<(), SecretError> {
            let mut st = self.state.lock();
            if let Some(err) = &st.fail_err {
                return Err(SecretError::Backend(err.clone()));
            }
            st.entries.insert(
                (service.to_string(), user.to_string()),
                password.to_string(),
            );
            Ok(())
        }

        fn get(&self, service: &str, user: &str) -> Result<String, SecretError> {
            let mut st = self.state.lock();
            st.get_hits += 1;
            if let Some(err) = &st.fail_err {
                return Err(SecretError::Backend(err.clone()));
            }
            st.entries
                .get(&(service.to_string(), user.to_string()))
                .cloned()
                .ok_or(SecretError::NotFound)
        }

        fn delete(&self, service: &str, user: &str) -> Result<(), SecretError> {
            let mut st = self.state.lock();
            if let Some(err) = &st.fail_err {
                return Err(SecretError::Backend(err.clone()));
            }
            st.entries
                .remove(&(service.to_string(), user.to_string()))
                .ok_or(SecretError::NotFound)?;
            Ok(())
        }
    }

    #[test]
    fn memory_store() {
        let s = MemoryStore::new();

        // Get non-existent
        assert_eq!(s.get("token"), Err(SecretError::NotFound));

        // Set and Get
        s.set("token", "secret123").expect("set should succeed");
        assert_eq!(s.get("token").expect("get should succeed"), "secret123");

        // Delete
        s.delete("token").expect("delete should succeed");
        assert_eq!(s.get("token"), Err(SecretError::NotFound));
    }

    #[test]
    fn keyring_store_with_fallback() {
        let fake = FakeKeyringProvider::new();
        let k = KeyringStore::with_provider("TownCrierTest", Box::new(fake.clone()));

        k.set("oauth_token", "test_value_abc")
            .expect("set should succeed");
        assert_eq!(
            k.get("oauth_token").expect("get should succeed"),
            "test_value_abc"
        );

        k.delete("oauth_token").expect("delete should succeed");
        assert_eq!(k.get("oauth_token"), Err(SecretError::NotFound));

        // Simulate OS keyring failure and verify fallback to MemoryStore.
        fake.set_fail_err(Some("credential manager unavailable"));
        k.set("fallback_key", "fallback_secret")
            .expect("set with fallback should succeed");
        assert_eq!(
            k.get("fallback_key").expect("get fallback should succeed"),
            "fallback_secret"
        );
    }

    #[test]
    fn keyring_store_read_cache() {
        let fake = FakeKeyringProvider::new();
        let k = KeyringStore::with_provider("TownCrierCacheTest", Box::new(fake.clone()));

        // 1. Missing key should query provider once, then serve NotFound from memory cache.
        assert_eq!(k.get("missing_token"), Err(SecretError::NotFound));
        assert_eq!(k.get("missing_token"), Err(SecretError::NotFound));
        assert_eq!(fake.get_hits(), 1);

        // 2. Setting the key updates the cache; subsequent get calls should not hit provider.
        k.set("missing_token", "live_secret")
            .expect("set should succeed");
        for _ in 0..5 {
            assert_eq!(
                k.get("missing_token").expect("cached get should succeed"),
                "live_secret"
            );
        }
        assert_eq!(fake.get_hits(), 1);
    }

    #[test]
    fn store_concurrency() {
        let s = Arc::new(MemoryStore::new());
        let handles: Vec<_> = (0..20)
            .map(|idx| {
                let s = Arc::clone(&s);
                thread::spawn(move || {
                    let key = format!("key_{idx}");
                    let val = format!("val_{idx}");
                    s.set(&key, &val).expect("concurrent set should succeed");
                    let read_val = s.get(&key).expect("concurrent get should succeed");
                    assert_eq!(read_val, val, "concurrent read/write failed for {key}");
                })
            })
            .collect();

        for handle in handles {
            handle.join().expect("worker thread panicked");
        }
    }

    #[test]
    fn keyring_store_migrates_legacy_service() {
        let fake = FakeKeyringProvider::new();
        fake.seed(LEGACY_SERVICE_NAME, "twitch_token", "legacy_val");

        let k = KeyringStore::with_provider("", Box::new(fake.clone()));
        assert_eq!(k.service(), SERVICE_NAME);
        assert_eq!(
            k.get("twitch_token").expect("legacy get should succeed"),
            "legacy_val"
        );
        assert_eq!(
            fake.raw_get(SERVICE_NAME, "twitch_token").as_deref(),
            Some("legacy_val")
        );
    }

    #[test]
    fn keyring_store_returns_retrieve_error_when_backend_fails_without_fallback() {
        let fake = FakeKeyringProvider::new();
        fake.set_fail_err(Some("boom"));
        let k = KeyringStore::with_provider("TownCrierErrTest", Box::new(fake));

        let err = k.get("absent").expect_err("expected backend error");
        assert!(matches!(
            err,
            SecretError::Retrieve { key, .. } if key == "absent"
        ));
    }

    #[test]
    fn memory_keyring_alias_works() {
        let store: MemoryKeyring = MemoryKeyring::new();
        store.set("k", "v").expect("set should succeed");
        assert_eq!(store.get("k").expect("get should succeed"), "v");
    }

    #[test]
    fn windows_go_target_name_matches_go_keyring() {
        assert_eq!(
            windows_go_target_name("TownCrier", "remote_auth_token"),
            "TownCrier:remote_auth_token"
        );
        assert_eq!(
            windows_go_target_name("TownCrier", "twitch_oauth"),
            "TownCrier:twitch_oauth"
        );
    }

    #[test]
    fn decode_windows_credential_bytes_handles_utf8_utf16_and_empty() {
        assert_eq!(decode_windows_credential_bytes(&[]).unwrap(), "");
        assert_eq!(
            decode_windows_credential_bytes(b"tok_abc123").unwrap(),
            "tok_abc123"
        );
        assert_eq!(
            decode_windows_credential_bytes("s3crét🔑".as_bytes()).unwrap(),
            "s3crét🔑"
        );

        let mut utf16_bytes = Vec::new();
        for unit in "rust_secret".encode_utf16() {
            utf16_bytes.extend_from_slice(&unit.to_le_bytes());
        }
        assert_eq!(
            decode_windows_credential_bytes(&utf16_bytes).unwrap(),
            "rust_secret"
        );

        utf16_bytes.extend_from_slice(&0u16.to_le_bytes());
        assert_eq!(
            decode_windows_credential_bytes(&utf16_bytes).unwrap(),
            "rust_secret"
        );
    }
}

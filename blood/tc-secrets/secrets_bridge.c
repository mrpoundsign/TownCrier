// OS-native credential storage bridge for TownCrier (Blood):
// - Windows: advapi32 CredWriteW / CredReadW / CredDeleteW (Windows Credential Manager)
// - Linux: dlopen("libsecret-1.so.0") Secret Service API, with clean in-process memory fallback
//          when running headless (e.g. CI / WSL without a D-Bus keyring daemon).
// - Full Go parity: primary "TownCrier" service with seamless fallback & migration from
//   legacy "TownCrier-Blood" and "OctochorpeBot" entries, >= 16 KiB value support,
//   thread-safe positive + negative in-memory read cache, and a memory-only test guard
//   so unit tests NEVER touch the real OS keyring.

#include <stdint.h>
#include <stdlib.h>
#include <string.h>

#define TC_SECRET_MAX_KEY 256
#define TC_SECRET_MAX_VAL 16384
#define TC_CACHE_SLOTS 256
#define TC_MEM_SLOTS 256

static void copy_cstr(const uint8_t *src, int32_t len, char *dst, size_t dst_cap) {
    if (!dst || dst_cap == 0) return;
    if (!src || len <= 0) {
        dst[0] = '\0';
        return;
    }
    size_t n = (size_t)len;
    if (n >= dst_cap) n = dst_cap - 1;
    memcpy(dst, src, n);
    dst[n] = '\0';
}

static void zero_free(char *p, size_t n) {
    if (!p) return;
    if (n > 0) {
        volatile uint8_t *vp = (volatile uint8_t *)p;
        for (size_t i = 0; i < n; i++) vp[i] = 0;
    }
    free(p);
}

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <wincred.h>

static SRWLOCK g_mu = SRWLOCK_INIT;
static void mu_lock(void) { AcquireSRWLockExclusive(&g_mu); }
static void mu_unlock(void) { ReleaseSRWLockExclusive(&g_mu); }
#else
#include <dlfcn.h>
#include <pthread.h>

static pthread_mutex_t g_mu = PTHREAD_MUTEX_INITIALIZER;
static void mu_lock(void) { pthread_mutex_lock(&g_mu); }
static void mu_unlock(void) { pthread_mutex_unlock(&g_mu); }
#endif

typedef struct {
    int used;
    int not_found; // 1 = negative cache entry (known absent)
    char key[TC_SECRET_MAX_KEY];
    char *val;
    int32_t val_len;
} tc_cache_slot_t;

typedef struct {
    int used;
    char service[64];
    char key[TC_SECRET_MAX_KEY];
    char *val;
    int32_t val_len;
} tc_mem_slot_t;

static tc_cache_slot_t g_cache[TC_CACHE_SLOTS];
static tc_mem_slot_t g_mem[TC_MEM_SLOTS];
static int g_memory_only = 0;

static int is_memory_only_locked(void) {
    if (g_memory_only) return 1;
    const char *env = getenv("TC_SECRETS_MEMORY_ONLY");
    return (env && env[0] && strcmp(env, "0") != 0) ? 1 : 0;
}

static void cache_clear_locked(void) {
    for (int i = 0; i < TC_CACHE_SLOTS; i++) {
        if (g_cache[i].val) {
            zero_free(g_cache[i].val, (size_t)g_cache[i].val_len);
            g_cache[i].val = NULL;
        }
        g_cache[i].val_len = 0;
        g_cache[i].used = 0;
        g_cache[i].not_found = 0;
        g_cache[i].key[0] = '\0';
    }
}

static void mem_clear_locked(void) {
    for (int i = 0; i < TC_MEM_SLOTS; i++) {
        if (g_mem[i].val) {
            zero_free(g_mem[i].val, (size_t)g_mem[i].val_len);
            g_mem[i].val = NULL;
        }
        g_mem[i].val_len = 0;
        g_mem[i].used = 0;
        g_mem[i].service[0] = '\0';
        g_mem[i].key[0] = '\0';
    }
}

// Returns: >=0 cached byte length (copied into dst), -1 negative cache hit (not found), -2 cache miss.
static int32_t cache_get_locked(const char *key, uint8_t *dst, int32_t cap) {
    for (int i = 0; i < TC_CACHE_SLOTS; i++) {
        if (g_cache[i].used && strcmp(g_cache[i].key, key) == 0) {
            if (g_cache[i].not_found) return -1;
            int32_t len = g_cache[i].val_len;
            if (len > cap) len = cap;
            if (len > 0 && dst && g_cache[i].val) {
                memcpy(dst, g_cache[i].val, (size_t)len);
            }
            return len;
        }
    }
    return -2;
}

static void cache_put_locked(const char *key, const char *val, int32_t val_len, int not_found) {
    int slot = -1;
    for (int i = 0; i < TC_CACHE_SLOTS; i++) {
        if (g_cache[i].used && strcmp(g_cache[i].key, key) == 0) {
            slot = i;
            break;
        }
        if (!g_cache[i].used && slot < 0) slot = i;
    }
    if (slot < 0) slot = 0;
    if (g_cache[slot].val) {
        zero_free(g_cache[slot].val, (size_t)g_cache[slot].val_len);
        g_cache[slot].val = NULL;
        g_cache[slot].val_len = 0;
    }
    g_cache[slot].used = 1;
    g_cache[slot].not_found = not_found ? 1 : 0;
    strncpy(g_cache[slot].key, key, sizeof(g_cache[slot].key) - 1);
    g_cache[slot].key[sizeof(g_cache[slot].key) - 1] = '\0';
    if (!not_found && val && val_len > 0) {
        if (val_len > TC_SECRET_MAX_VAL) val_len = TC_SECRET_MAX_VAL;
        char *cp = (char *)malloc((size_t)val_len + 1);
        if (cp) {
            memcpy(cp, val, (size_t)val_len);
            cp[val_len] = '\0';
            g_cache[slot].val = cp;
            g_cache[slot].val_len = val_len;
        }
    }
}

static int32_t mem_set_service_locked(const char *service, const char *key, const char *val, int32_t val_len) {
    int slot = -1;
    for (int i = 0; i < TC_MEM_SLOTS; i++) {
        if (g_mem[i].used && strcmp(g_mem[i].service, service) == 0 && strcmp(g_mem[i].key, key) == 0) {
            slot = i;
            break;
        }
        if (!g_mem[i].used && slot < 0) slot = i;
    }
    if (slot < 0) return 0;
    if (val_len < 0) val_len = 0;
    if (val_len > TC_SECRET_MAX_VAL) val_len = TC_SECRET_MAX_VAL;
    char *cp = (char *)malloc((size_t)val_len + 1);
    if (!cp) return 0;
    if (val_len > 0 && val) memcpy(cp, val, (size_t)val_len);
    cp[val_len] = '\0';
    if (g_mem[slot].val) {
        zero_free(g_mem[slot].val, (size_t)g_mem[slot].val_len);
    }
    g_mem[slot].used = 1;
    strncpy(g_mem[slot].service, service, sizeof(g_mem[slot].service) - 1);
    g_mem[slot].service[sizeof(g_mem[slot].service) - 1] = '\0';
    strncpy(g_mem[slot].key, key, sizeof(g_mem[slot].key) - 1);
    g_mem[slot].key[sizeof(g_mem[slot].key) - 1] = '\0';
    g_mem[slot].val = cp;
    g_mem[slot].val_len = val_len;
    return 1;
}

static int32_t mem_get_service_locked(const char *service, const char *key, uint8_t *dst, int32_t cap) {
    for (int i = 0; i < TC_MEM_SLOTS; i++) {
        if (g_mem[i].used && strcmp(g_mem[i].service, service) == 0 && strcmp(g_mem[i].key, key) == 0) {
            int32_t len = g_mem[i].val_len;
            if (len > cap) len = cap;
            if (len > 0 && dst && g_mem[i].val) memcpy(dst, g_mem[i].val, (size_t)len);
            return len;
        }
    }
    return -1;
}

static void mem_del_all_services_locked(const char *key) {
    for (int i = 0; i < TC_MEM_SLOTS; i++) {
        if (g_mem[i].used && strcmp(g_mem[i].key, key) == 0) {
            if (g_mem[i].val) {
                zero_free(g_mem[i].val, (size_t)g_mem[i].val_len);
                g_mem[i].val = NULL;
            }
            g_mem[i].val_len = 0;
            g_mem[i].used = 0;
            g_mem[i].service[0] = '\0';
            g_mem[i].key[0] = '\0';
        }
    }
}

static int32_t mem_get_with_fallback_locked(const char *key, uint8_t *dst, int32_t cap) {
    static const char *services[] = { "TownCrier", "TownCrier-Blood", "OctochorpeBot" };
    for (int s = 0; s < 3; s++) {
        int32_t n = mem_get_service_locked(services[s], key, dst, cap);
        if (n >= 0) {
            if (s > 0) {
                // Migrate legacy entry to primary "TownCrier" namespace.
                mem_set_service_locked("TownCrier", key, (const char *)dst, n);
            }
            return n;
        }
    }
    return -1;
}

#ifdef _WIN32

static int build_target_w(const char *prefix, const char *key, wchar_t *out, int out_cap) {
    if (!prefix || !key || !out || out_cap <= 0) return 0;
    char full[512];
    size_t plen = strlen(prefix);
    size_t klen = strlen(key);
    if (plen + klen + 1 > sizeof(full)) return 0;
    memcpy(full, prefix, plen);
    memcpy(full + plen, key, klen + 1);
    return MultiByteToWideChar(CP_UTF8, 0, full, -1, out, out_cap) > 0;
}

static int win_cred_write_target(const char *prefix, const char *key, const char *val, int32_t vlen) {
    wchar_t target[512];
    if (!build_target_w(prefix, key, target, 512)) return 0;
    CREDENTIALW cred;
    memset(&cred, 0, sizeof(cred));
    cred.Type = CRED_TYPE_GENERIC;
    cred.TargetName = target;
    cred.CredentialBlobSize = (DWORD)vlen;
    cred.CredentialBlob = (LPBYTE)val;
    cred.Persist = CRED_PERSIST_LOCAL_MACHINE;
    cred.UserName = L"TownCrier";
    return CredWriteW(&cred, 0) ? 1 : 0;
}

static int32_t win_cred_read_target(const char *prefix, const char *key, uint8_t *dst, int32_t cap) {
    wchar_t target[512];
    if (!build_target_w(prefix, key, target, 512)) return -1;
    PCREDENTIALW pcred = NULL;
    if (!CredReadW(target, CRED_TYPE_GENERIC, 0, &pcred) || !pcred) {
        return -1;
    }
    int32_t len = (int32_t)pcred->CredentialBlobSize;
    if (len > cap) len = cap;
    if (len > 0 && pcred->CredentialBlob && dst) {
        memcpy(dst, pcred->CredentialBlob, (size_t)len);
    }
    CredFree(pcred);
    return len;
}

static void win_cred_delete_target(const char *prefix, const char *key) {
    wchar_t target[512];
    if (!build_target_w(prefix, key, target, 512)) return;
    (void)CredDeleteW(target, CRED_TYPE_GENERIC, 0);
}

int32_t tc_secret_set(const uint8_t *key_p, int32_t key_len, const uint8_t *val_p, int32_t val_len) {
    char key[TC_SECRET_MAX_KEY];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0]) return 0;
    if (val_len < 0) val_len = 0;
    if (val_len > TC_SECRET_MAX_VAL) val_len = TC_SECRET_MAX_VAL;
    char *val = (char *)malloc((size_t)val_len + 1);
    if (!val) return 0;
    if (val_len > 0 && val_p) memcpy(val, val_p, (size_t)val_len);
    val[val_len] = '\0';

    mu_lock();
    cache_put_locked(key, val, val_len, 0);
    int32_t rc = 0;
    if (is_memory_only_locked()) {
        rc = mem_set_service_locked("TownCrier", key, val, val_len);
    } else {
        // Primary target matches Go zalando/go-keyring ("TownCrier:<key>").
        rc = win_cred_write_target("TownCrier:", key, val, val_len);
        if (!rc) {
            rc = mem_set_service_locked("TownCrier", key, val, val_len);
        }
    }
    mu_unlock();
    zero_free(val, (size_t)val_len);
    return rc;
}

int32_t tc_secret_get(const uint8_t *key_p, int32_t key_len, uint8_t *dst, int32_t cap) {
    char key[TC_SECRET_MAX_KEY];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0] || !dst || cap <= 0) return -1;

    mu_lock();
    int32_t cached = cache_get_locked(key, dst, cap);
    if (cached != -2) {
        mu_unlock();
        return cached;
    }

    if (is_memory_only_locked()) {
        int32_t n = mem_get_with_fallback_locked(key, dst, cap);
        if (n >= 0) {
            cache_put_locked(key, (const char *)dst, n, 0);
        } else {
            cache_put_locked(key, NULL, 0, 1);
        }
        mu_unlock();
        return n;
    }

    // Lookup order: Go primary ("TownCrier:"), prior Blood ("TownCrier-Blood/"),
    // alt slash ("TownCrier/"), legacy Go ("OctochorpeBot:").
    static const char *prefixes[] = {
        "TownCrier:",
        "TownCrier-Blood/",
        "TownCrier/",
        "OctochorpeBot:"
    };
    int32_t found = -1;
    int found_idx = -1;
    for (int i = 0; i < 4; i++) {
        int32_t n = win_cred_read_target(prefixes[i], key, dst, cap);
        if (n >= 0) {
            found = n;
            found_idx = i;
            break;
        }
    }
    if (found >= 0) {
        if (found_idx > 0) {
            // Migrate legacy/old-prefix entry to primary Go-compatible target.
            (void)win_cred_write_target("TownCrier:", key, (const char *)dst, found);
        }
        cache_put_locked(key, (const char *)dst, found, 0);
        mu_unlock();
        return found;
    }

    int32_t fb = mem_get_with_fallback_locked(key, dst, cap);
    if (fb >= 0) {
        cache_put_locked(key, (const char *)dst, fb, 0);
    } else {
        cache_put_locked(key, NULL, 0, 1);
    }
    mu_unlock();
    return fb;
}

int32_t tc_secret_delete(const uint8_t *key_p, int32_t key_len) {
    char key[TC_SECRET_MAX_KEY];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0]) return 0;
    mu_lock();
    cache_put_locked(key, NULL, 0, 1);
    mem_del_all_services_locked(key);
    if (!is_memory_only_locked()) {
        win_cred_delete_target("TownCrier:", key);
        win_cred_delete_target("TownCrier-Blood/", key);
        win_cred_delete_target("TownCrier/", key);
        win_cred_delete_target("OctochorpeBot:", key);
    }
    mu_unlock();
    return 1;
}

int32_t tc_secret_backend(uint8_t *dst, int32_t cap) {
    mu_lock();
    const char *name = is_memory_only_locked() ? "memory-only" : "windows-credman";
    mu_unlock();
    int32_t len = (int32_t)strlen(name);
    if (len > cap) len = cap;
    if (dst && len > 0) memcpy(dst, name, (size_t)len);
    return len;
}

#else

typedef struct {
    const char *name;
    int flags;
    const struct {
        const char *name;
        int type;
    } attributes[32];
} tc_secret_schema_t;

typedef int (*fn_store_sync_t)(const tc_secret_schema_t *, const char *, const char *, const char *, void *, void **, ...);
typedef char *(*fn_lookup_sync_t)(const tc_secret_schema_t *, void *, void **, ...);
typedef int (*fn_clear_sync_t)(const tc_secret_schema_t *, void *, void **, ...);
typedef void (*fn_free_t)(char *);

static int g_inited = 0;
static int g_has_libsecret = 0;
static fn_store_sync_t g_store = NULL;
static fn_lookup_sync_t g_lookup = NULL;
static fn_clear_sync_t g_clear = NULL;
static fn_free_t g_free = NULL;

// Go zalando/go-keyring compatible generic Secret Service schema ("service" + "username").
static const tc_secret_schema_t g_go_schema = {
    "org.freedesktop.Secret.Generic",
    0,
    {
        { "service", 0 },
        { "username", 0 },
        { NULL, 0 }
    }
};

// Legacy Blood-only schema ("service" + "key") for seamless read migration.
static const tc_secret_schema_t g_blood_schema = {
    "com.github.mrpoundsign.towncrier.blood",
    0,
    {
        { "service", 0 },
        { "key", 0 },
        { NULL, 0 }
    }
};

static void ensure_init_locked(void) {
    if (g_inited) return;
    g_inited = 1;
    // Only attempt libsecret if a D-Bus session bus is present (avoids headless hangs).
    const char *bus = getenv("DBUS_SESSION_BUS_ADDRESS");
    if (!bus || !bus[0]) return;
    void *h = dlopen("libsecret-1.so.0", RTLD_LAZY | RTLD_LOCAL);
    if (!h) return;
    g_store = (fn_store_sync_t)dlsym(h, "secret_password_store_sync");
    g_lookup = (fn_lookup_sync_t)dlsym(h, "secret_password_lookup_sync");
    g_clear = (fn_clear_sync_t)dlsym(h, "secret_password_clear_sync");
    g_free = (fn_free_t)dlsym(h, "secret_password_free");
    if (g_store && g_lookup && g_clear && g_free) {
        g_has_libsecret = 1;
    }
}

int32_t tc_secret_set(const uint8_t *key_p, int32_t key_len, const uint8_t *val_p, int32_t val_len) {
    char key[TC_SECRET_MAX_KEY];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0]) return 0;
    if (val_len < 0) val_len = 0;
    if (val_len > TC_SECRET_MAX_VAL) val_len = TC_SECRET_MAX_VAL;
    char *val = (char *)malloc((size_t)val_len + 1);
    if (!val) return 0;
    if (val_len > 0 && val_p) memcpy(val, val_p, (size_t)val_len);
    val[val_len] = '\0';

    mu_lock();
    cache_put_locked(key, val, val_len, 0);
    if (is_memory_only_locked()) {
        int32_t rc = mem_set_service_locked("TownCrier", key, val, val_len);
        mu_unlock();
        zero_free(val, (size_t)val_len);
        return rc;
    }
    ensure_init_locked();
    if (g_has_libsecret) {
        void *err = NULL;
        int ok = g_store(&g_go_schema, "default", "TownCrier", val, NULL, &err,
                         "service", "TownCrier", "username", key, NULL);
        if (ok && !err) {
            mu_unlock();
            zero_free(val, (size_t)val_len);
            return 1;
        }
    }
    int32_t rc = mem_set_service_locked("TownCrier", key, val, val_len);
    mu_unlock();
    zero_free(val, (size_t)val_len);
    return rc;
}

int32_t tc_secret_get(const uint8_t *key_p, int32_t key_len, uint8_t *dst, int32_t cap) {
    char key[TC_SECRET_MAX_KEY];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0] || !dst || cap <= 0) return -1;

    mu_lock();
    int32_t cached = cache_get_locked(key, dst, cap);
    if (cached != -2) {
        mu_unlock();
        return cached;
    }

    if (is_memory_only_locked()) {
        int32_t n = mem_get_with_fallback_locked(key, dst, cap);
        if (n >= 0) {
            cache_put_locked(key, (const char *)dst, n, 0);
        } else {
            cache_put_locked(key, NULL, 0, 1);
        }
        mu_unlock();
        return n;
    }

    ensure_init_locked();
    if (g_has_libsecret) {
        char *pw = NULL;
        int migrated = 0;
        void *err = NULL;
        // 1. Primary Go-compatible "TownCrier" entry
        pw = g_lookup(&g_go_schema, NULL, &err, "service", "TownCrier", "username", key, NULL);
        if (!pw || err) {
            if (pw) { g_free(pw); pw = NULL; }
            err = NULL;
            // 2. Prior Blood-only "TownCrier-Blood" entry
            pw = g_lookup(&g_blood_schema, NULL, &err, "service", "TownCrier-Blood", "key", key, NULL);
            if (pw && !err) migrated = 1;
        }
        if (!pw || err) {
            if (pw) { g_free(pw); pw = NULL; }
            err = NULL;
            // 3. Legacy Go "OctochorpeBot" entry
            pw = g_lookup(&g_go_schema, NULL, &err, "service", "OctochorpeBot", "username", key, NULL);
            if (pw && !err) migrated = 1;
        }
        if (pw && !err) {
            int32_t full_len = (int32_t)strlen(pw);
            if (migrated) {
                void *merr = NULL;
                (void)g_store(&g_go_schema, "default", "TownCrier", pw, NULL, &merr,
                              "service", "TownCrier", "username", key, NULL);
            }
            cache_put_locked(key, pw, full_len, 0);
            int32_t len = full_len > cap ? cap : full_len;
            if (len > 0) memcpy(dst, pw, (size_t)len);
            g_free(pw);
            mu_unlock();
            return len;
        }
        if (pw) g_free(pw);
    }

    int32_t rc = mem_get_with_fallback_locked(key, dst, cap);
    if (rc >= 0) {
        cache_put_locked(key, (const char *)dst, rc, 0);
    } else {
        cache_put_locked(key, NULL, 0, 1);
    }
    mu_unlock();
    return rc;
}

int32_t tc_secret_delete(const uint8_t *key_p, int32_t key_len) {
    char key[TC_SECRET_MAX_KEY];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0]) return 0;

    mu_lock();
    cache_put_locked(key, NULL, 0, 1);
    mem_del_all_services_locked(key);
    if (!is_memory_only_locked()) {
        ensure_init_locked();
        if (g_has_libsecret) {
            void *err = NULL;
            (void)g_clear(&g_go_schema, NULL, &err, "service", "TownCrier", "username", key, NULL);
            err = NULL;
            (void)g_clear(&g_blood_schema, NULL, &err, "service", "TownCrier-Blood", "key", key, NULL);
            err = NULL;
            (void)g_clear(&g_go_schema, NULL, &err, "service", "OctochorpeBot", "username", key, NULL);
        }
    }
    mu_unlock();
    return 1;
}

int32_t tc_secret_backend(uint8_t *dst, int32_t cap) {
    mu_lock();
    const char *name = "memory-fallback";
    if (is_memory_only_locked()) {
        name = "memory-only";
    } else {
        ensure_init_locked();
        name = g_has_libsecret ? "libsecret" : "memory-fallback";
    }
    mu_unlock();
    int32_t len = (int32_t)strlen(name);
    if (len > cap) len = cap;
    if (dst && len > 0) memcpy(dst, name, (size_t)len);
    return len;
}

#endif

// Test guard & cache management helpers (shared across Windows & Linux).
int32_t tc_secret_set_memory_only(int32_t enabled) {
    mu_lock();
    g_memory_only = enabled ? 1 : 0;
    cache_clear_locked();
    if (!g_memory_only) {
        mem_clear_locked();
    }
    mu_unlock();
    return 1;
}

int32_t tc_secret_clear_cache(void) {
    mu_lock();
    cache_clear_locked();
    mu_unlock();
    return 1;
}

// Seeds a specific service namespace in the in-memory store (used by unit tests to verify
// legacy "TownCrier-Blood" / "OctochorpeBot" fallback and migration without touching OS keyring).
int32_t tc_secret_seed_memory_service(
    const uint8_t *svc_p, int32_t svc_len,
    const uint8_t *key_p, int32_t key_len,
    const uint8_t *val_p, int32_t val_len
) {
    char svc[64];
    char key[TC_SECRET_MAX_KEY];
    copy_cstr(svc_p, svc_len, svc, sizeof(svc));
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!svc[0] || !key[0]) return 0;
    if (val_len < 0) val_len = 0;
    if (val_len > TC_SECRET_MAX_VAL) val_len = TC_SECRET_MAX_VAL;
    char *val = (char *)malloc((size_t)val_len + 1);
    if (!val) return 0;
    if (val_len > 0 && val_p) memcpy(val, val_p, (size_t)val_len);
    val[val_len] = '\0';

    mu_lock();
    int32_t rc = mem_set_service_locked(svc, key, val, val_len);
    mu_unlock();
    zero_free(val, (size_t)val_len);
    return rc;
}

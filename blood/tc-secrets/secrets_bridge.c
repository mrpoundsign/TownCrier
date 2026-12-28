// OS-native credential storage bridge for TownCrier (Blood):
// - Windows: advapi32 CredWriteW / CredReadW / CredDeleteW (Windows Credential Manager)
// - Linux: dlopen("libsecret-1.so.0") Secret Service API, with clean in-process memory fallback
//          when running headless (e.g. CI / WSL without a D-Bus keyring daemon).

#include <stdint.h>
#include <stdlib.h>
#include <string.h>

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

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <wincred.h>

static int build_target_w(const char *key, wchar_t *out, int out_cap) {
    if (!key || !out || out_cap <= 0) return 0;
    const char prefix[] = "TownCrier-Blood/";
    char full[512];
    size_t plen = strlen(prefix);
    size_t klen = strlen(key);
    if (plen + klen + 1 > sizeof(full)) return 0;
    memcpy(full, prefix, plen);
    memcpy(full + plen, key, klen + 1);
    return MultiByteToWideChar(CP_UTF8, 0, full, -1, out, out_cap) > 0;
}

int32_t tc_secret_set(const uint8_t *key_p, int32_t key_len, const uint8_t *val_p, int32_t val_len) {
    char key[128];
    char value[2048];
    copy_cstr(key_p, key_len, key, sizeof(key));
    copy_cstr(val_p, val_len, value, sizeof(value));
    if (!key[0]) return 0;
    wchar_t target[512];
    if (!build_target_w(key, target, 512)) return 0;
    size_t vlen = strlen(value);
    CREDENTIALW cred;
    memset(&cred, 0, sizeof(cred));
    cred.Type = CRED_TYPE_GENERIC;
    cred.TargetName = target;
    cred.CredentialBlobSize = (DWORD)vlen;
    cred.CredentialBlob = (LPBYTE)value;
    cred.Persist = CRED_PERSIST_LOCAL_MACHINE;
    cred.UserName = L"TownCrier";
    return CredWriteW(&cred, 0) ? 1 : 0;
}

int32_t tc_secret_get(const uint8_t *key_p, int32_t key_len, uint8_t *dst, int32_t cap) {
    char key[128];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0] || !dst || cap <= 0) return -1;
    wchar_t target[512];
    if (!build_target_w(key, target, 512)) return -1;
    PCREDENTIALW pcred = NULL;
    if (!CredReadW(target, CRED_TYPE_GENERIC, 0, &pcred) || !pcred) {
        return -1;
    }
    int32_t len = (int32_t)pcred->CredentialBlobSize;
    if (len > cap) len = cap;
    if (len > 0 && pcred->CredentialBlob) {
        memcpy(dst, pcred->CredentialBlob, (size_t)len);
    }
    CredFree(pcred);
    return len;
}

int32_t tc_secret_delete(const uint8_t *key_p, int32_t key_len) {
    char key[128];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0]) return 0;
    wchar_t target[512];
    if (!build_target_w(key, target, 512)) return 0;
    if (CredDeleteW(target, CRED_TYPE_GENERIC, 0)) return 1;
    return GetLastError() == ERROR_NOT_FOUND ? 1 : 0;
}

int32_t tc_secret_backend(uint8_t *dst, int32_t cap) {
    const char *name = "windows-credman";
    int32_t len = (int32_t)strlen(name);
    if (len > cap) len = cap;
    if (dst && len > 0) memcpy(dst, name, (size_t)len);
    return len;
}

#else

#include <dlfcn.h>
#include <pthread.h>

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

typedef struct {
    char key[128];
    char val[2048];
    int used;
} tc_mem_slot_t;

#define TC_MEM_SLOTS 32
static pthread_mutex_t g_mu = PTHREAD_MUTEX_INITIALIZER;
static int g_inited = 0;
static int g_has_libsecret = 0;
static fn_store_sync_t g_store = NULL;
static fn_lookup_sync_t g_lookup = NULL;
static fn_clear_sync_t g_clear = NULL;
static fn_free_t g_free = NULL;
static tc_mem_slot_t g_mem[TC_MEM_SLOTS];

static const tc_secret_schema_t g_schema = {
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

static int32_t mem_set_locked(const char *key, const char *val) {
    int free_idx = -1;
    for (int i = 0; i < TC_MEM_SLOTS; i++) {
        if (g_mem[i].used && strcmp(g_mem[i].key, key) == 0) {
            strncpy(g_mem[i].val, val, sizeof(g_mem[i].val) - 1);
            g_mem[i].val[sizeof(g_mem[i].val) - 1] = '\0';
            return 1;
        }
        if (!g_mem[i].used && free_idx < 0) free_idx = i;
    }
    if (free_idx < 0) return 0;
    g_mem[free_idx].used = 1;
    strncpy(g_mem[free_idx].key, key, sizeof(g_mem[free_idx].key) - 1);
    g_mem[free_idx].key[sizeof(g_mem[free_idx].key) - 1] = '\0';
    strncpy(g_mem[free_idx].val, val, sizeof(g_mem[free_idx].val) - 1);
    g_mem[free_idx].val[sizeof(g_mem[free_idx].val) - 1] = '\0';
    return 1;
}

static int32_t mem_get_locked(const char *key, uint8_t *dst, int32_t cap) {
    for (int i = 0; i < TC_MEM_SLOTS; i++) {
        if (g_mem[i].used && strcmp(g_mem[i].key, key) == 0) {
            int32_t len = (int32_t)strlen(g_mem[i].val);
            if (len > cap) len = cap;
            if (len > 0) memcpy(dst, g_mem[i].val, (size_t)len);
            return len;
        }
    }
    return -1;
}

static int32_t mem_del_locked(const char *key) {
    for (int i = 0; i < TC_MEM_SLOTS; i++) {
        if (g_mem[i].used && strcmp(g_mem[i].key, key) == 0) {
            memset(g_mem[i].val, 0, sizeof(g_mem[i].val));
            g_mem[i].used = 0;
            g_mem[i].key[0] = '\0';
            return 1;
        }
    }
    return 1;
}

int32_t tc_secret_set(const uint8_t *key_p, int32_t key_len, const uint8_t *val_p, int32_t val_len) {
    char key[128];
    char value[2048];
    copy_cstr(key_p, key_len, key, sizeof(key));
    copy_cstr(val_p, val_len, value, sizeof(value));
    if (!key[0]) return 0;
    pthread_mutex_lock(&g_mu);
    ensure_init_locked();
    if (g_has_libsecret) {
        void *err = NULL;
        int ok = g_store(&g_schema, "default", "TownCrier-Blood", value, NULL, &err,
                         "service", "TownCrier-Blood", "key", key, NULL);
        if (ok && !err) {
            pthread_mutex_unlock(&g_mu);
            return 1;
        }
    }
    int32_t rc = mem_set_locked(key, value);
    pthread_mutex_unlock(&g_mu);
    return rc;
}

int32_t tc_secret_get(const uint8_t *key_p, int32_t key_len, uint8_t *dst, int32_t cap) {
    char key[128];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0] || !dst || cap <= 0) return -1;
    pthread_mutex_lock(&g_mu);
    ensure_init_locked();
    if (g_has_libsecret) {
        void *err = NULL;
        char *pw = g_lookup(&g_schema, NULL, &err,
                            "service", "TownCrier-Blood", "key", key, NULL);
        if (pw && !err) {
            int32_t len = (int32_t)strlen(pw);
            if (len > cap) len = cap;
            if (len > 0) memcpy(dst, pw, (size_t)len);
            g_free(pw);
            pthread_mutex_unlock(&g_mu);
            return len;
        }
        if (pw) g_free(pw);
    }
    int32_t rc = mem_get_locked(key, dst, cap);
    pthread_mutex_unlock(&g_mu);
    return rc;
}

int32_t tc_secret_delete(const uint8_t *key_p, int32_t key_len) {
    char key[128];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0]) return 0;
    pthread_mutex_lock(&g_mu);
    ensure_init_locked();
    if (g_has_libsecret) {
        void *err = NULL;
        (void)g_clear(&g_schema, NULL, &err,
                      "service", "TownCrier-Blood", "key", key, NULL);
    }
    int32_t rc = mem_del_locked(key);
    pthread_mutex_unlock(&g_mu);
    return rc;
}

int32_t tc_secret_backend(uint8_t *dst, int32_t cap) {
    pthread_mutex_lock(&g_mu);
    ensure_init_locked();
    const char *name = g_has_libsecret ? "libsecret" : "memory-fallback";
    pthread_mutex_unlock(&g_mu);
    int32_t len = (int32_t)strlen(name);
    if (len > cap) len = cap;
    if (dst && len > 0) memcpy(dst, name, (size_t)len);
    return len;
}

#endif

// Dual-OS optional offline sherpa-onnx Kokoro-82M C bridge using dlopen() / LoadLibraryA().
// On Windows, tries DirectML (model.onnx) first when DirectML.dll is present, then falls back to CPU (model.int8.onnx).
// Zero compile-time dependency on sherpa-onnx; degrades gracefully if libs or models are absent.

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <ctype.h>
#else
#define _GNU_SOURCE
#include <dlfcn.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#endif

// Exact ABI layouts from sherpa-onnx v1.13.8 c-api.h
typedef struct {
    const char *model;
    const char *lexicon;
    const char *tokens;
    const char *data_dir;
    float noise_scale;
    float noise_scale_w;
    float length_scale;
    const char *dict_dir;
} SherpaVitsCfg;

typedef struct {
    const char *acoustic_model;
    const char *vocoder;
    const char *lexicon;
    const char *tokens;
    const char *data_dir;
    float noise_scale;
    float length_scale;
    const char *dict_dir;
} SherpaMatchaCfg;

typedef struct {
    const char *model;
    const char *voices;
    const char *tokens;
    const char *data_dir;
    float length_scale;
    const char *dict_dir;
    const char *lexicon;
    const char *lang;
} SherpaKokoroCfg;

typedef struct {
    const char *model;
    const char *voices;
    const char *tokens;
    const char *data_dir;
    float length_scale;
} SherpaKittenCfg;

typedef struct {
    const char *tokens;
    const char *encoder;
    const char *decoder;
    const char *vocoder;
    const char *data_dir;
    const char *lexicon;
    float feat_scale;
    float t_shift;
    float target_rms;
    float guidance_scale;
} SherpaZipvoiceCfg;

typedef struct {
    const char *lm_flow;
    const char *lm_main;
    const char *encoder;
    const char *decoder;
    const char *text_conditioner;
    const char *vocab_json;
    const char *token_scores_json;
    int32_t voice_embedding_cache_capacity;
} SherpaPocketCfg;

typedef struct {
    const char *duration_predictor;
    const char *text_encoder;
    const char *vector_estimator;
    const char *vocoder;
    const char *tts_json;
    const char *unicode_indexer;
    const char *voice_style;
} SherpaSupertonicCfg;

typedef struct {
    SherpaVitsCfg vits;
    int32_t num_threads;
    int32_t debug;
    const char *provider;
    SherpaMatchaCfg matcha;
    SherpaKokoroCfg kokoro;
    SherpaKittenCfg kitten;
    SherpaZipvoiceCfg zipvoice;
    SherpaPocketCfg pocket;
    SherpaSupertonicCfg supertonic;
} SherpaOfflineTtsModelCfg;

typedef struct {
    SherpaOfflineTtsModelCfg model;
    const char *rule_fsts;
    int32_t max_num_sentences;
    const char *rule_fars;
    float silence_scale;
} SherpaOfflineTtsCfg;

typedef struct {
    float silence_scale;
    float speed;
    int32_t sid;
    const float *reference_audio;
    int32_t reference_audio_len;
    int32_t reference_sample_rate;
    const char *reference_text;
    int32_t num_steps;
    const char *extra;
} SherpaGenCfg;

typedef struct {
    const float *samples;
    int32_t n;
    int32_t sample_rate;
} SherpaGenAudio;

typedef const void *(*fn_create_t)(const SherpaOfflineTtsCfg *);
typedef void (*fn_destroy_t)(const void *);
typedef int32_t (*fn_sr_t)(const void *);
typedef const SherpaGenAudio *(*fn_gen_cfg_t)(const void *, const char *, const SherpaGenCfg *, void *, void *);
typedef void (*fn_free_audio_t)(const SherpaGenAudio *);

#ifdef _WIN32
static SRWLOCK g_mu = SRWLOCK_INIT;
static void mu_lock(void) { AcquireSRWLockExclusive(&g_mu); }
static void mu_unlock(void) { ReleaseSRWLockExclusive(&g_mu); }
typedef HMODULE tc_dl_t;
static tc_dl_t g_dml_dl = NULL;
static int g_has_dml = 0;
#define PATH_SEP '\\'
#else
static pthread_mutex_t g_mu = PTHREAD_MUTEX_INITIALIZER;
static void mu_lock(void) { pthread_mutex_lock(&g_mu); }
static void mu_unlock(void) { pthread_mutex_unlock(&g_mu); }
typedef void *tc_dl_t;
#define PATH_SEP '/'
#endif

static tc_dl_t g_ort_dl = NULL;
static tc_dl_t g_sherpa_dl = NULL;
static const void *g_tts = NULL;
static int32_t g_sr = 24000;
static fn_create_t g_create = NULL;
static fn_destroy_t g_destroy = NULL;
static fn_sr_t g_get_sr = NULL;
static fn_gen_cfg_t g_gen_cfg = NULL;
static fn_free_audio_t g_free_audio = NULL;
static char g_err[256] = "not initialized";

static void set_err(const char *msg) {
    if (!msg) msg = "";
    snprintf(g_err, sizeof(g_err), "%s", msg);
}

static int file_exists(const char *path) {
    if (!path || !path[0]) return 0;
#ifdef _WIN32
    DWORD attr = GetFileAttributesA(path);
    return attr != INVALID_FILE_ATTRIBUTES && !(attr & FILE_ATTRIBUTE_DIRECTORY);
#else
    struct stat st;
    return stat(path, &st) == 0 && S_ISREG(st.st_mode);
#endif
}

static int dir_exists(const char *path) {
    if (!path || !path[0]) return 0;
#ifdef _WIN32
    DWORD attr = GetFileAttributesA(path);
    return attr != INVALID_FILE_ATTRIBUTES && (attr & FILE_ATTRIBUTE_DIRECTORY);
#else
    struct stat st;
    return stat(path, &st) == 0 && S_ISDIR(st.st_mode);
#endif
}

static void *tc_sym(tc_dl_t h, const char *name) {
#ifdef _WIN32
    return (void *)GetProcAddress(h, name);
#else
    return dlsym(h, name);
#endif
}

static int try_load_libs(const char *dir) {
    if (!dir || !dir[0]) return 0;
#ifdef _WIN32
    char dml_path[1024];
    char ort_path[1024];
    char api_path[1024];
    snprintf(dml_path, sizeof(dml_path), "%s\\DirectML.dll", dir);
    snprintf(ort_path, sizeof(ort_path), "%s\\onnxruntime.dll", dir);
    snprintf(api_path, sizeof(api_path), "%s\\sherpa-onnx-c-api.dll", dir);
    if (!file_exists(api_path)) return 0;
    if (file_exists(dml_path)) {
        g_dml_dl = LoadLibraryA(dml_path);
        g_has_dml = (g_dml_dl != NULL);
    }
    if (file_exists(ort_path)) {
        g_ort_dl = LoadLibraryA(ort_path);
    }
    g_sherpa_dl = LoadLibraryExA(api_path, NULL, LOAD_WITH_ALTERED_SEARCH_PATH);
    if (!g_sherpa_dl) {
        g_sherpa_dl = LoadLibraryA(api_path);
    }
    if (!g_sherpa_dl) {
        snprintf(g_err, sizeof(g_err), "LoadLibrary failed (%lu)", (unsigned long)GetLastError());
        return 0;
    }
#else
    char ort_path[1024];
    char api_path[1024];
    snprintf(ort_path, sizeof(ort_path), "%s/libonnxruntime.so", dir);
    snprintf(api_path, sizeof(api_path), "%s/libsherpa-onnx-c-api.so", dir);
    if (!file_exists(api_path)) return 0;
    if (file_exists(ort_path)) {
        g_ort_dl = dlopen(ort_path, RTLD_NOW | RTLD_GLOBAL);
    }
    g_sherpa_dl = dlopen(api_path, RTLD_NOW | RTLD_GLOBAL);
    if (!g_sherpa_dl) {
        set_err(dlerror());
        return 0;
    }
#endif
    g_create = (fn_create_t)tc_sym(g_sherpa_dl, "SherpaOnnxCreateOfflineTts");
    g_destroy = (fn_destroy_t)tc_sym(g_sherpa_dl, "SherpaOnnxDestroyOfflineTts");
    g_get_sr = (fn_sr_t)tc_sym(g_sherpa_dl, "SherpaOnnxOfflineTtsSampleRate");
    g_gen_cfg = (fn_gen_cfg_t)tc_sym(g_sherpa_dl, "SherpaOnnxOfflineTtsGenerateWithConfig");
    g_free_audio = (fn_free_audio_t)tc_sym(g_sherpa_dl, "SherpaOnnxDestroyOfflineTtsGeneratedAudio");
    if (!g_create || !g_destroy || !g_get_sr || !g_gen_cfg || !g_free_audio) {
        set_err("missing SherpaOnnx offline TTS symbols");
        return 0;
    }
    return 1;
}

static int find_kokoro_dir(char *out_dir, size_t cap) {
    const char *env_dir = getenv("TOWNCRIER_MODELS_DIR");
    char cand[1024];

    if (env_dir && env_dir[0]) {
        snprintf(cand, sizeof(cand), "%s%ckokoro-en", env_dir, PATH_SEP);
        if (dir_exists(cand)) { snprintf(out_dir, cap, "%s", cand); return 1; }
    }
#ifdef _WIN32
    const char *local_app = getenv("LOCALAPPDATA");
    if (local_app && local_app[0]) {
        snprintf(cand, sizeof(cand), "%s\\com.github.mrpoundsign.towncrier\\models\\kokoro-en", local_app);
        if (dir_exists(cand)) { snprintf(out_dir, cap, "%s", cand); return 1; }
    }
    if (dir_exists(".\\models\\kokoro-en")) {
        snprintf(out_dir, cap, ".\\models\\kokoro-en");
        return 1;
    }
#else
    const char *home = getenv("HOME");
    if (home && home[0]) {
        snprintf(cand, sizeof(cand), "%s/.local/share/towncrier/models/kokoro-en", home);
        if (dir_exists(cand)) { snprintf(out_dir, cap, "%s", cand); return 1; }
    }
    const char *wsl_win = "/mnt/c/Users/mrpou/AppData/Local/com.github.mrpoundsign.towncrier/models/kokoro-en";
    if (dir_exists(wsl_win)) {
        snprintf(out_dir, cap, "%s", wsl_win);
        return 1;
    }
#endif
    return 0;
}

static const void *create_kokoro(
    const char *model_path,
    const char *voices_path,
    const char *tokens_path,
    const char *data_dir,
    const char *lexicon_path,
    int32_t num_threads,
    const char *provider
) {
    SherpaOfflineTtsCfg cfg;
    memset(&cfg, 0, sizeof(cfg));
    cfg.model.kokoro.model = model_path;
    cfg.model.kokoro.voices = voices_path;
    cfg.model.kokoro.tokens = tokens_path;
    cfg.model.kokoro.data_dir = dir_exists(data_dir) ? data_dir : "";
    cfg.model.kokoro.lexicon = file_exists(lexicon_path) ? lexicon_path : "";
    cfg.model.kokoro.lang = "en-us";
    cfg.model.kokoro.length_scale = 1.0f;
    cfg.model.num_threads = num_threads;
    cfg.model.provider = provider;
    cfg.model.debug = 0;
    cfg.max_num_sentences = 1;
    cfg.silence_scale = 0.2f;
    return g_create(&cfg);
}

int32_t tc_sherpa_init(int32_t num_threads) {
    mu_lock();
    if (g_tts) { mu_unlock(); return 1; }
    if (num_threads <= 0) num_threads = 4;

    const char *env_lib = getenv("SHERPA_ONNX_LIB_DIR");
    int loaded = 0;
#ifdef _WIN32
    char exe_dir[1024];
    exe_dir[0] = '\0';
    DWORD n = GetModuleFileNameA(NULL, exe_dir, (DWORD)sizeof(exe_dir));
    if (n > 0 && n < sizeof(exe_dir)) {
        char *slash = strrchr(exe_dir, '\\');
        if (slash) *slash = '\0';
    }
    char local_dir[1024];
    local_dir[0] = '\0';
    const char *local_app = getenv("LOCALAPPDATA");
    if (local_app && local_app[0]) {
        snprintf(local_dir, sizeof(local_dir), "%s\\com.github.mrpoundsign.towncrier", local_app);
    }
    loaded = try_load_libs(env_lib) ||
             try_load_libs(exe_dir) ||
             try_load_libs(".") ||
             try_load_libs(local_dir);
    if (!loaded) {
        if (strcmp(g_err, "not initialized") == 0) {
            set_err("sherpa-onnx-c-api.dll not found");
        }
        mu_unlock();
        return 0;
    }
#else
    const char *home = getenv("HOME");
    char go_mod_lib[1024];
    go_mod_lib[0] = '\0';
    if (home && home[0]) {
        snprintf(go_mod_lib, sizeof(go_mod_lib),
            "%s/go/pkg/mod/github.com/k2-fsa/sherpa-onnx-go-linux@v1.13.8/lib/x86_64-unknown-linux-gnu",
            home);
    }
    loaded = try_load_libs(env_lib) ||
             try_load_libs("./lib") ||
             try_load_libs("/usr/local/lib") ||
             try_load_libs(go_mod_lib);
    if (!loaded) {
        if (strcmp(g_err, "not initialized") == 0) {
            set_err("libsherpa-onnx-c-api.so not found");
        }
        mu_unlock();
        return 0;
    }
#endif

    char model_dir[1024];
    if (!find_kokoro_dir(model_dir, sizeof(model_dir))) {
        set_err("kokoro-en model directory not found");
        mu_unlock();
        return 0;
    }

    char fp32_path[1280], int8_path[1280], voices_path[1280], tokens_path[1280], data_dir[1280], lexicon_path[1280];
    snprintf(fp32_path, sizeof(fp32_path), "%s%cmodel.onnx", model_dir, PATH_SEP);
    snprintf(int8_path, sizeof(int8_path), "%s%cmodel.int8.onnx", model_dir, PATH_SEP);
    snprintf(voices_path, sizeof(voices_path), "%s%cvoices.bin", model_dir, PATH_SEP);
    snprintf(tokens_path, sizeof(tokens_path), "%s%ctokens.txt", model_dir, PATH_SEP);
    snprintf(data_dir, sizeof(data_dir), "%s%cespeak-ng-data", model_dir, PATH_SEP);
    snprintf(lexicon_path, sizeof(lexicon_path), "%s%clexicon-us-en.txt", model_dir, PATH_SEP);

    if ((!file_exists(fp32_path) && !file_exists(int8_path)) || !file_exists(voices_path) || !file_exists(tokens_path)) {
        set_err("kokoro-en missing model/voices.bin/tokens.txt");
        mu_unlock();
        return 0;
    }

#ifdef _WIN32
    // Match AGENTS.md Rule #5: use FP32 model.onnx on DirectML, INT8 model.int8.onnx on CPU.
    if (g_has_dml && file_exists(fp32_path)) {
        g_tts = create_kokoro(fp32_path, voices_path, tokens_path, data_dir, lexicon_path, num_threads, "dml");
    }
#endif
    if (!g_tts) {
        const char *cpu_model = file_exists(int8_path) ? int8_path : fp32_path;
        g_tts = create_kokoro(cpu_model, voices_path, tokens_path, data_dir, lexicon_path, num_threads, "cpu");
    }
    if (!g_tts) {
        set_err("SherpaOnnxCreateOfflineTts failed");
        mu_unlock();
        return 0;
    }
    g_sr = g_get_sr(g_tts);
    if (g_sr <= 0) g_sr = 24000;
    set_err("ok");
    mu_unlock();
    return 1;
}

int32_t tc_sherpa_is_ready(void) {
    return g_tts ? 1 : 0;
}

int32_t tc_sherpa_sample_rate(void) {
    return g_sr;
}

int32_t tc_sherpa_synth(const char *text, int32_t sid, float speed, float **out_samples, int32_t *out_len, int32_t *out_sr) {
    if (!g_tts || !text || !out_samples || !out_len || !out_sr) {
        return 0;
    }
    *out_samples = NULL;
    *out_len = 0;
    *out_sr = g_sr;

    SherpaGenCfg gcfg;
    memset(&gcfg, 0, sizeof(gcfg));
    gcfg.silence_scale = 0.2f;
    gcfg.speed = speed > 0.1f ? speed : 1.0f;
    gcfg.sid = sid >= 0 ? sid : 3;

    const SherpaGenAudio *audio = g_gen_cfg(g_tts, text, &gcfg, NULL, NULL);
    if (!audio || !audio->samples || audio->n <= 0) {
        if (audio) g_free_audio(audio);
        set_err("synthesis returned empty audio");
        return 0;
    }
    size_t bytes = (size_t)audio->n * sizeof(float);
    float *copy = (float *)malloc(bytes);
    if (!copy) {
        g_free_audio(audio);
        set_err("out of memory");
        return 0;
    }
    memcpy(copy, audio->samples, bytes);
    *out_samples = copy;
    *out_len = audio->n;
    *out_sr = audio->sample_rate > 0 ? audio->sample_rate : g_sr;
    g_free_audio(audio);
    return 1;
}

static float *g_last_samples = NULL;
static int32_t g_last_len = 0;
static int32_t g_last_sr = 24000;

int32_t tc_sherpa_synth_len(const char *text, int32_t sid, float speed) {
    if (g_last_samples) {
        free(g_last_samples);
        g_last_samples = NULL;
        g_last_len = 0;
    }
    if (!g_tts || !text) {
        return 0;
    }
    int32_t len = 0, sr = g_sr;
    float *buf = NULL;
    if (!tc_sherpa_synth(text, sid, speed, &buf, &len, &sr) || !buf || len <= 0) {
        return 0;
    }
    g_last_samples = buf;
    g_last_len = len;
    g_last_sr = sr;
    return len;
}

int32_t tc_sherpa_take_samples(float *dst, int32_t dst_cap, int32_t *out_sr) {
    if (out_sr) *out_sr = g_last_sr;
    if (!g_last_samples || g_last_len <= 0 || !dst || dst_cap <= 0) {
        return 0;
    }
    int32_t n = g_last_len < dst_cap ? g_last_len : dst_cap;
    memcpy(dst, g_last_samples, (size_t)n * sizeof(float));
    free(g_last_samples);
    g_last_samples = NULL;
    g_last_len = 0;
    return n;
}

void tc_sherpa_free_buf(float *buf) {
    if (buf) free(buf);
}

const char *tc_sherpa_last_error(void) {
    return g_err;
}

void tc_sherpa_shutdown(void) {
    if (g_tts && g_destroy) {
        g_destroy(g_tts);
        g_tts = NULL;
    }
}

int32_t tc_prefer_x11_on_wsl(void) {
#ifdef _WIN32
    return 0;
#else
    const char *allow = getenv("TC_ALLOW_WAYLAND");
    if (allow && allow[0] != '\0' && strcmp(allow, "0") != 0) {
        return 0;
    }
    const char *wsl_distro = getenv("WSL_DISTRO_NAME");
    const char *wsl_interop = getenv("WSL_INTEROP");
    if ((!wsl_distro || wsl_distro[0] == '\0') && (!wsl_interop || wsl_interop[0] == '\0')) {
        return 0;
    }
    const char *display = getenv("DISPLAY");
    const char *wayland = getenv("WAYLAND_DISPLAY");
    if (!display || display[0] == '\0' || !wayland || wayland[0] == '\0') {
        return 0;
    }
    unsetenv("WAYLAND_DISPLAY");
    return 1;
#endif
}

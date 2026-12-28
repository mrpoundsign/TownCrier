// Dual-OS optional offline sherpa-onnx Multi-Family TTS + Silero VAD + OfflineWhisper C bridge
// using dlopen() / LoadLibraryA().
// Supports concurrent Kokoro, Supertonic, Kitten Mini, Kitten Nano, and Piper engines in a
// dedicated multi-family slot table (slot 0 = Kokoro, also backing legacy single-engine wrappers).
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

// Multi-family TTS slot table:
//   slot 0 = kokoro (and kokoro_intl; also backs legacy slot-0 wrappers)
//   slot 1 = supertonic
//   slot 2 = kitten_mini
//   slot 3 = kitten_nano
//   slot 4 = piper
#define TC_TTS_SLOT_KOKORO      0
#define TC_TTS_SLOT_SUPERTONIC  1
#define TC_TTS_SLOT_KITTEN_MINI 2
#define TC_TTS_SLOT_KITTEN_NANO 3
#define TC_TTS_SLOT_PIPER       4
#define TC_TTS_MAX_SLOTS        5

typedef struct {
    int used;
    char family[32];
    const void *tts;
    int32_t sr;
    char provider[64];
    float *last_samples;
    int32_t last_len;
    int32_t last_sr;
} tc_tts_slot_t;

static tc_dl_t g_ort_dl = NULL;
static tc_dl_t g_sherpa_dl = NULL;
static tc_tts_slot_t g_tts_slots[TC_TTS_MAX_SLOTS];
static int32_t g_legacy_slot = TC_TTS_SLOT_KOKORO;

static fn_create_t g_create = NULL;
static fn_destroy_t g_destroy = NULL;
static fn_sr_t g_get_sr = NULL;
static fn_gen_cfg_t g_gen_cfg = NULL;
static fn_free_audio_t g_free_audio = NULL;
static char g_err[256] = "not initialized";

// VAD + OfflineWhisper C API function pointers (resolved from same sherpa-onnx-c-api lib)
typedef struct {
    const char *model;
    float threshold;
    float min_silence_duration;
    float min_speech_duration;
    int32_t window_size;
    float max_speech_duration;
} SherpaSileroVadCfg;

typedef struct {
    const char *model;
    float threshold;
    float min_silence_duration;
    float min_speech_duration;
    int32_t window_size;
    float max_speech_duration;
} SherpaTenVadCfg;

typedef struct {
    SherpaSileroVadCfg silero_vad;
    int32_t sample_rate;
    int32_t num_threads;
    const char *provider;
    int32_t debug;
    SherpaTenVadCfg ten_vad;
} SherpaVadModelCfg;

typedef struct {
    int32_t start;
    float *samples;
    int32_t n;
} SherpaSpeechSeg;

typedef const void *(*fn_vad_create_t)(const SherpaVadModelCfg *, float);
typedef void (*fn_vad_destroy_t)(const void *);
typedef void (*fn_vad_accept_t)(const void *, const float *, int32_t);
typedef int32_t (*fn_vad_empty_t)(const void *);
typedef int32_t (*fn_vad_detected_t)(const void *);
typedef const SherpaSpeechSeg *(*fn_vad_front_t)(const void *);
typedef void (*fn_vad_pop_t)(const void *);
typedef void (*fn_vad_clear_t)(const void *);
typedef void (*fn_vad_flush_t)(const void *);
typedef void (*fn_vad_reset_t)(const void *);
typedef void (*fn_vad_free_seg_t)(const SherpaSpeechSeg *);

typedef const void *(*fn_rec_create_t)(const void *);
typedef void (*fn_rec_destroy_t)(const void *);
typedef const void *(*fn_stream_create_t)(const void *);
typedef void (*fn_stream_destroy_t)(const void *);
typedef void (*fn_stream_accept_t)(const void *, int32_t, const float *, int32_t);
typedef void (*fn_rec_decode_t)(const void *, const void *);
typedef const char *const *(*fn_rec_result_t)(const void *);
typedef void (*fn_rec_free_result_t)(const void *);

static const void *g_vad = NULL;
static float *g_last_vad_seg = NULL;
static int32_t g_last_vad_len = 0;
static int32_t g_last_vad_start = 0;
static fn_vad_create_t g_vad_create = NULL;
static fn_vad_destroy_t g_vad_destroy = NULL;
static fn_vad_accept_t g_vad_accept = NULL;
static fn_vad_empty_t g_vad_empty = NULL;
static fn_vad_detected_t g_vad_detected = NULL;
static fn_vad_front_t g_vad_front = NULL;
static fn_vad_pop_t g_vad_pop = NULL;
static fn_vad_clear_t g_vad_clear = NULL;
static fn_vad_flush_t g_vad_flush = NULL;
static fn_vad_reset_t g_vad_reset = NULL;
static fn_vad_free_seg_t g_vad_free_seg = NULL;

static const void *g_stt = NULL;
static fn_rec_create_t g_rec_create = NULL;
static fn_rec_destroy_t g_rec_destroy = NULL;
static fn_stream_create_t g_stream_create = NULL;
static fn_stream_destroy_t g_stream_destroy = NULL;
static fn_stream_accept_t g_stream_accept = NULL;
static fn_rec_decode_t g_rec_decode = NULL;
static fn_rec_result_t g_rec_result = NULL;
static fn_rec_free_result_t g_rec_free_result = NULL;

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

int32_t tc_sherpa_family_slot(const char *family_in) {
    if (!family_in || !family_in[0]) return TC_TTS_SLOT_KOKORO;
    if (strcmp(family_in, "kokoro") == 0 || strcmp(family_in, "kokoro_intl") == 0) {
        return TC_TTS_SLOT_KOKORO;
    }
    if (strcmp(family_in, "supertonic") == 0) return TC_TTS_SLOT_SUPERTONIC;
    if (strcmp(family_in, "kitten_mini") == 0 || strcmp(family_in, "kitten") == 0) {
        return TC_TTS_SLOT_KITTEN_MINI;
    }
    if (strcmp(family_in, "kitten_nano") == 0) return TC_TTS_SLOT_KITTEN_NANO;
    if (strcmp(family_in, "piper") == 0) return TC_TTS_SLOT_PIPER;
    return -1;
}

static const char *canonical_family_for_slot(int32_t slot) {
    switch (slot) {
        case TC_TTS_SLOT_KOKORO: return "kokoro";
        case TC_TTS_SLOT_SUPERTONIC: return "supertonic";
        case TC_TTS_SLOT_KITTEN_MINI: return "kitten_mini";
        case TC_TTS_SLOT_KITTEN_NANO: return "kitten_nano";
        case TC_TTS_SLOT_PIPER: return "piper";
        default: return "kokoro";
    }
}

static int32_t active_legacy_slot_locked(void) {
    if (g_tts_slots[TC_TTS_SLOT_KOKORO].used && g_tts_slots[TC_TTS_SLOT_KOKORO].tts) {
        return TC_TTS_SLOT_KOKORO;
    }
    if (g_legacy_slot >= 0 && g_legacy_slot < TC_TTS_MAX_SLOTS &&
        g_tts_slots[g_legacy_slot].used && g_tts_slots[g_legacy_slot].tts) {
        return g_legacy_slot;
    }
    for (int32_t i = 0; i < TC_TTS_MAX_SLOTS; i++) {
        if (g_tts_slots[i].used && g_tts_slots[i].tts) return i;
    }
    return TC_TTS_SLOT_KOKORO;
}

static void destroy_slot_locked(int32_t slot) {
    if (slot < 0 || slot >= TC_TTS_MAX_SLOTS) return;
    tc_tts_slot_t *s = &g_tts_slots[slot];
    if (s->tts && g_destroy) {
        g_destroy(s->tts);
    }
    if (s->last_samples) {
        free(s->last_samples);
    }
    memset(s, 0, sizeof(*s));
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
    // Resolve optional VAD & OfflineWhisper symbols (best-effort)
    g_vad_create = (fn_vad_create_t)tc_sym(g_sherpa_dl, "SherpaOnnxCreateVoiceActivityDetector");
    g_vad_destroy = (fn_vad_destroy_t)tc_sym(g_sherpa_dl, "SherpaOnnxDestroyVoiceActivityDetector");
    g_vad_accept = (fn_vad_accept_t)tc_sym(g_sherpa_dl, "SherpaOnnxVoiceActivityDetectorAcceptWaveform");
    g_vad_empty = (fn_vad_empty_t)tc_sym(g_sherpa_dl, "SherpaOnnxVoiceActivityDetectorEmpty");
    g_vad_detected = (fn_vad_detected_t)tc_sym(g_sherpa_dl, "SherpaOnnxVoiceActivityDetectorDetected");
    g_vad_front = (fn_vad_front_t)tc_sym(g_sherpa_dl, "SherpaOnnxVoiceActivityDetectorFront");
    g_vad_pop = (fn_vad_pop_t)tc_sym(g_sherpa_dl, "SherpaOnnxVoiceActivityDetectorPop");
    g_vad_clear = (fn_vad_clear_t)tc_sym(g_sherpa_dl, "SherpaOnnxVoiceActivityDetectorClear");
    g_vad_flush = (fn_vad_flush_t)tc_sym(g_sherpa_dl, "SherpaOnnxVoiceActivityDetectorFlush");
    g_vad_reset = (fn_vad_reset_t)tc_sym(g_sherpa_dl, "SherpaOnnxVoiceActivityDetectorReset");
    g_vad_free_seg = (fn_vad_free_seg_t)tc_sym(g_sherpa_dl, "SherpaOnnxDestroySpeechSegment");

    g_rec_create = (fn_rec_create_t)tc_sym(g_sherpa_dl, "SherpaOnnxCreateOfflineRecognizer");
    g_rec_destroy = (fn_rec_destroy_t)tc_sym(g_sherpa_dl, "SherpaOnnxDestroyOfflineRecognizer");
    g_stream_create = (fn_stream_create_t)tc_sym(g_sherpa_dl, "SherpaOnnxCreateOfflineStream");
    g_stream_destroy = (fn_stream_destroy_t)tc_sym(g_sherpa_dl, "SherpaOnnxDestroyOfflineStream");
    g_stream_accept = (fn_stream_accept_t)tc_sym(g_sherpa_dl, "SherpaOnnxAcceptWaveformOffline");
    g_rec_decode = (fn_rec_decode_t)tc_sym(g_sherpa_dl, "SherpaOnnxDecodeOfflineStream");
    g_rec_result = (fn_rec_result_t)tc_sym(g_sherpa_dl, "SherpaOnnxGetOfflineStreamResult");
    g_rec_free_result = (fn_rec_free_result_t)tc_sym(g_sherpa_dl, "SherpaOnnxDestroyOfflineRecognizerResult");
    return 1;
}

static int ensure_sherpa_loaded(void) {
    if (g_sherpa_dl) return 1;
    const char *env_lib = getenv("SHERPA_ONNX_LIB_DIR");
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
    return try_load_libs(env_lib) || try_load_libs(exe_dir) || try_load_libs(".") || try_load_libs(local_dir);
#else
    const char *home = getenv("HOME");
    char go_mod_lib[1024];
    go_mod_lib[0] = '\0';
    if (home && home[0]) {
        snprintf(go_mod_lib, sizeof(go_mod_lib),
            "%s/go/pkg/mod/github.com/k2-fsa/sherpa-onnx-go-linux@v1.13.8/lib/x86_64-unknown-linux-gnu",
            home);
    }
    return try_load_libs(env_lib) || try_load_libs("./lib") || try_load_libs("/usr/local/lib") || try_load_libs(go_mod_lib);
#endif
}

static int find_family_dir_single(const char *subdir, char *out_dir, size_t cap) {
    const char *env_dir = getenv("TOWNCRIER_MODELS_DIR");
    char cand[1024];

    if (env_dir && env_dir[0]) {
        snprintf(cand, sizeof(cand), "%s%c%s", env_dir, PATH_SEP, subdir);
        if (dir_exists(cand)) { snprintf(out_dir, cap, "%s", cand); return 1; }
    }
#ifdef _WIN32
    const char *local_app = getenv("LOCALAPPDATA");
    if (local_app && local_app[0]) {
        snprintf(cand, sizeof(cand), "%s\\com.github.mrpoundsign.towncrier\\models\\%s", local_app, subdir);
        if (dir_exists(cand)) { snprintf(out_dir, cap, "%s", cand); return 1; }
    }
    snprintf(cand, sizeof(cand), ".\\models\\%s", subdir);
    if (dir_exists(cand)) { snprintf(out_dir, cap, "%s", cand); return 1; }
#else
    const char *home = getenv("HOME");
    if (home && home[0]) {
        snprintf(cand, sizeof(cand), "%s/.cache/com.github.mrpoundsign.towncrier/models/%s", home, subdir);
        if (dir_exists(cand)) { snprintf(out_dir, cap, "%s", cand); return 1; }
        snprintf(cand, sizeof(cand), "%s/.local/share/towncrier/models/%s", home, subdir);
        if (dir_exists(cand)) { snprintf(out_dir, cap, "%s", cand); return 1; }
    }
    snprintf(cand, sizeof(cand), "/mnt/c/Users/mrpou/AppData/Local/com.github.mrpoundsign.towncrier/models/%s", subdir);
    if (dir_exists(cand)) { snprintf(out_dir, cap, "%s", cand); return 1; }
#endif
    return 0;
}

// Checks Go canonical model subdir first (e.g. "supertonic-en"), with fallback to legacy Blood subdir ("supertonic").
static int find_family_dir(const char *canonical_sub, const char *legacy_sub, char *out_dir, size_t cap) {
    if (canonical_sub && canonical_sub[0] && find_family_dir_single(canonical_sub, out_dir, cap)) {
        return 1;
    }
    if (legacy_sub && legacy_sub[0] && find_family_dir_single(legacy_sub, out_dir, cap)) {
        return 1;
    }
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

int32_t tc_sherpa_init_family(const char *family_in, int32_t num_threads) {
    mu_lock();
    int32_t slot = tc_sherpa_family_slot(family_in);
    if (slot < 0) slot = TC_TTS_SLOT_KOKORO;
    const char *fam = canonical_family_for_slot(slot);

    // Already loaded in this slot — keep all other loaded families intact!
    if (g_tts_slots[slot].used && g_tts_slots[slot].tts) {
        g_legacy_slot = slot;
        mu_unlock();
        return 1;
    }
    if (num_threads <= 0) num_threads = 4;

    if (!ensure_sherpa_loaded()) {
        if (strcmp(g_err, "not initialized") == 0) {
            set_err("sherpa-onnx-c-api library not found");
        }
        mu_unlock();
        return 0;
    }

    char model_dir[1024];
    char provider[64];
    snprintf(provider, sizeof(provider), "CPU");

    SherpaOfflineTtsCfg cfg;
    memset(&cfg, 0, sizeof(cfg));
    cfg.model.num_threads = num_threads;
    cfg.model.debug = 0;
    cfg.model.provider = "cpu";
    cfg.max_num_sentences = 1;
    cfg.silence_scale = 0.2f;

    const void *engine = NULL;

    if (slot == TC_TTS_SLOT_SUPERTONIC) {
        if (!find_family_dir("supertonic-en", "supertonic", model_dir, sizeof(model_dir))) {
            set_err("supertonic-en model dir not found"); mu_unlock(); return 0;
        }
        char dp[1280], te[1280], ve[1280], vo[1280], tj[1280], ui[1280], vs[1280];
        snprintf(dp, sizeof(dp), "%s%cduration_predictor.int8.onnx", model_dir, PATH_SEP);
        snprintf(te, sizeof(te), "%s%ctext_encoder.int8.onnx", model_dir, PATH_SEP);
        snprintf(ve, sizeof(ve), "%s%cvector_estimator.int8.onnx", model_dir, PATH_SEP);
        snprintf(vo, sizeof(vo), "%s%cvocoder.int8.onnx", model_dir, PATH_SEP);
        snprintf(tj, sizeof(tj), "%s%ctts.json", model_dir, PATH_SEP);
        snprintf(ui, sizeof(ui), "%s%cunicode_indexer.bin", model_dir, PATH_SEP);
        snprintf(vs, sizeof(vs), "%s%cvoice.blended.bin", model_dir, PATH_SEP);
        if (!file_exists(vs)) {
            snprintf(vs, sizeof(vs), "%s%cvoice.bin", model_dir, PATH_SEP);
        }
        cfg.model.supertonic.duration_predictor = dp;
        cfg.model.supertonic.text_encoder = te;
        cfg.model.supertonic.vector_estimator = ve;
        cfg.model.supertonic.vocoder = vo;
        cfg.model.supertonic.tts_json = tj;
        cfg.model.supertonic.unicode_indexer = ui;
        cfg.model.supertonic.voice_style = vs;
        engine = g_create(&cfg);
    } else if (slot == TC_TTS_SLOT_KITTEN_MINI || slot == TC_TTS_SLOT_KITTEN_NANO) {
        const char *csub = (slot == TC_TTS_SLOT_KITTEN_NANO) ? "kitten-nano-en" : "kitten-mini-en";
        const char *lsub = (slot == TC_TTS_SLOT_KITTEN_NANO) ? "kitten-nano" : "kitten-mini";
        if (!find_family_dir(csub, lsub, model_dir, sizeof(model_dir))) {
            set_err("kitten model dir not found"); mu_unlock(); return 0;
        }
        char km[1280], kv[1280], kt[1280], kd[1280];
        snprintf(km, sizeof(km), "%s%cmodel.int8.onnx", model_dir, PATH_SEP);
        if (!file_exists(km)) snprintf(km, sizeof(km), "%s%cmodel.fp16.onnx", model_dir, PATH_SEP);
        if (!file_exists(km)) snprintf(km, sizeof(km), "%s%cmodel.onnx", model_dir, PATH_SEP);
        snprintf(kv, sizeof(kv), "%s%cvoices.bin", model_dir, PATH_SEP);
        snprintf(kt, sizeof(kt), "%s%ctokens.txt", model_dir, PATH_SEP);
        snprintf(kd, sizeof(kd), "%s%cespeak-ng-data", model_dir, PATH_SEP);
        cfg.model.kitten.model = km;
        cfg.model.kitten.voices = kv;
        cfg.model.kitten.tokens = kt;
        cfg.model.kitten.data_dir = kd;
        cfg.model.kitten.length_scale = 1.0f;
        engine = g_create(&cfg);
    } else if (slot == TC_TTS_SLOT_PIPER) {
        if (!find_family_dir("piper-libritts-en", "piper", model_dir, sizeof(model_dir))) {
            set_err("piper-libritts-en model dir not found"); mu_unlock(); return 0;
        }
        char pm[1280], pt[1280], pd[1280];
        snprintf(pm, sizeof(pm), "%s%cen_US-libritts-high.onnx", model_dir, PATH_SEP);
        snprintf(pt, sizeof(pt), "%s%ctokens.txt", model_dir, PATH_SEP);
        snprintf(pd, sizeof(pd), "%s%cespeak-ng-data", model_dir, PATH_SEP);
        cfg.model.vits.model = pm;
        cfg.model.vits.tokens = pt;
        cfg.model.vits.data_dir = pd;
        cfg.model.vits.noise_scale = 0.667f;
        cfg.model.vits.noise_scale_w = 0.8f;
        cfg.model.vits.length_scale = 1.0f;
        engine = g_create(&cfg);
    } else {
        if (!find_family_dir("kokoro-en", NULL, model_dir, sizeof(model_dir))) {
            set_err("kokoro-en model directory not found"); mu_unlock(); return 0;
        }
        char fp32_path[1280], int8_path[1280], voices_path[1280], tokens_path[1280], data_dir[1280], lexicon_path[1280];
        snprintf(fp32_path, sizeof(fp32_path), "%s%cmodel.onnx", model_dir, PATH_SEP);
        snprintf(int8_path, sizeof(int8_path), "%s%cmodel.int8.onnx", model_dir, PATH_SEP);
        snprintf(voices_path, sizeof(voices_path), "%s%cvoices.bin", model_dir, PATH_SEP);
        snprintf(tokens_path, sizeof(tokens_path), "%s%ctokens.txt", model_dir, PATH_SEP);
        snprintf(data_dir, sizeof(data_dir), "%s%cespeak-ng-data", model_dir, PATH_SEP);
        snprintf(lexicon_path, sizeof(lexicon_path), "%s%clexicon-us-en.txt", model_dir, PATH_SEP);
        if ((!file_exists(fp32_path) && !file_exists(int8_path)) || !file_exists(voices_path) || !file_exists(tokens_path)) {
            set_err("kokoro-en missing model/voices.bin/tokens.txt"); mu_unlock(); return 0;
        }
#ifdef _WIN32
        if (g_has_dml && file_exists(fp32_path)) {
            engine = create_kokoro(fp32_path, voices_path, tokens_path, data_dir, lexicon_path, num_threads, "dml");
            if (engine) snprintf(provider, sizeof(provider), "DirectML");
        }
#endif
        if (!engine) {
            const char *cpu_model = file_exists(int8_path) ? int8_path : fp32_path;
            engine = create_kokoro(cpu_model, voices_path, tokens_path, data_dir, lexicon_path, num_threads, "cpu");
            if (engine) snprintf(provider, sizeof(provider), "CPU");
        }
    }

    if (!engine) {
        set_err("SherpaOnnxCreateOfflineTts failed");
        mu_unlock();
        return 0;
    }

    tc_tts_slot_t *s = &g_tts_slots[slot];
    s->used = 1;
    snprintf(s->family, sizeof(s->family), "%s", fam);
    s->tts = engine;
    s->sr = g_get_sr(engine);
    if (s->sr <= 0) s->sr = 24000;
    snprintf(s->provider, sizeof(s->provider), "%s", provider);
    g_legacy_slot = slot;
    set_err("ok");
    mu_unlock();
    return 1;
}

int32_t tc_sherpa_init(int32_t num_threads) {
    return tc_sherpa_init_family("kokoro", num_threads);
}

int32_t tc_sherpa_is_family_ready(const char *family_in) {
    mu_lock();
    int32_t slot = tc_sherpa_family_slot(family_in);
    int32_t ready = (slot >= 0 && slot < TC_TTS_MAX_SLOTS && g_tts_slots[slot].used && g_tts_slots[slot].tts) ? 1 : 0;
    mu_unlock();
    return ready;
}

int32_t tc_sherpa_family_sample_rate(const char *family_in) {
    mu_lock();
    int32_t slot = tc_sherpa_family_slot(family_in);
    int32_t sr = 24000;
    if (slot >= 0 && slot < TC_TTS_MAX_SLOTS && g_tts_slots[slot].used && g_tts_slots[slot].sr > 0) {
        sr = g_tts_slots[slot].sr;
    }
    mu_unlock();
    return sr;
}

int32_t tc_sherpa_family_provider(const char *family_in, uint8_t *dst, int32_t cap) {
    if (!dst || cap <= 0) return 0;
    mu_lock();
    int32_t slot = tc_sherpa_family_slot(family_in);
    const char *prov = "CPU";
    if (slot >= 0 && slot < TC_TTS_MAX_SLOTS && g_tts_slots[slot].used && g_tts_slots[slot].provider[0]) {
        prov = g_tts_slots[slot].provider;
    }
    int32_t len = (int32_t)strlen(prov);
    if (len > cap) len = cap;
    memcpy(dst, prov, (size_t)len);
    mu_unlock();
    return len;
}

int32_t tc_sherpa_unload_family(const char *family_in) {
    mu_lock();
    int32_t slot = tc_sherpa_family_slot(family_in);
    if (slot < 0 || slot >= TC_TTS_MAX_SLOTS) {
        mu_unlock();
        return 0;
    }
    destroy_slot_locked(slot);
    mu_unlock();
    return 1;
}

int32_t tc_sherpa_loaded_family_mask(void) {
    mu_lock();
    int32_t mask = 0;
    for (int32_t i = 0; i < TC_TTS_MAX_SLOTS; i++) {
        if (g_tts_slots[i].used && g_tts_slots[i].tts) {
            mask |= (1 << i);
        }
    }
    mu_unlock();
    return mask;
}

int32_t tc_sherpa_provider(uint8_t *dst, int32_t cap) {
    if (!dst || cap <= 0) return 0;
    mu_lock();
    int32_t slot = active_legacy_slot_locked();
    const char *prov = (g_tts_slots[slot].used && g_tts_slots[slot].provider[0]) ? g_tts_slots[slot].provider : "CPU";
    int32_t len = (int32_t)strlen(prov);
    if (len > cap) len = cap;
    memcpy(dst, prov, (size_t)len);
    mu_unlock();
    return len;
}

int32_t tc_sherpa_is_ready(void) {
    mu_lock();
    int32_t ready = 0;
    for (int32_t i = 0; i < TC_TTS_MAX_SLOTS; i++) {
        if (g_tts_slots[i].used && g_tts_slots[i].tts) {
            ready = 1;
            break;
        }
    }
    mu_unlock();
    return ready;
}

int32_t tc_sherpa_sample_rate(void) {
    mu_lock();
    int32_t slot = active_legacy_slot_locked();
    int32_t sr = (g_tts_slots[slot].used && g_tts_slots[slot].sr > 0) ? g_tts_slots[slot].sr : 24000;
    mu_unlock();
    return sr;
}

static int32_t synth_slot_locked(int32_t slot, const char *text, int32_t sid, float speed, float **out_samples, int32_t *out_len, int32_t *out_sr) {
    if (slot < 0 || slot >= TC_TTS_MAX_SLOTS || !g_tts_slots[slot].used || !g_tts_slots[slot].tts ||
        !text || !out_samples || !out_len || !out_sr) {
        return 0;
    }
    tc_tts_slot_t *s = &g_tts_slots[slot];
    *out_samples = NULL;
    *out_len = 0;
    *out_sr = s->sr > 0 ? s->sr : 24000;

    SherpaGenCfg gcfg;
    memset(&gcfg, 0, sizeof(gcfg));
    gcfg.silence_scale = 0.2f;
    gcfg.speed = speed > 0.1f ? speed : 1.0f;
    gcfg.sid = sid >= 0 ? sid : 0;

    const SherpaGenAudio *audio = g_gen_cfg(s->tts, text, &gcfg, NULL, NULL);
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
    *out_sr = audio->sample_rate > 0 ? audio->sample_rate : *out_sr;
    g_free_audio(audio);
    return 1;
}

int32_t tc_sherpa_synth(const char *text, int32_t sid, float speed, float **out_samples, int32_t *out_len, int32_t *out_sr) {
    mu_lock();
    int32_t slot = active_legacy_slot_locked();
    int32_t ok = synth_slot_locked(slot, text, sid, speed, out_samples, out_len, out_sr);
    mu_unlock();
    return ok;
}

int32_t tc_sherpa_synth_family_len(const char *family_in, const char *text, int32_t sid, float speed) {
    mu_lock();
    int32_t slot = tc_sherpa_family_slot(family_in);
    if (slot < 0 || slot >= TC_TTS_MAX_SLOTS || !g_tts_slots[slot].used || !g_tts_slots[slot].tts) {
        mu_unlock();
        return 0;
    }
    tc_tts_slot_t *s = &g_tts_slots[slot];
    if (s->last_samples) {
        free(s->last_samples);
        s->last_samples = NULL;
        s->last_len = 0;
    }
    int32_t len = 0, sr = s->sr > 0 ? s->sr : 24000;
    float *buf = NULL;
    if (!synth_slot_locked(slot, text, sid, speed, &buf, &len, &sr) || !buf || len <= 0) {
        mu_unlock();
        return 0;
    }
    s->last_samples = buf;
    s->last_len = len;
    s->last_sr = sr;
    mu_unlock();
    return len;
}

int32_t tc_sherpa_take_family_samples(const char *family_in, float *dst, int32_t dst_cap, int32_t *out_sr) {
    mu_lock();
    int32_t slot = tc_sherpa_family_slot(family_in);
    if (slot < 0 || slot >= TC_TTS_MAX_SLOTS) {
        if (out_sr) *out_sr = 24000;
        mu_unlock();
        return 0;
    }
    tc_tts_slot_t *s = &g_tts_slots[slot];
    if (out_sr) *out_sr = s->last_sr > 0 ? s->last_sr : 24000;
    if (!s->last_samples || s->last_len <= 0 || !dst || dst_cap <= 0) {
        mu_unlock();
        return 0;
    }
    int32_t n = s->last_len < dst_cap ? s->last_len : dst_cap;
    memcpy(dst, s->last_samples, (size_t)n * sizeof(float));
    free(s->last_samples);
    s->last_samples = NULL;
    s->last_len = 0;
    mu_unlock();
    return n;
}

int32_t tc_sherpa_synth_len(const char *text, int32_t sid, float speed) {
    mu_lock();
    int32_t slot = active_legacy_slot_locked();
    const char *fam = canonical_family_for_slot(slot);
    mu_unlock();
    return tc_sherpa_synth_family_len(fam, text, sid, speed);
}

int32_t tc_sherpa_take_samples(float *dst, int32_t dst_cap, int32_t *out_sr) {
    mu_lock();
    int32_t slot = active_legacy_slot_locked();
    const char *fam = canonical_family_for_slot(slot);
    mu_unlock();
    return tc_sherpa_take_family_samples(fam, dst, dst_cap, out_sr);
}

void tc_sherpa_free_buf(float *buf) {
    if (buf) free(buf);
}

const char *tc_sherpa_last_error(void) {
    return g_err;
}

void tc_sherpa_shutdown(void) {
    mu_lock();
    for (int32_t i = 0; i < TC_TTS_MAX_SLOTS; i++) {
        destroy_slot_locked(i);
    }
    g_legacy_slot = TC_TTS_SLOT_KOKORO;
    mu_unlock();
}

// =========================================================================
// Silero VAD & OfflineWhisper ONNX CPU (verified v1.13.8 C ABI offsets)
// =========================================================================

int32_t tc_sherpa_vad_init(
    const char *model_path, float threshold,
    float min_silence_s, float min_speech_s, float max_speech_s,
    int32_t sample_rate, int32_t num_threads
) {
    mu_lock();
    if (!model_path || !file_exists(model_path)) { mu_unlock(); return 0; }
    if (!ensure_sherpa_loaded() || !g_vad_create || !g_vad_destroy || !g_vad_accept ||
        !g_vad_empty || !g_vad_front || !g_vad_pop || !g_vad_free_seg) {
        mu_unlock();
        return 0;
    }
    if (g_last_vad_seg) { free(g_last_vad_seg); g_last_vad_seg = NULL; g_last_vad_len = 0; }
    g_last_vad_start = 0;
    if (g_vad) { g_vad_destroy(g_vad); g_vad = NULL; }
    SherpaVadModelCfg cfg;
    memset(&cfg, 0, sizeof(cfg));
    cfg.silero_vad.model = model_path;
    cfg.silero_vad.threshold = threshold > 0.05f ? threshold : 0.45f;
    cfg.silero_vad.min_silence_duration = min_silence_s > 0.1f ? min_silence_s : 0.45f;
    cfg.silero_vad.min_speech_duration = min_speech_s > 0.05f ? min_speech_s : 0.15f;
    cfg.silero_vad.window_size = 512;
    cfg.silero_vad.max_speech_duration = max_speech_s > 1.0f ? max_speech_s : 12.0f;
    cfg.sample_rate = sample_rate > 0 ? sample_rate : 16000;
    cfg.num_threads = num_threads > 0 ? num_threads : 1;
    cfg.provider = "cpu";
    cfg.debug = 0;
    float buf_sec = cfg.silero_vad.max_speech_duration * 2.5f;
    if (buf_sec < 30.0f) buf_sec = 30.0f;
    g_vad = g_vad_create(&cfg, buf_sec);
    mu_unlock();
    return g_vad ? 1 : 0;
}

int32_t tc_sherpa_vad_accept(const float *samples, int32_t n) {
    if (!g_vad || !g_vad_accept || !samples || n <= 0) return 0;
    g_vad_accept(g_vad, samples, n);
    return 1;
}

int32_t tc_sherpa_vad_is_speech(void) {
    if (!g_vad || !g_vad_detected) return 0;
    return g_vad_detected(g_vad) ? 1 : 0;
}

int32_t tc_sherpa_vad_pop_len(void) {
    if (g_last_vad_seg) { free(g_last_vad_seg); g_last_vad_seg = NULL; g_last_vad_len = 0; }
    g_last_vad_start = 0;
    if (!g_vad || !g_vad_empty || !g_vad_front || !g_vad_pop || !g_vad_free_seg) return 0;
    if (g_vad_empty(g_vad)) return 0;
    const SherpaSpeechSeg *seg = g_vad_front(g_vad);
    if (!seg || !seg->samples || seg->n <= 0) {
        if (seg) g_vad_free_seg(seg);
        g_vad_pop(g_vad);
        return 0;
    }
    float *copy = (float *)malloc((size_t)seg->n * sizeof(float));
    if (!copy) {
        g_vad_free_seg(seg);
        g_vad_pop(g_vad);
        return 0;
    }
    memcpy(copy, seg->samples, (size_t)seg->n * sizeof(float));
    g_last_vad_seg = copy;
    g_last_vad_len = seg->n;
    g_last_vad_start = seg->start;
    g_vad_free_seg(seg);
    g_vad_pop(g_vad);
    return g_last_vad_len;
}

int32_t tc_sherpa_vad_last_start(void) {
    return g_last_vad_start;
}

int32_t tc_sherpa_vad_take(float *dst, int32_t cap) {
    if (!g_last_vad_seg || g_last_vad_len <= 0 || !dst || cap <= 0) return 0;
    int32_t n = g_last_vad_len < cap ? g_last_vad_len : cap;
    memcpy(dst, g_last_vad_seg, (size_t)n * sizeof(float));
    free(g_last_vad_seg);
    g_last_vad_seg = NULL;
    g_last_vad_len = 0;
    return n;
}

int32_t tc_sherpa_vad_flush(void) {
    if (g_vad && g_vad_flush) { g_vad_flush(g_vad); return 1; }
    return 0;
}

int32_t tc_sherpa_vad_reset(void) {
    if (g_last_vad_seg) { free(g_last_vad_seg); g_last_vad_seg = NULL; g_last_vad_len = 0; }
    g_last_vad_start = 0;
    if (!g_vad) return 0;
    if (g_vad_clear) g_vad_clear(g_vad);
    if (g_vad_reset) { g_vad_reset(g_vad); return 1; }
    return 0;
}

void tc_sherpa_vad_close(void) {
    mu_lock();
    if (g_last_vad_seg) { free(g_last_vad_seg); g_last_vad_seg = NULL; g_last_vad_len = 0; }
    g_last_vad_start = 0;
    if (g_vad && g_vad_destroy) { g_vad_destroy(g_vad); g_vad = NULL; }
    mu_unlock();
}

int32_t tc_sherpa_stt_init_lang(const char *enc_path, const char *dec_path, const char *tok_path, const char *lang, int32_t num_threads) {
    mu_lock();
    if (!enc_path || !dec_path || !tok_path || !file_exists(enc_path) || !file_exists(dec_path) || !file_exists(tok_path)) {
        mu_unlock(); return 0;
    }
    if (!ensure_sherpa_loaded() || !g_rec_create || !g_rec_destroy || !g_stream_create ||
        !g_stream_destroy || !g_stream_accept || !g_rec_decode || !g_rec_result || !g_rec_free_result) {
        mu_unlock(); return 0;
    }
    if (g_stt) { g_rec_destroy(g_stt); g_stt = NULL; }
    // Exact v1.13.8 SherpaOnnxOfflineRecognizerConfig layout (608 bytes) verified via offsetof()
    uint8_t cfg[608];
    memset(cfg, 0, sizeof(cfg));
    int32_t sr = 16000, fdim = 80, tail = -1, dbg = 0;
    int32_t thr = num_threads > 0 ? num_threads : 4;
    const char *lang_ptr = (lang && lang[0] && strcmp(lang, "auto") != 0) ? lang : "";
    const char *task = "transcribe";
    const char *prov = "cpu";
    const char *dec_m = "greedy_search";
    memcpy(cfg + 0, &sr, 4);
    memcpy(cfg + 4, &fdim, 4);
    memcpy(cfg + 48, &enc_path, 8);
    memcpy(cfg + 56, &dec_path, 8);
    memcpy(cfg + 64, &lang_ptr, 8);
    memcpy(cfg + 72, &task, 8);
    memcpy(cfg + 80, &tail, 4);
    memcpy(cfg + 104, &tok_path, 8);
    memcpy(cfg + 112, &thr, 4);
    memcpy(cfg + 116, &dbg, 4);
    memcpy(cfg + 120, &prov, 8);
    memcpy(cfg + 528, &dec_m, 8);
    g_stt = g_rec_create(cfg);
    mu_unlock();
    return g_stt ? 1 : 0;
}

int32_t tc_sherpa_stt_init(const char *enc_path, const char *dec_path, const char *tok_path, int32_t num_threads) {
    return tc_sherpa_stt_init_lang(enc_path, dec_path, tok_path, "", num_threads);
}

int32_t tc_sherpa_stt_is_ready(void) { return g_stt ? 1 : 0; }

int32_t tc_sherpa_stt_transcribe(
    const float *samples, int32_t n, int32_t sample_rate,
    const char *lang, uint8_t *out_text, int32_t cap
) {
    (void)lang;
    if (!g_stt || !samples || n <= 0 || !out_text || cap <= 0) return -1;
    mu_lock();
    if (!g_stt) { mu_unlock(); return -1; }
    const void *st = g_stream_create(g_stt);
    if (!st) { mu_unlock(); return -1; }
    g_stream_accept(st, sample_rate > 0 ? sample_rate : 16000, samples, n);
    g_rec_decode(g_stt, st);
    const char *const *res = g_rec_result(st);
    int32_t len = 0;
    if (res && res[0]) {
        len = (int32_t)strlen(res[0]);
        if (len >= cap) len = cap - 1;
        if (len > 0) memcpy(out_text, res[0], (size_t)len);
        out_text[len] = '\0';
    }
    if (res) g_rec_free_result(res);
    g_stream_destroy(st);
    mu_unlock();
    return len;
}

void tc_sherpa_stt_close(void) {
    mu_lock();
    if (g_stt && g_rec_destroy) { g_rec_destroy(g_stt); g_stt = NULL; }
    mu_unlock();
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

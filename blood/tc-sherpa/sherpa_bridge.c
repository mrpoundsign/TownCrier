// Optional offline sherpa-onnx Kokoro-82M C bridge using dlopen().
// Zero compile-time dependency on libsherpa-onnx-c-api.so; degrades gracefully if missing.

#define _GNU_SOURCE
#include <dlfcn.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>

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

static pthread_mutex_t g_mu = PTHREAD_MUTEX_INITIALIZER;
static void *g_ort_dl = NULL;
static void *g_sherpa_dl = NULL;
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
    struct stat st;
    return path && path[0] && stat(path, &st) == 0 && S_ISREG(st.st_mode);
}

static int dir_exists(const char *path) {
    struct stat st;
    return path && path[0] && stat(path, &st) == 0 && S_ISDIR(st.st_mode);
}

static int try_load_libs(const char *dir) {
    if (!dir || !dir[0]) return 0;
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
    g_create = (fn_create_t)dlsym(g_sherpa_dl, "SherpaOnnxCreateOfflineTts");
    g_destroy = (fn_destroy_t)dlsym(g_sherpa_dl, "SherpaOnnxDestroyOfflineTts");
    g_get_sr = (fn_sr_t)dlsym(g_sherpa_dl, "SherpaOnnxOfflineTtsSampleRate");
    g_gen_cfg = (fn_gen_cfg_t)dlsym(g_sherpa_dl, "SherpaOnnxOfflineTtsGenerateWithConfig");
    g_free_audio = (fn_free_audio_t)dlsym(g_sherpa_dl, "SherpaOnnxDestroyOfflineTtsGeneratedAudio");
    if (!g_create || !g_destroy || !g_get_sr || !g_gen_cfg || !g_free_audio) {
        set_err("missing SherpaOnnx offline TTS symbols");
        return 0;
    }
    return 1;
}

static int find_kokoro_dir(char *out_dir, size_t cap) {
    const char *env_dir = getenv("TOWNCRIER_MODELS_DIR");
    const char *home = getenv("HOME");
    char cand[1024];

    if (env_dir && env_dir[0]) {
        snprintf(cand, sizeof(cand), "%s/kokoro-en", env_dir);
        if (dir_exists(cand)) { snprintf(out_dir, cap, "%s", cand); return 1; }
    }
    if (home && home[0]) {
        snprintf(cand, sizeof(cand), "%s/.local/share/towncrier/models/kokoro-en", home);
        if (dir_exists(cand)) { snprintf(out_dir, cap, "%s", cand); return 1; }
    }
    const char *wsl_win = "/mnt/c/Users/mrpou/AppData/Local/com.github.mrpoundsign.towncrier/models/kokoro-en";
    if (dir_exists(wsl_win)) {
        snprintf(out_dir, cap, "%s", wsl_win);
        return 1;
    }
    return 0;
}

int32_t tc_sherpa_init(int32_t num_threads) {
    pthread_mutex_lock(&g_mu);
    if (g_tts) { pthread_mutex_unlock(&g_mu); return 1; }
    if (num_threads <= 0) num_threads = 4;

    const char *env_lib = getenv("SHERPA_ONNX_LIB_DIR");
    const char *home = getenv("HOME");
    char go_mod_lib[1024];
    go_mod_lib[0] = '\0';
    if (home && home[0]) {
        snprintf(go_mod_lib, sizeof(go_mod_lib),
            "%s/go/pkg/mod/github.com/k2-fsa/sherpa-onnx-go-linux@v1.13.8/lib/x86_64-unknown-linux-gnu",
            home);
    }

    int loaded = try_load_libs(env_lib) ||
                 try_load_libs("./lib") ||
                 try_load_libs("/usr/local/lib") ||
                 try_load_libs(go_mod_lib);
    if (!loaded) {
        if (strcmp(g_err, "not initialized") == 0) {
            set_err("libsherpa-onnx-c-api.so not found");
        }
        pthread_mutex_unlock(&g_mu);
        return 0;
    }

    char model_dir[1024];
    if (!find_kokoro_dir(model_dir, sizeof(model_dir))) {
        set_err("kokoro-en model directory not found");
        pthread_mutex_unlock(&g_mu);
        return 0;
    }

    char model_path[1280], voices_path[1280], tokens_path[1280], data_dir[1280], lexicon_path[1280];
    snprintf(model_path, sizeof(model_path), "%s/model.int8.onnx", model_dir);
    if (!file_exists(model_path)) {
        snprintf(model_path, sizeof(model_path), "%s/model.onnx", model_dir);
    }
    snprintf(voices_path, sizeof(voices_path), "%s/voices.bin", model_dir);
    snprintf(tokens_path, sizeof(tokens_path), "%s/tokens.txt", model_dir);
    snprintf(data_dir, sizeof(data_dir), "%s/espeak-ng-data", model_dir);
    snprintf(lexicon_path, sizeof(lexicon_path), "%s/lexicon-us-en.txt", model_dir);

    if (!file_exists(model_path) || !file_exists(voices_path) || !file_exists(tokens_path)) {
        set_err("kokoro-en missing model.onnx/voices.bin/tokens.txt");
        pthread_mutex_unlock(&g_mu);
        return 0;
    }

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
    cfg.model.provider = "cpu";
    cfg.model.debug = 0;
    cfg.max_num_sentences = 1;
    cfg.silence_scale = 0.2f;

    g_tts = g_create(&cfg);
    if (!g_tts) {
        set_err("SherpaOnnxCreateOfflineTts failed");
        pthread_mutex_unlock(&g_mu);
        return 0;
    }
    g_sr = g_get_sr(g_tts);
    if (g_sr <= 0) g_sr = 24000;
    set_err("ok");
    pthread_mutex_unlock(&g_mu);
    return 1;
}

int32_t tc_sherpa_is_ready(void) {
    return g_tts ? 1 : 0;
}

int32_t tc_sherpa_sample_rate(void) {
    return g_sr;
}

// Synthesizes mono f32 PCM into a malloc'd buffer. Caller frees with tc_sherpa_free_buf.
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

// Portable, zero-dependency C99 WebAssembly 1.0 + Sign-Ext + NonTrapping-FPToInt
// + Bulk-Memory + Table-Ops + WASI Preview1 VM designed for TownCrier's plugin ABI:
//   imports: towncrier.tc_host_call(req_ptr, req_len, resp_ptr, resp_cap) -> i32
//            wasi_snapshot_preview1.*
//   exports: _initialize, tc_abi_version() -> u64, tc_alloc(u32) -> u32,
//            tc_free(u32), tc_dispatch(req_ptr, req_len) -> u64
//
// Performance architecture:
//   - Lazy per-function pre-decoding on first call into a compact 16-byte flat IR
//     (zero per-op LEB128 decoding, zero runtime label stack, pre-resolved branch
//     targets & unwind counts, pre-validated local/global/stack bounds).
//   - Direct-threaded computed-goto dispatch under GCC/Clang with switch fallback.
//   - Register-cached pc, sp, locals, mem_base, mem_size, and fuel counters.
//   - Loop back-edge & call fuel/wall-clock metering (single compare on hot path).
//   - Instance poisoning on any trap, fuel exhaustion, timeout, or proc_exit so a
//     corrupted guest stack can never be re-entered.
//
// Cooperative host calls: when guest invokes towncrier.tc_host_call,
// tc_wasm_dispatch_step returns 1 (HOST_CALL_PENDING) so the host language
// reads guest memory, executes the RPC, supplies the i32 reply via
// tc_wasm_dispatch_host_reply, and resumes stepping with zero unsafe callbacks.

#ifndef _WIN32
#define _POSIX_C_SOURCE 200809L
#endif

#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <stdio.h>
#include <math.h>
#include <time.h>

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <bcrypt.h>
#endif

#if defined(__GNUC__) || defined(__clang__)
#ifndef TC_USE_COMPUTED_GOTO
#define TC_USE_COMPUTED_GOTO 1
#endif
#define TC_LIKELY(x)   __builtin_expect(!!(x), 1)
#define TC_UNLIKELY(x) __builtin_expect(!!(x), 0)
#else
#ifndef TC_USE_COMPUTED_GOTO
#define TC_USE_COMPUTED_GOTO 0
#endif
#define TC_LIKELY(x)   (x)
#define TC_UNLIKELY(x) (x)
#endif

#define TC_WASM_PAGE_SIZE     65536u
#define TC_WASM_MAX_HANDLES   64
#define TC_WASM_STACK_CAP     65536u
#define TC_WASM_LOCALS_CAP    131072u
#define TC_WASM_FRAMES_CAP    4096u
#define TC_WASM_LOG_CAP       16384u
#define TC_WASM_DEFAULT_FUEL  10000000000ULL
#define TC_WASM_DEADLINE_STEP 65536ULL

static const char *const TC_ERR_POISONED = "wasm instance poisoned after prior trap/timeout";

typedef struct {
    uint64_t bits;
} WVal;

static inline WVal w_i32(int32_t v) { WVal r; r.bits = (uint32_t)v; return r; }
static inline WVal w_u32(uint32_t v) { WVal r; r.bits = v; return r; }
static inline WVal w_i64(int64_t v) { WVal r; r.bits = (uint64_t)v; return r; }
static inline WVal w_u64(uint64_t v) { WVal r; r.bits = v; return r; }
static inline WVal w_f32(float v) { uint32_t u = 0; memcpy(&u, &v, 4); WVal r; r.bits = u; return r; }
static inline WVal w_f64(double v) { uint64_t u = 0; memcpy(&u, &v, 8); WVal r; r.bits = u; return r; }
static inline int32_t as_i32(WVal v) { return (int32_t)(uint32_t)v.bits; }
static inline uint32_t as_u32(WVal v) { return (uint32_t)v.bits; }
static inline int64_t as_i64(WVal v) { return (int64_t)v.bits; }
static inline uint64_t as_u64(WVal v) { return v.bits; }
static inline float as_f32(WVal v) { uint32_t u = (uint32_t)v.bits; float f = 0; memcpy(&f, &u, 4); return f; }
static inline double as_f64(WVal v) { double d = 0; memcpy(&d, &v.bits, 8); return d; }

static inline uint32_t tc_clz32(uint32_t x) {
    if (x == 0u) return 32u;
#if defined(__GNUC__) || defined(__clang__)
    return (uint32_t)__builtin_clz(x);
#else
    uint32_t n = 0u;
    if ((x & 0xFFFF0000u) == 0u) { n += 16u; x <<= 16u; }
    if ((x & 0xFF000000u) == 0u) { n += 8u;  x <<= 8u; }
    if ((x & 0xF0000000u) == 0u) { n += 4u;  x <<= 4u; }
    if ((x & 0xC0000000u) == 0u) { n += 2u;  x <<= 2u; }
    if ((x & 0x80000000u) == 0u) { n += 1u; }
    return n;
#endif
}

static inline uint32_t tc_ctz32(uint32_t x) {
    if (x == 0u) return 32u;
#if defined(__GNUC__) || defined(__clang__)
    return (uint32_t)__builtin_ctz(x);
#else
    uint32_t n = 0u;
    if ((x & 0x0000FFFFu) == 0u) { n += 16u; x >>= 16u; }
    if ((x & 0x000000FFu) == 0u) { n += 8u;  x >>= 8u; }
    if ((x & 0x0000000Fu) == 0u) { n += 4u;  x >>= 4u; }
    if ((x & 0x00000003u) == 0u) { n += 2u;  x >>= 2u; }
    if ((x & 0x00000001u) == 0u) { n += 1u; }
    return n;
#endif
}

static inline uint32_t tc_popcnt32(uint32_t x) {
#if defined(__GNUC__) || defined(__clang__)
    return (uint32_t)__builtin_popcount(x);
#else
    x = x - ((x >> 1) & 0x55555555u);
    x = (x & 0x33333333u) + ((x >> 2) & 0x33333333u);
    return (((x + (x >> 4)) & 0x0F0F0F0Fu) * 0x01010101u) >> 24;
#endif
}

static inline uint64_t tc_clz64(uint64_t x) {
    if (x == 0ULL) return 64ULL;
#if defined(__GNUC__) || defined(__clang__)
    return (uint64_t)__builtin_clzll(x);
#else
    uint32_t hi = (uint32_t)(x >> 32);
    if (hi != 0u) return (uint64_t)tc_clz32(hi);
    return 32ULL + (uint64_t)tc_clz32((uint32_t)x);
#endif
}

static inline uint64_t tc_ctz64(uint64_t x) {
    if (x == 0ULL) return 64ULL;
#if defined(__GNUC__) || defined(__clang__)
    return (uint64_t)__builtin_ctzll(x);
#else
    uint32_t lo = (uint32_t)x;
    if (lo != 0u) return (uint64_t)tc_ctz32(lo);
    return 32ULL + (uint64_t)tc_ctz32((uint32_t)(x >> 32));
#endif
}

static inline uint64_t tc_popcnt64(uint64_t x) {
#if defined(__GNUC__) || defined(__clang__)
    return (uint64_t)__builtin_popcountll(x);
#else
    return (uint64_t)tc_popcnt32((uint32_t)x) + (uint64_t)tc_popcnt32((uint32_t)(x >> 32));
#endif
}

// IEEE-754 round-to-nearest ties-to-even (independent of host rounding mode)
static inline float wasm_nearest_f32(float x) {
    if (isnan(x) || isinf(x) || x == 0.0f) return x;
    float t = truncf(x);
    float diff = fabsf(x - t);
    if (diff > 0.5f) return x > 0.0f ? t + 1.0f : t - 1.0f;
    if (diff < 0.5f) return t;
    float half_t = t * 0.5f;
    if (truncf(half_t) == half_t) return t;
    return x > 0.0f ? t + 1.0f : t - 1.0f;
}

static inline double wasm_nearest_f64(double x) {
    if (isnan(x) || isinf(x) || x == 0.0) return x;
    double t = trunc(x);
    double diff = fabs(x - t);
    if (diff > 0.5) return x > 0.0 ? t + 1.0 : t - 1.0;
    if (diff < 0.5) return t;
    double half_t = t * 0.5;
    if (trunc(half_t) == half_t) return t;
    return x > 0.0 ? t + 1.0 : t - 1.0;
}

static inline WVal wasm_f32_min(WVal va, WVal vb) {
    float a = as_f32(va), b = as_f32(vb);
    if (isnan(a) || isnan(b)) return w_u32(0x7FC00000u);
    if (a == 0.0f && b == 0.0f) return ((va.bits | vb.bits) & 0x80000000u) ? w_u32(0x80000000u) : w_u32(0u);
    return a < b ? va : vb;
}

static inline WVal wasm_f32_max(WVal va, WVal vb) {
    float a = as_f32(va), b = as_f32(vb);
    if (isnan(a) || isnan(b)) return w_u32(0x7FC00000u);
    if (a == 0.0f && b == 0.0f) return ((va.bits & vb.bits) & 0x80000000u) ? w_u32(0x80000000u) : w_u32(0u);
    return a > b ? va : vb;
}

static inline WVal wasm_f64_min(WVal va, WVal vb) {
    double a = as_f64(va), b = as_f64(vb);
    if (isnan(a) || isnan(b)) return w_u64(0x7FF8000000000000ULL);
    if (a == 0.0 && b == 0.0) return ((va.bits | vb.bits) & 0x8000000000000000ULL) ? w_u64(0x8000000000000000ULL) : w_u64(0ULL);
    return a < b ? va : vb;
}

static inline WVal wasm_f64_max(WVal va, WVal vb) {
    double a = as_f64(va), b = as_f64(vb);
    if (isnan(a) || isnan(b)) return w_u64(0x7FF8000000000000ULL);
    if (a == 0.0 && b == 0.0) return ((va.bits & vb.bits) & 0x8000000000000000ULL) ? w_u64(0x8000000000000000ULL) : w_u64(0ULL);
    return a > b ? va : vb;
}

// Unified X-macro opcode list guarantees enum, computed-goto table, and handlers stay in sync.
#define TC_WASM_OP_LIST(X) \
    X(UNREACHABLE) \
    X(JMP) \
    X(JMP_BACK) \
    X(BR_IF_ZERO) \
    X(BR_IF) \
    X(BR_IF_BACK) \
    X(BR_UNWIND) \
    X(BR_IF_UNWIND) \
    X(BR_TABLE) \
    X(RETURN) \
    X(RET_IF) \
    X(CALL) \
    X(CALL_INDIRECT) \
    X(DROP) \
    X(SELECT) \
    X(LOCAL_GET) \
    X(LOCAL_SET) \
    X(LOCAL_TEE) \
    X(GLOBAL_GET) \
    X(GLOBAL_SET) \
    X(TABLE_GET) \
    X(TABLE_SET) \
    X(LOAD_U32) \
    X(LOAD_U64) \
    X(LOAD_I8_32) \
    X(LOAD_U8_32) \
    X(LOAD_I16_32) \
    X(LOAD_U16_32) \
    X(LOAD_I8_64) \
    X(LOAD_U8_64) \
    X(LOAD_I16_64) \
    X(LOAD_U16_64) \
    X(LOAD_I32_64) \
    X(LOAD_U32_64) \
    X(STORE_1) \
    X(STORE_2) \
    X(STORE_4) \
    X(STORE_8) \
    X(MEMORY_SIZE) \
    X(MEMORY_GROW) \
    X(CONST_U64) \
    X(I32_EQZ) \
    X(I32_EQ) \
    X(I32_NE) \
    X(I32_LT_S) \
    X(I32_LT_U) \
    X(I32_GT_S) \
    X(I32_GT_U) \
    X(I32_LE_S) \
    X(I32_LE_U) \
    X(I32_GE_S) \
    X(I32_GE_U) \
    X(I64_EQZ) \
    X(I64_EQ) \
    X(I64_NE) \
    X(I64_LT_S) \
    X(I64_LT_U) \
    X(I64_GT_S) \
    X(I64_GT_U) \
    X(I64_LE_S) \
    X(I64_LE_U) \
    X(I64_GE_S) \
    X(I64_GE_U) \
    X(F32_EQ) \
    X(F32_NE) \
    X(F32_LT) \
    X(F32_GT) \
    X(F32_LE) \
    X(F32_GE) \
    X(F64_EQ) \
    X(F64_NE) \
    X(F64_LT) \
    X(F64_GT) \
    X(F64_LE) \
    X(F64_GE) \
    X(I32_CLZ) \
    X(I32_CTZ) \
    X(I32_POPCNT) \
    X(I32_ADD) \
    X(I32_SUB) \
    X(I32_MUL) \
    X(I32_DIV_S) \
    X(I32_DIV_U) \
    X(I32_REM_S) \
    X(I32_REM_U) \
    X(I32_AND) \
    X(I32_OR) \
    X(I32_XOR) \
    X(I32_SHL) \
    X(I32_SHR_S) \
    X(I32_SHR_U) \
    X(I32_ROTL) \
    X(I32_ROTR) \
    X(I64_CLZ) \
    X(I64_CTZ) \
    X(I64_POPCNT) \
    X(I64_ADD) \
    X(I64_SUB) \
    X(I64_MUL) \
    X(I64_DIV_S) \
    X(I64_DIV_U) \
    X(I64_REM_S) \
    X(I64_REM_U) \
    X(I64_AND) \
    X(I64_OR) \
    X(I64_XOR) \
    X(I64_SHL) \
    X(I64_SHR_S) \
    X(I64_SHR_U) \
    X(I64_ROTL) \
    X(I64_ROTR) \
    X(F32_ABS) \
    X(F32_NEG) \
    X(F32_CEIL) \
    X(F32_FLOOR) \
    X(F32_TRUNC) \
    X(F32_NEAREST) \
    X(F32_SQRT) \
    X(F32_ADD) \
    X(F32_SUB) \
    X(F32_MUL) \
    X(F32_DIV) \
    X(F32_MIN) \
    X(F32_MAX) \
    X(F32_COPYSIGN) \
    X(F64_ABS) \
    X(F64_NEG) \
    X(F64_CEIL) \
    X(F64_FLOOR) \
    X(F64_TRUNC) \
    X(F64_NEAREST) \
    X(F64_SQRT) \
    X(F64_ADD) \
    X(F64_SUB) \
    X(F64_MUL) \
    X(F64_DIV) \
    X(F64_MIN) \
    X(F64_MAX) \
    X(F64_COPYSIGN) \
    X(I32_WRAP_I64) \
    X(I32_TRUNC_F32_S) \
    X(I32_TRUNC_F32_U) \
    X(I32_TRUNC_F64_S) \
    X(I32_TRUNC_F64_U) \
    X(I64_EXTEND_I32_S) \
    X(I64_EXTEND_I32_U) \
    X(I64_TRUNC_F32_S) \
    X(I64_TRUNC_F32_U) \
    X(I64_TRUNC_F64_S) \
    X(I64_TRUNC_F64_U) \
    X(F32_CONVERT_I32_S) \
    X(F32_CONVERT_I32_U) \
    X(F32_CONVERT_I64_S) \
    X(F32_CONVERT_I64_U) \
    X(F32_DEMOTE_F64) \
    X(F64_CONVERT_I32_S) \
    X(F64_CONVERT_I32_U) \
    X(F64_CONVERT_I64_S) \
    X(F64_CONVERT_I64_U) \
    X(F64_PROMOTE_F32) \
    X(I32_EXTEND8_S) \
    X(I32_EXTEND16_S) \
    X(I64_EXTEND8_S) \
    X(I64_EXTEND16_S) \
    X(I64_EXTEND32_S) \
    X(REF_IS_NULL) \
    X(I32_TRUNC_SAT_F32_S) \
    X(I32_TRUNC_SAT_F32_U) \
    X(I32_TRUNC_SAT_F64_S) \
    X(I32_TRUNC_SAT_F64_U) \
    X(I64_TRUNC_SAT_F32_S) \
    X(I64_TRUNC_SAT_F32_U) \
    X(I64_TRUNC_SAT_F64_S) \
    X(I64_TRUNC_SAT_F64_U) \
    X(MEMORY_INIT) \
    X(DATA_DROP) \
    X(MEMORY_COPY) \
    X(MEMORY_FILL) \
    X(TABLE_INIT) \
    X(ELEM_DROP) \
    X(TABLE_COPY) \
    X(TABLE_GROW) \
    X(TABLE_SIZE) \
    X(TABLE_FILL)

typedef enum {
#define TC_DEF_OP_ENUM(name) OP_##name,
    TC_WASM_OP_LIST(TC_DEF_OP_ENUM)
#undef TC_DEF_OP_ENUM
    OP_COUNT
} WOp;

typedef struct {
#if TC_USE_COMPUTED_GOTO
    const void *handler;
#else
    uint16_t op;
#endif
    union {
        uint64_t u64;
        uint32_t u32;
        struct {
            uint32_t a;
            uint32_t b;
        } p;
    } imm;
} WInsn;

#define TC_BR_FLAG_BACK   1u
#define TC_BR_FLAG_RETURN 2u

typedef struct {
    uint32_t target_pc;
    uint32_t drop;
    uint32_t fuel_cost;
    uint16_t ar;
    uint16_t flags;
} WBrTarget;

typedef struct {
    uint32_t nparams;
    uint32_t nresults;
    uint8_t *params;
    uint8_t *results;
} WType;

static int types_equal(const WType *a, const WType *b) {
    if (a->nparams != b->nparams || a->nresults != b->nresults) return 0;
    if (a->nparams > 0 && memcmp(a->params, b->params, a->nparams) != 0) return 0;
    if (a->nresults > 0 && memcmp(a->results, b->results, a->nresults) != 0) return 0;
    return 1;
}

typedef enum {
    IMP_NONE = 0,
    IMP_HOST_CALL,
    IMP_WASI_FD_WRITE,
    IMP_WASI_FD_READ,
    IMP_WASI_FD_CLOSE,
    IMP_WASI_FD_FDSTAT_GET,
    IMP_WASI_FD_FDSTAT_SET_FLAGS,
    IMP_WASI_FD_FDSTAT_SET_RIGHTS,
    IMP_WASI_FD_FILESTAT_GET,
    IMP_WASI_FD_FILESTAT_SET_SIZE,
    IMP_WASI_FD_FILESTAT_SET_TIMES,
    IMP_WASI_FD_PRESTAT_GET,
    IMP_WASI_FD_PRESTAT_DIR_NAME,
    IMP_WASI_FD_SEEK,
    IMP_WASI_FD_TELL,
    IMP_WASI_FD_SYNC,
    IMP_WASI_FD_PREAD,
    IMP_WASI_FD_PWRITE,
    IMP_WASI_FD_READDIR,
    IMP_WASI_FD_ADVISE,
    IMP_WASI_FD_ALLOCATE,
    IMP_WASI_FD_RENUMBER,
    IMP_WASI_PATH_DENIED,
    IMP_WASI_SOCK_DENIED,
    IMP_WASI_CLOCK_TIME_GET,
    IMP_WASI_CLOCK_RES_GET,
    IMP_WASI_RANDOM_GET,
    IMP_WASI_ARGS_SIZES_GET,
    IMP_WASI_ARGS_GET,
    IMP_WASI_ENVIRON_SIZES_GET,
    IMP_WASI_ENVIRON_GET,
    IMP_WASI_POLL_ONEOFF,
    IMP_WASI_SCHED_YIELD,
    IMP_WASI_PROC_EXIT,
    IMP_WASI_PROC_RAISE,
    IMP_UNKNOWN
} ImportKind;

typedef struct {
    uint32_t type_idx;
    uint32_t nparams;
    uint32_t nresults;
    uint32_t nlocals;
    uint32_t nlocals_total;
    uint32_t body_off;
    uint32_t code_len;
    const uint8_t *code;
    int is_import;
    ImportKind imp_kind;

    // Lazily pre-decoded flat instruction stream & auxiliary branch targets
    WInsn *insns;
    uint32_t ninsns;
    WBrTarget *br_targets;
    uint32_t nbr_targets;
    uint32_t max_stack;
    int decoded;
} WFunc;

typedef struct {
    uint8_t valtype;
    int mut;
    WVal val;
} WGlobal;

typedef struct {
    uint8_t *bytes;
    uint32_t len;
    int dropped;
} WDataSeg;

typedef struct {
    uint32_t *funcs;
    uint32_t len;
    int dropped;
} WElemSeg;

typedef struct {
    uint32_t func_idx;
    uint32_t pc;
    uint32_t sp_base;
    uint32_t lp_base;
    uint32_t nresults;
} WFrame;

typedef struct {
    int in_use;
    int poisoned;
    uint8_t *wasm_copy;
    uint32_t wasm_len;

    WType *types;
    uint32_t ntypes;
    WFunc *funcs;
    uint32_t nfuncs;
    uint32_t n_imp_funcs;

    uint32_t *table;
    uint32_t table_len;
    uint32_t table_max;

    uint8_t *mem;
    uint32_t mem_pages;
    uint32_t mem_max_pages;
    uint32_t sandbox_max_pages;

    WGlobal *globals;
    uint32_t nglobals;

    WDataSeg *data_segs;
    uint32_t ndata;

    WElemSeg *elem_segs;
    uint32_t nelems;

    int32_t fn_initialize;
    int32_t fn_start;
    int32_t fn_abi_version;
    int32_t fn_alloc;
    int32_t fn_free;
    int32_t fn_dispatch;
    int has_cmd_start_export;

    // Heap-allocated runtime execution stacks (persisted across cooperative host calls)
    WVal *stack;
    uint32_t sp;
    WVal *locals;
    uint32_t lp;
    WFrame *frames;
    uint32_t fp;

    // Captured WASI stdout/stderr buffer
    uint8_t *log_buf;
    uint32_t log_len;

    uint64_t fuel_limit;
    uint64_t fuel_used;
    uint64_t deadline_ns;
    int running;
    int yielded_host;
    int32_t pending_req_ptr;
    int32_t pending_req_len;
    int32_t pending_resp_ptr;
    int32_t pending_resp_cap;
    uint64_t last_result_u64;
    int exited;
    int32_t exit_code;
} WasmInst;

static WasmInst g_inst[TC_WASM_MAX_HANDLES];
static char g_last_err[512];

static void set_err(const char *msg) {
    if (!msg) { g_last_err[0] = '\0'; return; }
    size_t n = strlen(msg);
    if (n >= sizeof(g_last_err)) n = sizeof(g_last_err) - 1;
    memcpy(g_last_err, msg, n);
    g_last_err[n] = '\0';
}

static void append_log(WasmInst *inst, const uint8_t *data, uint32_t len) {
    if (!inst->log_buf || len == 0) return;
    if (len >= TC_WASM_LOG_CAP) {
        memcpy(inst->log_buf, data + (len - TC_WASM_LOG_CAP), TC_WASM_LOG_CAP);
        inst->log_len = TC_WASM_LOG_CAP;
        return;
    }
    if (inst->log_len + len > TC_WASM_LOG_CAP) {
        uint32_t drop = (inst->log_len + len) - TC_WASM_LOG_CAP;
        memmove(inst->log_buf, inst->log_buf + drop, inst->log_len - drop);
        inst->log_len -= drop;
    }
    memcpy(inst->log_buf + inst->log_len, data, len);
    inst->log_len += len;
}

static uint32_t read_leb_u32(const uint8_t *buf, uint32_t len, uint32_t *pos, int *ok) {
    uint32_t result = 0;
    uint32_t shift = 0;
    while (*pos < len) {
        uint8_t b = buf[(*pos)++];
        result |= ((uint32_t)(b & 0x7Fu)) << shift;
        if ((b & 0x80u) == 0) return result;
        shift += 7;
        if (shift >= 35) { *ok = 0; return 0; }
    }
    *ok = 0;
    return 0;
}

static int32_t read_leb_i32(const uint8_t *buf, uint32_t len, uint32_t *pos, int *ok) {
    int32_t result = 0;
    uint32_t shift = 0;
    uint8_t b = 0;
    while (*pos < len) {
        b = buf[(*pos)++];
        result |= ((int32_t)(b & 0x7Fu)) << shift;
        shift += 7;
        if ((b & 0x80u) == 0) {
            if (shift < 32 && (b & 0x40u)) result |= -(1 << shift);
            return result;
        }
        if (shift >= 35) { *ok = 0; return 0; }
    }
    *ok = 0;
    return 0;
}

static int64_t read_leb_i64(const uint8_t *buf, uint32_t len, uint32_t *pos, int *ok) {
    int64_t result = 0;
    uint32_t shift = 0;
    uint8_t b = 0;
    while (*pos < len) {
        b = buf[(*pos)++];
        result |= ((int64_t)(b & 0x7Fu)) << shift;
        shift += 7;
        if ((b & 0x80u) == 0) {
            if (shift < 64 && (b & 0x40u)) result |= -((int64_t)1 << shift);
            return result;
        }
        if (shift >= 70) { *ok = 0; return 0; }
    }
    *ok = 0;
    return 0;
}

static void block_param_result_arity(const WasmInst *inst, int64_t bt, uint32_t *nparams, uint32_t *nresults) {
    if (bt == -64) { *nparams = 0; *nresults = 0; return; } // empty 0x40
    if (bt < 0) { *nparams = 0; *nresults = 1; return; }    // single valtype
    uint32_t ti = (uint32_t)bt;
    if (ti < inst->ntypes) {
        *nparams = inst->types[ti].nparams;
        *nresults = inst->types[ti].nresults;
    } else {
        *nparams = 0;
        *nresults = 0;
    }
}

#if TC_USE_COMPUTED_GOTO
static int run_loop_impl(WasmInst *inst, const void *const **table_out);
static const void *const *g_dispatch_table = NULL;

static const void *const *get_dispatch_table(void) {
    if (TC_UNLIKELY(!g_dispatch_table)) {
        (void)run_loop_impl(NULL, &g_dispatch_table);
    }
    return g_dispatch_table;
}
#else
static int run_loop_impl(WasmInst *inst, const void *const **table_out);
#endif

// =========================================================================
// Lazy Single-Pass Function Pre-Decoder (Bytecode -> Flat 16-Byte Direct IR)
// =========================================================================

enum {
    CTRL_FUNC = 0,
    CTRL_BLOCK = 1,
    CTRL_LOOP = 2,
    CTRL_IF = 3
};

typedef struct {
    uint32_t sp_base;
    uint32_t np;
    uint32_t nr;
    uint32_t br_arity;
    uint32_t start_pc;
    uint32_t false_jmp_idx;
    uint32_t fixup_head;
    uint8_t kind;
    uint8_t has_else;
    uint8_t parent_unreachable;
} DecCtrl;

typedef struct {
    uint32_t target_idx;
    uint32_t next;
    uint8_t is_br_target;
} DecFixup;

typedef struct {
    WInsn *insns;
    uint32_t ninsns;
    uint32_t insns_cap;

    WBrTarget *brs;
    uint32_t nbrs;
    uint32_t brs_cap;

    DecCtrl *ctrl;
    uint32_t nctrl;
    uint32_t ctrl_cap;

    DecFixup *fixups;
    uint32_t nfixups;
    uint32_t fixups_cap;

#if TC_USE_COMPUTED_GOTO
    const void *const *dt;
#endif
    int oom;
} DecBuf;

static uint32_t dec_emit_u64(DecBuf *d, WOp op, uint64_t u64) {
    if (d->oom) return 0;
    if (d->ninsns >= d->insns_cap) {
        uint32_t nc = d->insns_cap ? d->insns_cap * 2u : 32u;
        WInsn *na = (WInsn *)realloc(d->insns, (size_t)nc * sizeof(WInsn));
        if (!na) { d->oom = 1; return 0; }
        d->insns = na;
        d->insns_cap = nc;
    }
    uint32_t idx = d->ninsns++;
    WInsn *in = &d->insns[idx];
#if TC_USE_COMPUTED_GOTO
    in->handler = d->dt[op];
#else
    in->op = (uint16_t)op;
#endif
    in->imm.u64 = u64;
    return idx;
}

static uint32_t dec_emit_u32(DecBuf *d, WOp op, uint32_t u32) {
    return dec_emit_u64(d, op, (uint64_t)u32);
}

static uint32_t dec_emit_pair(DecBuf *d, WOp op, uint32_t a, uint32_t b) {
    if (d->oom) return 0;
    if (d->ninsns >= d->insns_cap) {
        uint32_t nc = d->insns_cap ? d->insns_cap * 2u : 32u;
        WInsn *na = (WInsn *)realloc(d->insns, (size_t)nc * sizeof(WInsn));
        if (!na) { d->oom = 1; return 0; }
        d->insns = na;
        d->insns_cap = nc;
    }
    uint32_t idx = d->ninsns++;
    WInsn *in = &d->insns[idx];
#if TC_USE_COMPUTED_GOTO
    in->handler = d->dt[op];
#else
    in->op = (uint16_t)op;
#endif
    in->imm.p.a = a;
    in->imm.p.b = b;
    return idx;
}

static uint32_t dec_alloc_brs(DecBuf *d, uint32_t count) {
    if (d->oom) return 0;
    if (d->nbrs + count > d->brs_cap) {
        uint32_t nc = d->brs_cap ? d->brs_cap * 2u : 16u;
        while (nc < d->nbrs + count) nc *= 2u;
        WBrTarget *na = (WBrTarget *)realloc(d->brs, (size_t)nc * sizeof(WBrTarget));
        if (!na) { d->oom = 1; return 0; }
        d->brs = na;
        d->brs_cap = nc;
    }
    uint32_t off = d->nbrs;
    d->nbrs += count;
    return off;
}

static int dec_push_ctrl(DecBuf *d, DecCtrl cf) {
    if (d->oom) return 0;
    if (d->nctrl >= d->ctrl_cap) {
        uint32_t nc = d->ctrl_cap ? d->ctrl_cap * 2u : 64u;
        DecCtrl *na = (DecCtrl *)realloc(d->ctrl, (size_t)nc * sizeof(DecCtrl));
        if (!na) { d->oom = 1; return 0; }
        d->ctrl = na;
        d->ctrl_cap = nc;
    }
    d->ctrl[d->nctrl++] = cf;
    return 1;
}

static void dec_add_fixup(DecBuf *d, uint32_t ctrl_idx, uint32_t target_idx, uint8_t is_br_target) {
    if (d->oom) return;
    if (d->nfixups >= d->fixups_cap) {
        uint32_t nc = d->fixups_cap ? d->fixups_cap * 2u : 64u;
        DecFixup *na = (DecFixup *)realloc(d->fixups, (size_t)nc * sizeof(DecFixup));
        if (!na) { d->oom = 1; return; }
        d->fixups = na;
        d->fixups_cap = nc;
    }
    uint32_t fidx = d->nfixups++;
    d->fixups[fidx].target_idx = target_idx;
    d->fixups[fidx].is_br_target = is_br_target;
    d->fixups[fidx].next = d->ctrl[ctrl_idx].fixup_head;
    d->ctrl[ctrl_idx].fixup_head = fidx;
}

static void dec_patch_fixups(DecBuf *d, uint32_t head, uint32_t dest_pc) {
    uint32_t cur = head;
    while (cur != 0xFFFFFFFFu) {
        DecFixup fx = d->fixups[cur];
        if (fx.is_br_target) {
            d->brs[fx.target_idx].target_pc = dest_pc;
        } else {
            d->insns[fx.target_idx].imm.p.a = dest_pc;
        }
        cur = fx.next;
    }
}

static int decode_func(WasmInst *inst, uint32_t func_idx) {
    WFunc *fn = &inst->funcs[func_idx];
    if (fn->decoded) return 1;

    DecBuf d;
    memset(&d, 0, sizeof(d));
#if TC_USE_COMPUTED_GOTO
    d.dt = get_dispatch_table();
#endif
    uint32_t init_cap = (fn->code_len >> 1) + 16u;
    d.insns = (WInsn *)malloc((size_t)init_cap * sizeof(WInsn));
    d.insns_cap = init_cap;
    d.ctrl = (DecCtrl *)malloc(64u * sizeof(DecCtrl));
    d.ctrl_cap = 64u;
    d.fixups = (DecFixup *)malloc(64u * sizeof(DecFixup));
    d.fixups_cap = 64u;
    if (!d.insns || !d.ctrl || !d.fixups) {
        free(d.insns); free(d.brs); free(d.ctrl); free(d.fixups);
        set_err("oom decoding wasm function");
        return 0;
    }

    DecCtrl root;
    memset(&root, 0, sizeof(root));
    root.kind = CTRL_FUNC;
    root.nr = fn->nresults;
    root.br_arity = fn->nresults;
    root.fixup_head = 0xFFFFFFFFu;
    dec_push_ctrl(&d, root);

    const uint8_t *code = fn->code;
    uint32_t clen = fn->code_len;
    uint32_t pc = fn->body_off;
    uint32_t cur_sp = 0;
    uint32_t max_stack = fn->nresults;
    uint32_t block_ops = 0;
    int unreachable = 0;
    int ok = 1;

#define CHECK_SP(n) do { if (cur_sp < (uint32_t)(n)) { ok = 0; set_err("wasm stack underflow in decode"); break; } } while (0)
#define TRACK_MAX() do { if (cur_sp > max_stack) max_stack = cur_sp; } while (0)

    while (pc < clen && ok && !d.oom && d.nctrl > 0) {
        uint8_t op = code[pc++];
        switch (op) {
            case 0x00: // unreachable
                if (!unreachable) {
                    dec_emit_u32(&d, OP_UNREACHABLE, 0u);
                    unreachable = 1;
                    block_ops = 0;
                }
                break;
            case 0x01: // nop
                break;
            case 0x02: { // block
                int64_t bt = read_leb_i64(code, clen, &pc, &ok);
                if (!ok) break;
                uint32_t np = 0, nr = 0;
                block_param_result_arity(inst, bt, &np, &nr);
                DecCtrl cf;
                memset(&cf, 0, sizeof(cf));
                cf.kind = CTRL_BLOCK;
                cf.np = np;
                cf.nr = nr;
                cf.br_arity = nr;
                cf.parent_unreachable = (uint8_t)unreachable;
                cf.fixup_head = 0xFFFFFFFFu;
                if (!unreachable) {
                    CHECK_SP(np);
                    if (!ok) break;
                    cf.sp_base = cur_sp - np;
                }
                dec_push_ctrl(&d, cf);
                break;
            }
            case 0x03: { // loop
                int64_t bt = read_leb_i64(code, clen, &pc, &ok);
                if (!ok) break;
                uint32_t np = 0, nr = 0;
                block_param_result_arity(inst, bt, &np, &nr);
                DecCtrl cf;
                memset(&cf, 0, sizeof(cf));
                cf.kind = CTRL_LOOP;
                cf.np = np;
                cf.nr = nr;
                cf.br_arity = np;
                cf.start_pc = d.ninsns;
                cf.parent_unreachable = (uint8_t)unreachable;
                cf.fixup_head = 0xFFFFFFFFu;
                if (!unreachable) {
                    CHECK_SP(np);
                    if (!ok) break;
                    cf.sp_base = cur_sp - np;
                    block_ops = 0;
                }
                dec_push_ctrl(&d, cf);
                break;
            }
            case 0x04: { // if
                int64_t bt = read_leb_i64(code, clen, &pc, &ok);
                if (!ok) break;
                uint32_t np = 0, nr = 0;
                block_param_result_arity(inst, bt, &np, &nr);
                DecCtrl cf;
                memset(&cf, 0, sizeof(cf));
                cf.kind = CTRL_IF;
                cf.np = np;
                cf.nr = nr;
                cf.br_arity = nr;
                cf.parent_unreachable = (uint8_t)unreachable;
                cf.fixup_head = 0xFFFFFFFFu;
                if (!unreachable) {
                    CHECK_SP(1u + np);
                    if (!ok) break;
                    cur_sp -= 1u; // pop condition
                    cf.sp_base = cur_sp - np;
                    cf.false_jmp_idx = dec_emit_pair(&d, OP_BR_IF_ZERO, 0u, 0u);
                    block_ops++;
                }
                dec_push_ctrl(&d, cf);
                break;
            }
            case 0x05: { // else
                if (d.nctrl <= 1u || d.ctrl[d.nctrl - 1u].kind != CTRL_IF || d.ctrl[d.nctrl - 1u].has_else) {
                    ok = 0;
                    set_err("misplaced else");
                    break;
                }
                uint32_t cidx = d.nctrl - 1u;
                d.ctrl[cidx].has_else = 1;
                if (!d.ctrl[cidx].parent_unreachable) {
                    if (!unreachable) {
                        uint32_t j = dec_emit_pair(&d, OP_JMP, 0u, 0u);
                        dec_add_fixup(&d, cidx, j, 0);
                    }
                    d.insns[d.ctrl[cidx].false_jmp_idx].imm.p.a = d.ninsns;
                    cur_sp = d.ctrl[cidx].sp_base + d.ctrl[cidx].np;
                    unreachable = 0;
                    block_ops = 0;
                }
                break;
            }
            case 0x0B: { // end
                DecCtrl cf = d.ctrl[--d.nctrl];
                if (d.nctrl == 0u) {
                    dec_patch_fixups(&d, cf.fixup_head, d.ninsns);
                    dec_emit_u32(&d, OP_RETURN, 0u);
                } else if (!cf.parent_unreachable) {
                    dec_patch_fixups(&d, cf.fixup_head, d.ninsns);
                    if (cf.kind == CTRL_IF && !cf.has_else) {
                        d.insns[cf.false_jmp_idx].imm.p.a = d.ninsns;
                    }
                    cur_sp = cf.sp_base + cf.nr;
                    TRACK_MAX();
                    unreachable = 0;
                    block_ops = 0;
                } else {
                    unreachable = 1;
                }
                break;
            }
            case 0x0C: { // br
                uint32_t depth = read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    if (depth >= d.nctrl) { ok = 0; set_err("bad br depth"); break; }
                    uint32_t target_cidx = d.nctrl - 1u - depth;
                    if (target_cidx == 0u) {
                        CHECK_SP(fn->nresults);
                        if (!ok) break;
                        dec_emit_u32(&d, OP_RETURN, 0u);
                    } else {
                        DecCtrl *tcf = &d.ctrl[target_cidx];
                        uint32_t ar = tcf->br_arity;
                        if (cur_sp < tcf->sp_base + ar) { ok = 0; set_err("br arity mismatch"); break; }
                        uint32_t drop = cur_sp - (tcf->sp_base + ar);
                        uint32_t cost = block_ops + 1u;
                        if (drop == 0u) {
                            if (tcf->kind == CTRL_LOOP) {
                                dec_emit_pair(&d, OP_JMP_BACK, tcf->start_pc, cost);
                            } else {
                                uint32_t j = dec_emit_pair(&d, OP_JMP, 0u, 0u);
                                dec_add_fixup(&d, target_cidx, j, 0);
                            }
                        } else {
                            uint32_t bt_idx = dec_alloc_brs(&d, 1u);
                            if (d.oom) break;
                            WBrTarget *bt = &d.brs[bt_idx];
                            bt->drop = drop;
                            bt->ar = (uint16_t)ar;
                            if (tcf->kind == CTRL_LOOP) {
                                bt->target_pc = tcf->start_pc;
                                bt->flags = TC_BR_FLAG_BACK;
                                bt->fuel_cost = cost;
                            } else {
                                bt->target_pc = 0u;
                                bt->flags = 0u;
                                bt->fuel_cost = 0u;
                                dec_add_fixup(&d, target_cidx, bt_idx, 1);
                            }
                            dec_emit_pair(&d, OP_BR_UNWIND, bt_idx, 0u);
                        }
                    }
                    unreachable = 1;
                    block_ops = 0;
                }
                break;
            }
            case 0x0D: { // br_if
                uint32_t depth = read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    CHECK_SP(1u);
                    if (!ok) break;
                    cur_sp -= 1u;
                    if (depth >= d.nctrl) { ok = 0; set_err("bad br_if depth"); break; }
                    uint32_t target_cidx = d.nctrl - 1u - depth;
                    uint32_t cost = block_ops + 1u;
                    if (target_cidx == 0u) {
                        CHECK_SP(fn->nresults);
                        if (!ok) break;
                        dec_emit_u32(&d, OP_RET_IF, 0u);
                        block_ops++;
                    } else {
                        DecCtrl *tcf = &d.ctrl[target_cidx];
                        uint32_t ar = tcf->br_arity;
                        if (cur_sp < tcf->sp_base + ar) { ok = 0; set_err("br_if arity mismatch"); break; }
                        uint32_t drop = cur_sp - (tcf->sp_base + ar);
                        if (drop == 0u) {
                            if (tcf->kind == CTRL_LOOP) {
                                dec_emit_pair(&d, OP_BR_IF_BACK, tcf->start_pc, cost);
                                block_ops = 0;
                            } else {
                                uint32_t j = dec_emit_pair(&d, OP_BR_IF, 0u, 0u);
                                dec_add_fixup(&d, target_cidx, j, 0);
                                block_ops++;
                            }
                        } else {
                            uint32_t bt_idx = dec_alloc_brs(&d, 1u);
                            if (d.oom) break;
                            WBrTarget *bt = &d.brs[bt_idx];
                            bt->drop = drop;
                            bt->ar = (uint16_t)ar;
                            if (tcf->kind == CTRL_LOOP) {
                                bt->target_pc = tcf->start_pc;
                                bt->flags = TC_BR_FLAG_BACK;
                                bt->fuel_cost = cost;
                                block_ops = 0;
                            } else {
                                bt->target_pc = 0u;
                                bt->flags = 0u;
                                bt->fuel_cost = 0u;
                                dec_add_fixup(&d, target_cidx, bt_idx, 1);
                                block_ops++;
                            }
                            dec_emit_pair(&d, OP_BR_IF_UNWIND, bt_idx, 0u);
                        }
                    }
                }
                break;
            }
            case 0x0E: { // br_table
                uint32_t cnt = read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (unreachable) {
                    for (uint32_t i = 0; i <= cnt && ok; i++) (void)read_leb_u32(code, clen, &pc, &ok);
                } else {
                    CHECK_SP(1u);
                    if (!ok) break;
                    cur_sp -= 1u;
                    uint32_t off = dec_alloc_brs(&d, cnt + 1u);
                    if (d.oom) break;
                    uint32_t cost = block_ops + 1u;
                    for (uint32_t i = 0; i <= cnt && ok && !d.oom; i++) {
                        uint32_t depth = read_leb_u32(code, clen, &pc, &ok);
                        if (!ok) break;
                        if (depth >= d.nctrl) { ok = 0; set_err("bad br_table depth"); break; }
                        uint32_t target_cidx = d.nctrl - 1u - depth;
                        WBrTarget *bt = &d.brs[off + i];
                        if (target_cidx == 0u) {
                            bt->target_pc = 0u;
                            bt->drop = 0u;
                            bt->ar = 0u;
                            bt->flags = TC_BR_FLAG_RETURN;
                            bt->fuel_cost = cost;
                        } else {
                            DecCtrl *tcf = &d.ctrl[target_cidx];
                            uint32_t ar = tcf->br_arity;
                            if (cur_sp < tcf->sp_base + ar) { ok = 0; set_err("br_table arity mismatch"); break; }
                            bt->drop = cur_sp - (tcf->sp_base + ar);
                            bt->ar = (uint16_t)ar;
                            if (tcf->kind == CTRL_LOOP) {
                                bt->target_pc = tcf->start_pc;
                                bt->flags = TC_BR_FLAG_BACK;
                                bt->fuel_cost = cost;
                            } else {
                                bt->target_pc = 0u;
                                bt->flags = 0u;
                                bt->fuel_cost = 0u;
                                dec_add_fixup(&d, target_cidx, off + i, 1);
                            }
                        }
                    }
                    if (!ok || d.oom) break;
                    dec_emit_pair(&d, OP_BR_TABLE, off, cnt);
                    unreachable = 1;
                    block_ops = 0;
                }
                break;
            }
            case 0x0F: // return
                if (!unreachable) {
                    CHECK_SP(fn->nresults);
                    if (!ok) break;
                    dec_emit_u32(&d, OP_RETURN, 0u);
                    unreachable = 1;
                    block_ops = 0;
                }
                break;
            case 0x10: { // call
                uint32_t fidx = read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    if (fidx >= inst->nfuncs) { ok = 0; set_err("bad call target"); break; }
                    WFunc *cf = &inst->funcs[fidx];
                    CHECK_SP(cf->nparams);
                    if (!ok) break;
                    cur_sp = cur_sp - cf->nparams + cf->nresults;
                    TRACK_MAX();
                    dec_emit_pair(&d, OP_CALL, fidx, block_ops + 1u);
                    block_ops = 0;
                }
                break;
            }
            case 0x11: { // call_indirect
                uint32_t expect_ty = read_leb_u32(code, clen, &pc, &ok);
                (void)read_leb_u32(code, clen, &pc, &ok); // table_idx
                if (!ok) break;
                if (!unreachable) {
                    if (expect_ty >= inst->ntypes) { ok = 0; set_err("bad call_indirect type"); break; }
                    WType *cty = &inst->types[expect_ty];
                    CHECK_SP(1u + cty->nparams);
                    if (!ok) break;
                    cur_sp = cur_sp - 1u - cty->nparams + cty->nresults;
                    TRACK_MAX();
                    dec_emit_pair(&d, OP_CALL_INDIRECT, expect_ty, block_ops + 1u);
                    block_ops = 0;
                }
                break;
            }
            case 0x1A: // drop
                if (!unreachable) {
                    CHECK_SP(1u);
                    if (!ok) break;
                    cur_sp -= 1u;
                    dec_emit_u32(&d, OP_DROP, 0u);
                    block_ops++;
                }
                break;
            case 0x1B: // select
            case 0x1C: { // select t*
                if (op == 0x1C) {
                    uint32_t n = read_leb_u32(code, clen, &pc, &ok);
                    if (!ok || pc + n > clen) { ok = 0; break; }
                    pc += n;
                }
                if (!unreachable) {
                    CHECK_SP(3u);
                    if (!ok) break;
                    cur_sp -= 2u;
                    dec_emit_u32(&d, OP_SELECT, 0u);
                    block_ops++;
                }
                break;
            }
            case 0x20: { // local.get
                uint32_t idx = read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    if (idx >= fn->nlocals_total) { ok = 0; set_err("local.get oob"); break; }
                    cur_sp++;
                    TRACK_MAX();
                    dec_emit_u32(&d, OP_LOCAL_GET, idx);
                    block_ops++;
                }
                break;
            }
            case 0x21: { // local.set
                uint32_t idx = read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    if (idx >= fn->nlocals_total) { ok = 0; set_err("local.set oob"); break; }
                    CHECK_SP(1u);
                    if (!ok) break;
                    cur_sp--;
                    dec_emit_u32(&d, OP_LOCAL_SET, idx);
                    block_ops++;
                }
                break;
            }
            case 0x22: { // local.tee
                uint32_t idx = read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    if (idx >= fn->nlocals_total) { ok = 0; set_err("local.tee oob"); break; }
                    CHECK_SP(1u);
                    if (!ok) break;
                    dec_emit_u32(&d, OP_LOCAL_TEE, idx);
                    block_ops++;
                }
                break;
            }
            case 0x23: { // global.get
                uint32_t idx = read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    if (idx >= inst->nglobals) { ok = 0; set_err("global.get oob"); break; }
                    cur_sp++;
                    TRACK_MAX();
                    dec_emit_u32(&d, OP_GLOBAL_GET, idx);
                    block_ops++;
                }
                break;
            }
            case 0x24: { // global.set
                uint32_t idx = read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    if (idx >= inst->nglobals) { ok = 0; set_err("global.set oob"); break; }
                    CHECK_SP(1u);
                    if (!ok) break;
                    cur_sp--;
                    dec_emit_u32(&d, OP_GLOBAL_SET, idx);
                    block_ops++;
                }
                break;
            }
            case 0x25: { // table.get
                (void)read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    CHECK_SP(1u);
                    if (!ok) break;
                    dec_emit_u32(&d, OP_TABLE_GET, 0u);
                    block_ops++;
                }
                break;
            }
            case 0x26: { // table.set
                (void)read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    CHECK_SP(2u);
                    if (!ok) break;
                    cur_sp -= 2u;
                    dec_emit_u32(&d, OP_TABLE_SET, 0u);
                    block_ops++;
                }
                break;
            }
            case 0x28: case 0x29: case 0x2A: case 0x2B: case 0x2C: case 0x2D: case 0x2E: case 0x2F:
            case 0x30: case 0x31: case 0x32: case 0x33: case 0x34: case 0x35: {
                (void)read_leb_u32(code, clen, &pc, &ok); // align
                uint32_t off = read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    CHECK_SP(1u);
                    if (!ok) break;
                    WOp lop = OP_LOAD_U32;
                    switch (op) {
                        case 0x28: case 0x2A: lop = OP_LOAD_U32; break;
                        case 0x29: case 0x2B: lop = OP_LOAD_U64; break;
                        case 0x2C: lop = OP_LOAD_I8_32; break;
                        case 0x2D: lop = OP_LOAD_U8_32; break;
                        case 0x2E: lop = OP_LOAD_I16_32; break;
                        case 0x2F: lop = OP_LOAD_U16_32; break;
                        case 0x30: lop = OP_LOAD_I8_64; break;
                        case 0x31: lop = OP_LOAD_U8_64; break;
                        case 0x32: lop = OP_LOAD_I16_64; break;
                        case 0x33: lop = OP_LOAD_U16_64; break;
                        case 0x34: lop = OP_LOAD_I32_64; break;
                        case 0x35: lop = OP_LOAD_U32_64; break;
                    }
                    dec_emit_u32(&d, lop, off);
                    block_ops++;
                }
                break;
            }
            case 0x36: case 0x37: case 0x38: case 0x39: case 0x3A: case 0x3B: case 0x3C: case 0x3D: case 0x3E: {
                (void)read_leb_u32(code, clen, &pc, &ok); // align
                uint32_t off = read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    CHECK_SP(2u);
                    if (!ok) break;
                    cur_sp -= 2u;
                    WOp sop = OP_STORE_4;
                    if (op == 0x37 || op == 0x39) sop = OP_STORE_8;
                    else if (op == 0x3A || op == 0x3C) sop = OP_STORE_1;
                    else if (op == 0x3B || op == 0x3D) sop = OP_STORE_2;
                    dec_emit_u32(&d, sop, off);
                    block_ops++;
                }
                break;
            }
            case 0x3F: { // memory.size
                (void)read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    cur_sp++;
                    TRACK_MAX();
                    dec_emit_u32(&d, OP_MEMORY_SIZE, 0u);
                    block_ops++;
                }
                break;
            }
            case 0x40: { // memory.grow
                (void)read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    CHECK_SP(1u);
                    if (!ok) break;
                    dec_emit_u32(&d, OP_MEMORY_GROW, 0u);
                    block_ops++;
                }
                break;
            }
            case 0x41: { // i32.const
                int32_t v = read_leb_i32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    cur_sp++;
                    TRACK_MAX();
                    dec_emit_u64(&d, OP_CONST_U64, (uint32_t)v);
                    block_ops++;
                }
                break;
            }
            case 0x42: { // i64.const
                int64_t v = read_leb_i64(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    cur_sp++;
                    TRACK_MAX();
                    dec_emit_u64(&d, OP_CONST_U64, (uint64_t)v);
                    block_ops++;
                }
                break;
            }
            case 0x43: { // f32.const
                if (pc + 4u > clen) { ok = 0; break; }
                uint32_t u = 0;
                memcpy(&u, code + pc, 4);
                pc += 4u;
                if (!unreachable) {
                    cur_sp++;
                    TRACK_MAX();
                    dec_emit_u64(&d, OP_CONST_U64, (uint64_t)u);
                    block_ops++;
                }
                break;
            }
            case 0x44: { // f64.const
                if (pc + 8u > clen) { ok = 0; break; }
                uint64_t u = 0;
                memcpy(&u, code + pc, 8);
                pc += 8u;
                if (!unreachable) {
                    cur_sp++;
                    TRACK_MAX();
                    dec_emit_u64(&d, OP_CONST_U64, u);
                    block_ops++;
                }
                break;
            }

            // Unary 1->1 ops (delta 0)
            case 0x45: case 0x50:
            case 0x67: case 0x68: case 0x69:
            case 0x79: case 0x7A: case 0x7B:
            case 0x8B: case 0x8C: case 0x8D: case 0x8E: case 0x8F: case 0x90: case 0x91:
            case 0x99: case 0x9A: case 0x9B: case 0x9C: case 0x9D: case 0x9E: case 0x9F:
            case 0xA7: case 0xA8: case 0xA9: case 0xAA: case 0xAB: case 0xAC: case 0xAD:
            case 0xAE: case 0xAF: case 0xB0: case 0xB1: case 0xB2: case 0xB3: case 0xB4:
            case 0xB5: case 0xB6: case 0xB7: case 0xB8: case 0xB9: case 0xBA: case 0xBB:
            case 0xC0: case 0xC1: case 0xC2: case 0xC3: case 0xC4:
            case 0xD1: {
                if (!unreachable) {
                    CHECK_SP(1u);
                    if (!ok) break;
                    WOp uop = OP_I32_EQZ;
                    switch (op) {
                        case 0x45: uop = OP_I32_EQZ; break;
                        case 0x50: uop = OP_I64_EQZ; break;
                        case 0x67: uop = OP_I32_CLZ; break;
                        case 0x68: uop = OP_I32_CTZ; break;
                        case 0x69: uop = OP_I32_POPCNT; break;
                        case 0x79: uop = OP_I64_CLZ; break;
                        case 0x7A: uop = OP_I64_CTZ; break;
                        case 0x7B: uop = OP_I64_POPCNT; break;
                        case 0x8B: uop = OP_F32_ABS; break;
                        case 0x8C: uop = OP_F32_NEG; break;
                        case 0x8D: uop = OP_F32_CEIL; break;
                        case 0x8E: uop = OP_F32_FLOOR; break;
                        case 0x8F: uop = OP_F32_TRUNC; break;
                        case 0x90: uop = OP_F32_NEAREST; break;
                        case 0x91: uop = OP_F32_SQRT; break;
                        case 0x99: uop = OP_F64_ABS; break;
                        case 0x9A: uop = OP_F64_NEG; break;
                        case 0x9B: uop = OP_F64_CEIL; break;
                        case 0x9C: uop = OP_F64_FLOOR; break;
                        case 0x9D: uop = OP_F64_TRUNC; break;
                        case 0x9E: uop = OP_F64_NEAREST; break;
                        case 0x9F: uop = OP_F64_SQRT; break;
                        case 0xA7: uop = OP_I32_WRAP_I64; break;
                        case 0xA8: uop = OP_I32_TRUNC_F32_S; break;
                        case 0xA9: uop = OP_I32_TRUNC_F32_U; break;
                        case 0xAA: uop = OP_I32_TRUNC_F64_S; break;
                        case 0xAB: uop = OP_I32_TRUNC_F64_U; break;
                        case 0xAC: uop = OP_I64_EXTEND_I32_S; break;
                        case 0xAD: uop = OP_I64_EXTEND_I32_U; break;
                        case 0xAE: uop = OP_I64_TRUNC_F32_S; break;
                        case 0xAF: uop = OP_I64_TRUNC_F32_U; break;
                        case 0xB0: uop = OP_I64_TRUNC_F64_S; break;
                        case 0xB1: uop = OP_I64_TRUNC_F64_U; break;
                        case 0xB2: uop = OP_F32_CONVERT_I32_S; break;
                        case 0xB3: uop = OP_F32_CONVERT_I32_U; break;
                        case 0xB4: uop = OP_F32_CONVERT_I64_S; break;
                        case 0xB5: uop = OP_F32_CONVERT_I64_U; break;
                        case 0xB6: uop = OP_F32_DEMOTE_F64; break;
                        case 0xB7: uop = OP_F64_CONVERT_I32_S; break;
                        case 0xB8: uop = OP_F64_CONVERT_I32_U; break;
                        case 0xB9: uop = OP_F64_CONVERT_I64_S; break;
                        case 0xBA: uop = OP_F64_CONVERT_I64_U; break;
                        case 0xBB: uop = OP_F64_PROMOTE_F32; break;
                        case 0xC0: uop = OP_I32_EXTEND8_S; break;
                        case 0xC1: uop = OP_I32_EXTEND16_S; break;
                        case 0xC2: uop = OP_I64_EXTEND8_S; break;
                        case 0xC3: uop = OP_I64_EXTEND16_S; break;
                        case 0xC4: uop = OP_I64_EXTEND32_S; break;
                        case 0xD1: uop = OP_REF_IS_NULL; break;
                    }
                    dec_emit_u32(&d, uop, 0u);
                    block_ops++;
                }
                break;
            }

            // Reinterprets are bit-preserving no-ops on WVal (32-bit values are always zero-extended)
            case 0xBC: case 0xBD: case 0xBE: case 0xBF:
                if (!unreachable) {
                    CHECK_SP(1u);
                }
                break;

            // Binary 2->1 ops (delta -1)
            case 0x46: case 0x47: case 0x48: case 0x49: case 0x4A: case 0x4B: case 0x4C: case 0x4D: case 0x4E: case 0x4F:
            case 0x51: case 0x52: case 0x53: case 0x54: case 0x55: case 0x56: case 0x57: case 0x58: case 0x59: case 0x5A:
            case 0x5B: case 0x5C: case 0x5D: case 0x5E: case 0x5F: case 0x60:
            case 0x61: case 0x62: case 0x63: case 0x64: case 0x65: case 0x66:
            case 0x6A: case 0x6B: case 0x6C: case 0x6D: case 0x6E: case 0x6F: case 0x70: case 0x71: case 0x72: case 0x73: case 0x74: case 0x75: case 0x76: case 0x77: case 0x78:
            case 0x7C: case 0x7D: case 0x7E: case 0x7F: case 0x80: case 0x81: case 0x82: case 0x83: case 0x84: case 0x85: case 0x86: case 0x87: case 0x88: case 0x89: case 0x8A:
            case 0x92: case 0x93: case 0x94: case 0x95: case 0x96: case 0x97: case 0x98:
            case 0xA0: case 0xA1: case 0xA2: case 0xA3: case 0xA4: case 0xA5: case 0xA6: {
                if (!unreachable) {
                    CHECK_SP(2u);
                    if (!ok) break;
                    cur_sp--;
                    WOp bop = OP_I32_ADD;
                    switch (op) {
                        case 0x46: bop = OP_I32_EQ; break;
                        case 0x47: bop = OP_I32_NE; break;
                        case 0x48: bop = OP_I32_LT_S; break;
                        case 0x49: bop = OP_I32_LT_U; break;
                        case 0x4A: bop = OP_I32_GT_S; break;
                        case 0x4B: bop = OP_I32_GT_U; break;
                        case 0x4C: bop = OP_I32_LE_S; break;
                        case 0x4D: bop = OP_I32_LE_U; break;
                        case 0x4E: bop = OP_I32_GE_S; break;
                        case 0x4F: bop = OP_I32_GE_U; break;
                        case 0x51: bop = OP_I64_EQ; break;
                        case 0x52: bop = OP_I64_NE; break;
                        case 0x53: bop = OP_I64_LT_S; break;
                        case 0x54: bop = OP_I64_LT_U; break;
                        case 0x55: bop = OP_I64_GT_S; break;
                        case 0x56: bop = OP_I64_GT_U; break;
                        case 0x57: bop = OP_I64_LE_S; break;
                        case 0x58: bop = OP_I64_LE_U; break;
                        case 0x59: bop = OP_I64_GE_S; break;
                        case 0x5A: bop = OP_I64_GE_U; break;
                        case 0x5B: bop = OP_F32_EQ; break;
                        case 0x5C: bop = OP_F32_NE; break;
                        case 0x5D: bop = OP_F32_LT; break;
                        case 0x5E: bop = OP_F32_GT; break;
                        case 0x5F: bop = OP_F32_LE; break;
                        case 0x60: bop = OP_F32_GE; break;
                        case 0x61: bop = OP_F64_EQ; break;
                        case 0x62: bop = OP_F64_NE; break;
                        case 0x63: bop = OP_F64_LT; break;
                        case 0x64: bop = OP_F64_GT; break;
                        case 0x65: bop = OP_F64_LE; break;
                        case 0x66: bop = OP_F64_GE; break;
                        case 0x6A: bop = OP_I32_ADD; break;
                        case 0x6B: bop = OP_I32_SUB; break;
                        case 0x6C: bop = OP_I32_MUL; break;
                        case 0x6D: bop = OP_I32_DIV_S; break;
                        case 0x6E: bop = OP_I32_DIV_U; break;
                        case 0x6F: bop = OP_I32_REM_S; break;
                        case 0x70: bop = OP_I32_REM_U; break;
                        case 0x71: bop = OP_I32_AND; break;
                        case 0x72: bop = OP_I32_OR; break;
                        case 0x73: bop = OP_I32_XOR; break;
                        case 0x74: bop = OP_I32_SHL; break;
                        case 0x75: bop = OP_I32_SHR_S; break;
                        case 0x76: bop = OP_I32_SHR_U; break;
                        case 0x77: bop = OP_I32_ROTL; break;
                        case 0x78: bop = OP_I32_ROTR; break;
                        case 0x7C: bop = OP_I64_ADD; break;
                        case 0x7D: bop = OP_I64_SUB; break;
                        case 0x7E: bop = OP_I64_MUL; break;
                        case 0x7F: bop = OP_I64_DIV_S; break;
                        case 0x80: bop = OP_I64_DIV_U; break;
                        case 0x81: bop = OP_I64_REM_S; break;
                        case 0x82: bop = OP_I64_REM_U; break;
                        case 0x83: bop = OP_I64_AND; break;
                        case 0x84: bop = OP_I64_OR; break;
                        case 0x85: bop = OP_I64_XOR; break;
                        case 0x86: bop = OP_I64_SHL; break;
                        case 0x87: bop = OP_I64_SHR_S; break;
                        case 0x88: bop = OP_I64_SHR_U; break;
                        case 0x89: bop = OP_I64_ROTL; break;
                        case 0x8A: bop = OP_I64_ROTR; break;
                        case 0x92: bop = OP_F32_ADD; break;
                        case 0x93: bop = OP_F32_SUB; break;
                        case 0x94: bop = OP_F32_MUL; break;
                        case 0x95: bop = OP_F32_DIV; break;
                        case 0x96: bop = OP_F32_MIN; break;
                        case 0x97: bop = OP_F32_MAX; break;
                        case 0x98: bop = OP_F32_COPYSIGN; break;
                        case 0xA0: bop = OP_F64_ADD; break;
                        case 0xA1: bop = OP_F64_SUB; break;
                        case 0xA2: bop = OP_F64_MUL; break;
                        case 0xA3: bop = OP_F64_DIV; break;
                        case 0xA4: bop = OP_F64_MIN; break;
                        case 0xA5: bop = OP_F64_MAX; break;
                        case 0xA6: bop = OP_F64_COPYSIGN; break;
                    }
                    dec_emit_u32(&d, bop, 0u);
                    block_ops++;
                }
                break;
            }

            case 0xD0: { // ref.null
                (void)read_leb_i32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    cur_sp++;
                    TRACK_MAX();
                    dec_emit_u64(&d, OP_CONST_U64, 0xFFFFFFFFu);
                    block_ops++;
                }
                break;
            }
            case 0xD2: { // ref.func
                uint32_t fi = read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                if (!unreachable) {
                    cur_sp++;
                    TRACK_MAX();
                    dec_emit_u64(&d, OP_CONST_U64, (uint64_t)fi);
                    block_ops++;
                }
                break;
            }

            case 0xFC: {
                uint32_t sub = read_leb_u32(code, clen, &pc, &ok);
                if (!ok) break;
                switch (sub) {
                    case 0: case 1: case 2: case 3: case 4: case 5: case 6: case 7:
                        if (!unreachable) {
                            CHECK_SP(1u);
                            if (!ok) break;
                            dec_emit_u32(&d, (WOp)(OP_I32_TRUNC_SAT_F32_S + sub), 0u);
                            block_ops++;
                        }
                        break;
                    case 8: { // memory.init
                        uint32_t di = read_leb_u32(code, clen, &pc, &ok);
                        (void)read_leb_u32(code, clen, &pc, &ok);
                        if (!ok) break;
                        if (!unreachable) {
                            CHECK_SP(3u);
                            if (!ok) break;
                            cur_sp -= 3u;
                            dec_emit_u32(&d, OP_MEMORY_INIT, di);
                            block_ops++;
                        }
                        break;
                    }
                    case 9: { // data.drop
                        uint32_t di = read_leb_u32(code, clen, &pc, &ok);
                        if (!ok) break;
                        if (!unreachable) {
                            dec_emit_u32(&d, OP_DATA_DROP, di);
                            block_ops++;
                        }
                        break;
                    }
                    case 10: { // memory.copy
                        (void)read_leb_u32(code, clen, &pc, &ok);
                        (void)read_leb_u32(code, clen, &pc, &ok);
                        if (!ok) break;
                        if (!unreachable) {
                            CHECK_SP(3u);
                            if (!ok) break;
                            cur_sp -= 3u;
                            dec_emit_u32(&d, OP_MEMORY_COPY, 0u);
                            block_ops++;
                        }
                        break;
                    }
                    case 11: { // memory.fill
                        (void)read_leb_u32(code, clen, &pc, &ok);
                        if (!ok) break;
                        if (!unreachable) {
                            CHECK_SP(3u);
                            if (!ok) break;
                            cur_sp -= 3u;
                            dec_emit_u32(&d, OP_MEMORY_FILL, 0u);
                            block_ops++;
                        }
                        break;
                    }
                    case 12: { // table.init
                        uint32_t ei = read_leb_u32(code, clen, &pc, &ok);
                        (void)read_leb_u32(code, clen, &pc, &ok);
                        if (!ok) break;
                        if (!unreachable) {
                            CHECK_SP(3u);
                            if (!ok) break;
                            cur_sp -= 3u;
                            dec_emit_u32(&d, OP_TABLE_INIT, ei);
                            block_ops++;
                        }
                        break;
                    }
                    case 13: { // elem.drop
                        uint32_t ei = read_leb_u32(code, clen, &pc, &ok);
                        if (!ok) break;
                        if (!unreachable) {
                            dec_emit_u32(&d, OP_ELEM_DROP, ei);
                            block_ops++;
                        }
                        break;
                    }
                    case 14: { // table.copy
                        (void)read_leb_u32(code, clen, &pc, &ok);
                        (void)read_leb_u32(code, clen, &pc, &ok);
                        if (!ok) break;
                        if (!unreachable) {
                            CHECK_SP(3u);
                            if (!ok) break;
                            cur_sp -= 3u;
                            dec_emit_u32(&d, OP_TABLE_COPY, 0u);
                            block_ops++;
                        }
                        break;
                    }
                    case 15: { // table.grow
                        (void)read_leb_u32(code, clen, &pc, &ok);
                        if (!ok) break;
                        if (!unreachable) {
                            CHECK_SP(2u);
                            if (!ok) break;
                            cur_sp -= 1u;
                            dec_emit_u32(&d, OP_TABLE_GROW, 0u);
                            block_ops++;
                        }
                        break;
                    }
                    case 16: { // table.size
                        (void)read_leb_u32(code, clen, &pc, &ok);
                        if (!ok) break;
                        if (!unreachable) {
                            cur_sp++;
                            TRACK_MAX();
                            dec_emit_u32(&d, OP_TABLE_SIZE, 0u);
                            block_ops++;
                        }
                        break;
                    }
                    case 17: { // table.fill
                        (void)read_leb_u32(code, clen, &pc, &ok);
                        if (!ok) break;
                        if (!unreachable) {
                            CHECK_SP(3u);
                            if (!ok) break;
                            cur_sp -= 3u;
                            dec_emit_u32(&d, OP_TABLE_FILL, 0u);
                            block_ops++;
                        }
                        break;
                    }
                    default: {
                        char msg[96];
                        snprintf(msg, sizeof(msg), "unsupported 0xFC wasm opcode %u", sub);
                        set_err(msg);
                        ok = 0;
                        break;
                    }
                }
                break;
            }
            default: {
                char msg[96];
                snprintf(msg, sizeof(msg), "unsupported wasm opcode 0x%02X", op);
                set_err(msg);
                ok = 0;
                break;
            }
        }
    }

#undef CHECK_SP
#undef TRACK_MAX

    free(d.ctrl);
    free(d.fixups);

    if (!ok || d.oom || d.nctrl != 0u) {
        free(d.insns);
        free(d.brs);
        if (d.oom) set_err("oom decoding wasm function");
        else if (g_last_err[0] == '\0') set_err("malformed wasm function body");
        return 0;
    }

    // Shrink to exact decoded sizes to minimize RAM on large modules
    if (d.ninsns > 0 && d.ninsns < d.insns_cap) {
        WInsn *shrunk = (WInsn *)realloc(d.insns, (size_t)d.ninsns * sizeof(WInsn));
        if (shrunk) d.insns = shrunk;
    }
    if (d.nbrs > 0 && d.nbrs < d.brs_cap) {
        WBrTarget *shrunk_b = (WBrTarget *)realloc(d.brs, (size_t)d.nbrs * sizeof(WBrTarget));
        if (shrunk_b) d.brs = shrunk_b;
    }

    fn->insns = d.insns;
    fn->ninsns = d.ninsns;
    fn->br_targets = d.brs;
    fn->nbr_targets = d.nbrs;
    fn->max_stack = max_stack;
    fn->decoded = 1;
    return 1;
}

static int str_eq(const char *s, uint32_t slen, const char *lit) {
    size_t llen = strlen(lit);
    return slen == llen && memcmp(s, lit, llen) == 0;
}

static ImportKind classify_import(const char *mod, uint32_t mlen, const char *name, uint32_t nlen) {
    if (str_eq(mod, mlen, "towncrier") && str_eq(name, nlen, "tc_host_call")) {
        return IMP_HOST_CALL;
    }
    if (str_eq(mod, mlen, "wasi_snapshot_preview1")) {
        if (str_eq(name, nlen, "fd_write")) return IMP_WASI_FD_WRITE;
        if (str_eq(name, nlen, "fd_read")) return IMP_WASI_FD_READ;
        if (str_eq(name, nlen, "fd_close")) return IMP_WASI_FD_CLOSE;
        if (str_eq(name, nlen, "fd_fdstat_get")) return IMP_WASI_FD_FDSTAT_GET;
        if (str_eq(name, nlen, "fd_fdstat_set_flags")) return IMP_WASI_FD_FDSTAT_SET_FLAGS;
        if (str_eq(name, nlen, "fd_fdstat_set_rights")) return IMP_WASI_FD_FDSTAT_SET_RIGHTS;
        if (str_eq(name, nlen, "fd_filestat_get")) return IMP_WASI_FD_FILESTAT_GET;
        if (str_eq(name, nlen, "fd_filestat_set_size")) return IMP_WASI_FD_FILESTAT_SET_SIZE;
        if (str_eq(name, nlen, "fd_filestat_set_times")) return IMP_WASI_FD_FILESTAT_SET_TIMES;
        if (str_eq(name, nlen, "fd_prestat_get")) return IMP_WASI_FD_PRESTAT_GET;
        if (str_eq(name, nlen, "fd_prestat_dir_name")) return IMP_WASI_FD_PRESTAT_DIR_NAME;
        if (str_eq(name, nlen, "fd_seek")) return IMP_WASI_FD_SEEK;
        if (str_eq(name, nlen, "fd_tell")) return IMP_WASI_FD_TELL;
        if (str_eq(name, nlen, "fd_sync") || str_eq(name, nlen, "fd_datasync")) return IMP_WASI_FD_SYNC;
        if (str_eq(name, nlen, "fd_pread")) return IMP_WASI_FD_PREAD;
        if (str_eq(name, nlen, "fd_pwrite")) return IMP_WASI_FD_PWRITE;
        if (str_eq(name, nlen, "fd_readdir")) return IMP_WASI_FD_READDIR;
        if (str_eq(name, nlen, "fd_advise")) return IMP_WASI_FD_ADVISE;
        if (str_eq(name, nlen, "fd_allocate")) return IMP_WASI_FD_ALLOCATE;
        if (str_eq(name, nlen, "fd_renumber")) return IMP_WASI_FD_RENUMBER;
        if (str_eq(name, nlen, "clock_time_get")) return IMP_WASI_CLOCK_TIME_GET;
        if (str_eq(name, nlen, "clock_res_get")) return IMP_WASI_CLOCK_RES_GET;
        if (str_eq(name, nlen, "random_get")) return IMP_WASI_RANDOM_GET;
        if (str_eq(name, nlen, "args_sizes_get")) return IMP_WASI_ARGS_SIZES_GET;
        if (str_eq(name, nlen, "args_get")) return IMP_WASI_ARGS_GET;
        if (str_eq(name, nlen, "environ_sizes_get")) return IMP_WASI_ENVIRON_SIZES_GET;
        if (str_eq(name, nlen, "environ_get")) return IMP_WASI_ENVIRON_GET;
        if (str_eq(name, nlen, "poll_oneoff")) return IMP_WASI_POLL_ONEOFF;
        if (str_eq(name, nlen, "sched_yield")) return IMP_WASI_SCHED_YIELD;
        if (str_eq(name, nlen, "proc_exit")) return IMP_WASI_PROC_EXIT;
        if (str_eq(name, nlen, "proc_raise")) return IMP_WASI_PROC_RAISE;
        if (nlen >= 5 && memcmp(name, "path_", 5) == 0) return IMP_WASI_PATH_DENIED;
        if (nlen >= 5 && memcmp(name, "sock_", 5) == 0) return IMP_WASI_SOCK_DENIED;
    }
    return IMP_UNKNOWN;
}

static void free_inst(WasmInst *inst) {
    if (!inst) return;
    if (inst->types) {
        for (uint32_t i = 0; i < inst->ntypes; i++) {
            free(inst->types[i].params);
            free(inst->types[i].results);
        }
        free(inst->types);
    }
    if (inst->funcs) {
        for (uint32_t i = 0; i < inst->nfuncs; i++) {
            free(inst->funcs[i].insns);
            free(inst->funcs[i].br_targets);
        }
        free(inst->funcs);
    }
    free(inst->table);
    free(inst->mem);
    free(inst->globals);
    if (inst->data_segs) {
        for (uint32_t i = 0; i < inst->ndata; i++) free(inst->data_segs[i].bytes);
        free(inst->data_segs);
    }
    if (inst->elem_segs) {
        for (uint32_t i = 0; i < inst->nelems; i++) free(inst->elem_segs[i].funcs);
        free(inst->elem_segs);
    }
    free(inst->stack);
    free(inst->locals);
    free(inst->frames);
    free(inst->log_buf);
    free(inst->wasm_copy);
    memset(inst, 0, sizeof(*inst));
}

static int mem_bounds_ok(const WasmInst *inst, uint64_t addr, uint64_t sz) {
    if (!inst->mem) return sz == 0;
    uint64_t total = (uint64_t)inst->mem_pages * TC_WASM_PAGE_SIZE;
    return addr <= total && sz <= total - addr;
}

static int mem_grow(WasmInst *inst, uint32_t delta, int32_t *old_pages_out) {
    uint32_t old_p = inst->mem_pages;
    if (delta == 0) { *old_pages_out = (int32_t)old_p; return 1; }
    uint64_t new_p = (uint64_t)old_p + (uint64_t)delta;
    if (new_p > inst->sandbox_max_pages || new_p > inst->mem_max_pages || new_p > 65536u) {
        *old_pages_out = -1;
        return 1;
    }
    uint8_t *nm = (uint8_t *)realloc(inst->mem, (size_t)(new_p * TC_WASM_PAGE_SIZE));
    if (!nm) { *old_pages_out = -1; return 1; }
    memset(nm + (size_t)old_p * TC_WASM_PAGE_SIZE, 0, (size_t)delta * TC_WASM_PAGE_SIZE);
    inst->mem = nm;
    inst->mem_pages = (uint32_t)new_p;
    *old_pages_out = (int32_t)old_p;
    return 1;
}

static uint64_t host_monotonic_or_wall_ns(int clock_id) {
#ifdef _WIN32
    if (clock_id == 0) {
        FILETIME ft;
        GetSystemTimeAsFileTime(&ft);
        uint64_t t = (((uint64_t)ft.dwHighDateTime) << 32) | ft.dwLowDateTime;
        return (t - 116444736000000000ULL) * 100ULL;
    }
    LARGE_INTEGER freq, ctr;
    QueryPerformanceFrequency(&freq);
    QueryPerformanceCounter(&ctr);
    return (uint64_t)(((double)ctr.QuadPart / (double)freq.QuadPart) * 1e9);
#else
    struct timespec ts;
    clock_gettime(clock_id == 0 ? CLOCK_REALTIME : CLOCK_MONOTONIC, &ts);
    return (uint64_t)ts.tv_sec * 1000000000ULL + (uint64_t)ts.tv_nsec;
#endif
}

static void host_random_bytes(uint8_t *dst, uint32_t len) {
#ifdef _WIN32
    if (len > 0) (void)BCryptGenRandom(NULL, dst, len, BCRYPT_USE_SYSTEM_PREFERRED_RNG);
#else
    FILE *f = fopen("/dev/urandom", "rb");
    if (f) {
        size_t got = fread(dst, 1, len, f);
        fclose(f);
        if (got == (size_t)len) return;
        for (size_t i = got; i < (size_t)len; i++) dst[i] = (uint8_t)(rand() & 0xFF);
        return;
    }
    for (uint32_t i = 0; i < len; i++) dst[i] = (uint8_t)(rand() & 0xFF);
#endif
}

static int exec_wasi(WasmInst *inst, ImportKind kind, uint32_t nparams, const WVal *args, WVal *ret_out, int *has_ret) {
    *has_ret = 1;
    switch (kind) {
        case IMP_WASI_FD_WRITE: {
            if (nparams < 4) return 0;
            uint32_t fd = as_u32(args[0]);
            uint32_t iovs = as_u32(args[1]);
            uint32_t iovs_len = as_u32(args[2]);
            uint32_t nwritten_ptr = as_u32(args[3]);
            if (fd != 1u && fd != 2u) { *ret_out = w_i32(8); return 1; } // EBADF
            uint32_t written = 0;
            for (uint32_t i = 0; i < iovs_len; i++) {
                uint64_t off = (uint64_t)iovs + (uint64_t)i * 8u;
                if (!mem_bounds_ok(inst, off, 8u)) { *ret_out = w_i32(21); return 1; }
                uint32_t ptr = 0, blen = 0;
                memcpy(&ptr, inst->mem + off, 4);
                memcpy(&blen, inst->mem + off + 4, 4);
                if (!mem_bounds_ok(inst, ptr, blen)) { *ret_out = w_i32(21); return 1; }
                append_log(inst, inst->mem + ptr, blen);
                written += blen;
            }
            if (mem_bounds_ok(inst, nwritten_ptr, 4u)) memcpy(inst->mem + nwritten_ptr, &written, 4);
            *ret_out = w_i32(0);
            return 1;
        }
        case IMP_WASI_FD_READ: {
            if (nparams >= 4 && mem_bounds_ok(inst, as_u32(args[3]), 4u)) {
                uint32_t z = 0;
                memcpy(inst->mem + as_u32(args[3]), &z, 4);
            }
            *ret_out = w_i32(0);
            return 1;
        }
        case IMP_WASI_FD_CLOSE:
        case IMP_WASI_FD_SYNC:
        case IMP_WASI_FD_ADVISE:
        case IMP_WASI_SCHED_YIELD:
            *ret_out = w_i32(0);
            return 1;
        case IMP_WASI_FD_FDSTAT_GET: {
            if (nparams >= 2) {
                uint32_t fd = as_u32(args[0]);
                if (fd > 2u) { *ret_out = w_i32(8); return 1; }
                if (mem_bounds_ok(inst, as_u32(args[1]), 24u)) {
                    memset(inst->mem + as_u32(args[1]), 0, 24u);
                    inst->mem[as_u32(args[1])] = 2; // character device
                }
            }
            *ret_out = w_i32(0);
            return 1;
        }
        case IMP_WASI_FD_FDSTAT_SET_FLAGS:
        case IMP_WASI_FD_FDSTAT_SET_RIGHTS:
            *ret_out = w_i32(0);
            return 1;
        case IMP_WASI_FD_FILESTAT_GET: {
            if (nparams >= 2) {
                uint32_t fd = as_u32(args[0]);
                if (fd > 2u) { *ret_out = w_i32(8); return 1; }
                if (mem_bounds_ok(inst, as_u32(args[1]), 64u)) {
                    memset(inst->mem + as_u32(args[1]), 0, 64u);
                    inst->mem[as_u32(args[1]) + 16u] = 2; // character device filetype
                }
            }
            *ret_out = w_i32(0);
            return 1;
        }
        case IMP_WASI_FD_FILESTAT_SET_SIZE:
        case IMP_WASI_FD_FILESTAT_SET_TIMES:
        case IMP_WASI_FD_PRESTAT_GET:
        case IMP_WASI_FD_PRESTAT_DIR_NAME:
        case IMP_WASI_FD_PREAD:
        case IMP_WASI_FD_PWRITE:
        case IMP_WASI_FD_READDIR:
        case IMP_WASI_FD_RENUMBER:
            *ret_out = w_i32(8); // EBADF
            return 1;
        case IMP_WASI_FD_SEEK:
        case IMP_WASI_FD_TELL:
            *ret_out = w_i32(70); // ESPIPE
            return 1;
        case IMP_WASI_FD_ALLOCATE:
        case IMP_WASI_SOCK_DENIED:
        case IMP_WASI_PROC_RAISE:
            *ret_out = w_i32(52); // ENOSYS
            return 1;
        case IMP_WASI_PATH_DENIED:
            *ret_out = w_i32(44); // ENOENT
            return 1;
        case IMP_WASI_CLOCK_TIME_GET: {
            if (nparams >= 3 && mem_bounds_ok(inst, as_u32(args[2]), 8u)) {
                uint64_t ns = host_monotonic_or_wall_ns((int)as_u32(args[0]));
                memcpy(inst->mem + as_u32(args[2]), &ns, 8);
            }
            *ret_out = w_i32(0);
            return 1;
        }
        case IMP_WASI_CLOCK_RES_GET: {
            if (nparams >= 2 && mem_bounds_ok(inst, as_u32(args[1]), 8u)) {
                uint64_t res = 1000ULL;
                memcpy(inst->mem + as_u32(args[1]), &res, 8);
            }
            *ret_out = w_i32(0);
            return 1;
        }
        case IMP_WASI_RANDOM_GET: {
            if (nparams >= 2) {
                uint32_t ptr = as_u32(args[0]), rlen = as_u32(args[1]);
                if (!mem_bounds_ok(inst, ptr, rlen)) { *ret_out = w_i32(21); return 1; }
                host_random_bytes(inst->mem + ptr, rlen);
            }
            *ret_out = w_i32(0);
            return 1;
        }
        case IMP_WASI_ARGS_SIZES_GET:
        case IMP_WASI_ENVIRON_SIZES_GET: {
            if (nparams >= 2) {
                uint32_t z = 0;
                if (mem_bounds_ok(inst, as_u32(args[0]), 4u)) memcpy(inst->mem + as_u32(args[0]), &z, 4);
                if (mem_bounds_ok(inst, as_u32(args[1]), 4u)) memcpy(inst->mem + as_u32(args[1]), &z, 4);
            }
            *ret_out = w_i32(0);
            return 1;
        }
        case IMP_WASI_ARGS_GET:
        case IMP_WASI_ENVIRON_GET:
            *ret_out = w_i32(0);
            return 1;
        case IMP_WASI_POLL_ONEOFF: {
            if (nparams >= 4) {
                uint32_t in_ptr = as_u32(args[0]);
                uint32_t out_ptr = as_u32(args[1]);
                uint32_t nsubs = as_u32(args[2]);
                uint32_t nev_ptr = as_u32(args[3]);
                uint32_t written_ev = 0;
                for (uint32_t i = 0; i < nsubs; i++) {
                    uint64_t soff = (uint64_t)in_ptr + (uint64_t)i * 48u;
                    uint64_t eoff = (uint64_t)out_ptr + (uint64_t)i * 32u;
                    if (!mem_bounds_ok(inst, soff, 48u) || !mem_bounds_ok(inst, eoff, 32u)) {
                        *ret_out = w_i32(21);
                        return 1;
                    }
                    uint64_t userdata = 0;
                    memcpy(&userdata, inst->mem + soff, 8);
                    uint8_t ev_type = inst->mem[soff + 8u];
                    memset(inst->mem + eoff, 0, 32u);
                    memcpy(inst->mem + eoff, &userdata, 8);
                    inst->mem[eoff + 10u] = ev_type;
                    written_ev++;
                }
                if (mem_bounds_ok(inst, nev_ptr, 4u)) memcpy(inst->mem + nev_ptr, &written_ev, 4);
            }
            *ret_out = w_i32(0);
            return 1;
        }
        case IMP_WASI_PROC_EXIT: {
            inst->exited = 1;
            inst->exit_code = nparams >= 1 ? as_i32(args[0]) : 0;
            inst->poisoned = 1;
            inst->running = 0;
            *has_ret = 0;
            char msg[96];
            snprintf(msg, sizeof(msg), "wasm guest called proc_exit(%d)", (int)inst->exit_code);
            set_err(msg);
            return 1;
        }
        default:
            set_err("unsupported imported function called");
            return 0;
    }
}

static int push_frame(WasmInst *inst, uint32_t func_idx, const WVal *args) {
    if (func_idx >= inst->nfuncs) { set_err("invalid function index"); return 0; }
    WFunc *fn = &inst->funcs[func_idx];
    if (fn->is_import) { set_err("cannot enter imported function directly"); return 0; }
    if (!fn->decoded) {
        if (!decode_func(inst, func_idx)) return 0;
    }
    if (inst->fp >= TC_WASM_FRAMES_CAP) { set_err("wasm call stack overflow"); return 0; }
    uint32_t ntot = fn->nlocals_total;
    if (inst->lp + ntot > TC_WASM_LOCALS_CAP) { set_err("wasm locals overflow"); return 0; }
    if (inst->sp + fn->max_stack + 8u >= TC_WASM_STACK_CAP) { set_err("wasm operand stack overflow"); return 0; }

    WFrame *fr = &inst->frames[inst->fp++];
    fr->func_idx = func_idx;
    fr->pc = 0u;
    fr->sp_base = inst->sp;
    fr->lp_base = inst->lp;
    fr->nresults = fn->nresults;

    WVal *loc = inst->locals + inst->lp;
    for (uint32_t i = 0; i < fn->nparams; i++) loc[i] = args[i];
    if (fn->nlocals > 0) memset(loc + fn->nparams, 0, (size_t)fn->nlocals * sizeof(WVal));
    inst->lp += ntot;
    return 1;
}

static int64_t eval_const_expr(WasmInst *inst, const uint8_t *buf, uint32_t len, uint32_t *pos, int *ok) {
    int64_t val = 0;
    while (*pos < len && *ok) {
        uint8_t op = buf[(*pos)++];
        if (op == 0x0B) return val;
        else if (op == 0x41) val = read_leb_i32(buf, len, pos, ok);
        else if (op == 0x42) val = read_leb_i64(buf, len, pos, ok);
        else if (op == 0x43) { uint32_t u = 0; if (*pos + 4 > len) { *ok = 0; return 0; } memcpy(&u, buf + *pos, 4); *pos += 4; val = u; }
        else if (op == 0x44) { uint64_t u = 0; if (*pos + 8 > len) { *ok = 0; return 0; } memcpy(&u, buf + *pos, 8); *pos += 8; val = (int64_t)u; }
        else if (op == 0x23) {
            uint32_t gi = read_leb_u32(buf, len, pos, ok);
            if (gi < inst->nglobals) val = (int64_t)inst->globals[gi].val.bits;
        } else if (op == 0xD0) {
            (void)read_leb_i32(buf, len, pos, ok);
            val = (int64_t)0xFFFFFFFFu;
        } else if (op == 0xD2) {
            val = (int64_t)read_leb_u32(buf, len, pos, ok);
        } else { *ok = 0; return 0; }
    }
    *ok = 0;
    return 0;
}

// =========================================================================
// Hot Execution Loop: Direct-Threaded Computed Goto (with Switch Fallback)
// =========================================================================

static int run_loop_impl(WasmInst *inst, const void *const **table_out) {
#if TC_USE_COMPUTED_GOTO
    __extension__ static const void *const dispatch_table[OP_COUNT] = {
#define TC_DEF_OP_TBL(name) [OP_##name] = &&L_##name,
        TC_WASM_OP_LIST(TC_DEF_OP_TBL)
#undef TC_DEF_OP_TBL
    };
    if (TC_UNLIKELY(table_out != NULL)) {
        *table_out = dispatch_table;
        return 0;
    }
#else
    (void)table_out;
#endif

    if (TC_UNLIKELY(!inst || !inst->running || inst->fp == 0)) {
        return 0;
    }

    uint64_t fuel_used = inst->fuel_used;
    uint64_t fuel_limit = inst->fuel_limit;
    uint64_t deadline_ns = inst->deadline_ns;
    uint64_t lim_stop = (fuel_limit == UINT64_MAX) ? UINT64_MAX : (fuel_limit + 1ULL);
    uint64_t fuel_stop = lim_stop;
    if (deadline_ns != 0) {
        if (TC_UNLIKELY(host_monotonic_or_wall_ns(1) >= deadline_ns)) {
            inst->running = 0;
            inst->poisoned = 1;
            set_err("wasm wall-clock timeout exceeded");
            return -1;
        }
        uint64_t next_stop = (fuel_used <= UINT64_MAX - TC_WASM_DEADLINE_STEP)
            ? (fuel_used + TC_WASM_DEADLINE_STEP) : UINT64_MAX;
        if (next_stop < fuel_stop) fuel_stop = next_stop;
    }

    WFrame *fr = &inst->frames[inst->fp - 1u];
    WFunc *fn = &inst->funcs[fr->func_idx];
    const WInsn *code_base = fn->insns;
    const WInsn *pc = code_base + fr->pc;
    WVal *sp = inst->stack + inst->sp;
    WVal *locals = inst->locals + fr->lp_base;
    WGlobal *globals = inst->globals;
    uint8_t *mem_base = inst->mem;
    uint64_t mem_size = (uint64_t)inst->mem_pages * TC_WASM_PAGE_SIZE;
    WInsn ins;

#define METER_FUEL(cost_expr) do { \
    fuel_used += (uint64_t)(cost_expr); \
    if (TC_UNLIKELY(fuel_used >= fuel_stop)) { \
        if (fuel_used > fuel_limit) { \
            set_err("wasm fuel limit exceeded"); \
            goto trap_poison; \
        } \
        if (deadline_ns != 0) { \
            if (host_monotonic_or_wall_ns(1) >= deadline_ns) { \
                set_err("wasm wall-clock timeout exceeded"); \
                goto trap_poison; \
            } \
            uint64_t next_s = (fuel_used <= UINT64_MAX - TC_WASM_DEADLINE_STEP) \
                ? (fuel_used + TC_WASM_DEADLINE_STEP) : UINT64_MAX; \
            fuel_stop = (next_s < lim_stop) ? next_s : lim_stop; \
        } else { \
            fuel_stop = lim_stop; \
        } \
    } \
} while (0)

#if TC_USE_COMPUTED_GOTO
#define NEXT() do { ins = *pc++; goto *ins.handler; } while (0)
#define OP_CASE(name) L_##name:
    NEXT();
#else
#define NEXT() goto next_insn
#define OP_CASE(name) case OP_##name:
next_insn:
    ins = *pc++;
    switch ((WOp)ins.op) {
#endif

    OP_CASE(UNREACHABLE) {
        set_err("wasm trap: unreachable");
        goto trap_poison;
    }

    OP_CASE(JMP) {
        pc = code_base + ins.imm.p.a;
        NEXT();
    }

    OP_CASE(JMP_BACK) {
        METER_FUEL(ins.imm.p.b);
        pc = code_base + ins.imm.p.a;
        NEXT();
    }

    OP_CASE(BR_IF_ZERO) {
        uint32_t cond = (uint32_t)(--sp)->bits;
        if (!cond) pc = code_base + ins.imm.p.a;
        NEXT();
    }

    OP_CASE(BR_IF) {
        uint32_t cond = (uint32_t)(--sp)->bits;
        if (cond) pc = code_base + ins.imm.p.a;
        NEXT();
    }

    OP_CASE(BR_IF_BACK) {
        uint32_t cond = (uint32_t)(--sp)->bits;
        if (cond) {
            METER_FUEL(ins.imm.p.b);
            pc = code_base + ins.imm.p.a;
        }
        NEXT();
    }

    OP_CASE(BR_UNWIND) {
        const WBrTarget *t = &fn->br_targets[ins.imm.p.a];
        uint32_t ar = t->ar;
        if (ar == 0u) {
            sp -= t->drop;
        } else if (ar == 1u) {
            WVal v = sp[-1];
            sp -= t->drop;
            sp[-1] = v;
        } else {
            memmove(sp - t->drop - ar, sp - ar, (size_t)ar * sizeof(WVal));
            sp -= t->drop;
        }
        if (t->flags & TC_BR_FLAG_BACK) {
            METER_FUEL(t->fuel_cost);
        }
        pc = code_base + t->target_pc;
        NEXT();
    }

    OP_CASE(BR_IF_UNWIND) {
        uint32_t cond = (uint32_t)(--sp)->bits;
        if (cond) {
            const WBrTarget *t = &fn->br_targets[ins.imm.p.a];
            uint32_t ar = t->ar;
            if (ar == 0u) {
                sp -= t->drop;
            } else if (ar == 1u) {
                WVal v = sp[-1];
                sp -= t->drop;
                sp[-1] = v;
            } else {
                memmove(sp - t->drop - ar, sp - ar, (size_t)ar * sizeof(WVal));
                sp -= t->drop;
            }
            if (t->flags & TC_BR_FLAG_BACK) {
                METER_FUEL(t->fuel_cost);
            }
            pc = code_base + t->target_pc;
        }
        NEXT();
    }

    OP_CASE(BR_TABLE) {
        uint32_t idx = (uint32_t)(--sp)->bits;
        uint32_t off = ins.imm.p.a;
        uint32_t cnt = ins.imm.p.b;
        const WBrTarget *t = &fn->br_targets[off + (idx < cnt ? idx : cnt)];
        if (TC_UNLIKELY((t->flags | t->drop) != 0u)) {
            if (t->flags & TC_BR_FLAG_RETURN) goto do_return;
            if (t->drop) {
                uint32_t ar = t->ar;
                if (ar == 0u) {
                    sp -= t->drop;
                } else if (ar == 1u) {
                    WVal v = sp[-1];
                    sp -= t->drop;
                    sp[-1] = v;
                } else {
                    memmove(sp - t->drop - ar, sp - ar, (size_t)ar * sizeof(WVal));
                    sp -= t->drop;
                }
            }
            if (t->flags & TC_BR_FLAG_BACK) {
                METER_FUEL(t->fuel_cost);
            }
        }
        pc = code_base + t->target_pc;
        NEXT();
    }

    OP_CASE(RET_IF) {
        uint32_t cond = (uint32_t)(--sp)->bits;
        if (cond) goto do_return;
        NEXT();
    }

    OP_CASE(RETURN) {
    do_return:;
        uint32_t nr = fr->nresults;
        WVal *dst = inst->stack + fr->sp_base;
        if (nr == 0u) {
            sp = dst;
        } else if (nr == 1u) {
            WVal r0 = sp[-1];
            sp = dst;
            *sp++ = r0;
        } else {
            memmove(dst, sp - nr, (size_t)nr * sizeof(WVal));
            sp = dst + nr;
        }
        inst->lp = fr->lp_base;
        inst->fp--;
        if (TC_UNLIKELY(inst->fp == 0u)) {
            inst->sp = (uint32_t)(sp - inst->stack);
            inst->fuel_used = fuel_used;
            inst->running = 0;
            if (inst->sp > 0u) {
                inst->last_result_u64 = inst->stack[--inst->sp].bits;
            }
            return 0;
        }
        fr = &inst->frames[inst->fp - 1u];
        fn = &inst->funcs[fr->func_idx];
        code_base = fn->insns;
        pc = code_base + fr->pc;
        locals = inst->locals + fr->lp_base;
        NEXT();
    }

    OP_CASE(CALL) {
        METER_FUEL(ins.imm.p.b);
        uint32_t fidx = ins.imm.p.a;
        WFunc *cf = &inst->funcs[fidx];
        if (TC_LIKELY(!cf->is_import)) {
            if (TC_UNLIKELY(!cf->decoded)) {
                if (!decode_func(inst, fidx)) goto trap_poison;
            }
            if (TC_UNLIKELY(inst->fp >= TC_WASM_FRAMES_CAP)) {
                set_err("wasm call stack overflow");
                goto trap_poison;
            }
            uint32_t np = cf->nparams;
            uint32_t ntot = cf->nlocals_total;
            if (TC_UNLIKELY(inst->lp + ntot > TC_WASM_LOCALS_CAP)) {
                set_err("wasm locals overflow");
                goto trap_poison;
            }
            sp -= np;
            uint32_t new_sp_base = (uint32_t)(sp - inst->stack);
            if (TC_UNLIKELY(new_sp_base + cf->max_stack + 8u >= TC_WASM_STACK_CAP)) {
                set_err("wasm operand stack overflow");
                goto trap_poison;
            }
            fr->pc = (uint32_t)(pc - code_base);
            WVal *new_locals = inst->locals + inst->lp;
            for (uint32_t i = 0; i < np; i++) new_locals[i] = sp[i];
            if (cf->nlocals > 0u) memset(new_locals + np, 0, (size_t)cf->nlocals * sizeof(WVal));
            fr = &inst->frames[inst->fp++];
            fr->func_idx = fidx;
            fr->pc = 0u;
            fr->sp_base = new_sp_base;
            fr->lp_base = inst->lp;
            fr->nresults = cf->nresults;
            inst->lp += ntot;
            fn = cf;
            code_base = cf->insns;
            pc = code_base;
            locals = new_locals;
            NEXT();
        }
        // Imported function (host call or WASI)
        uint32_t np = cf->nparams;
        sp -= np;
        if (cf->imp_kind == IMP_HOST_CALL) {
            if (np < 4u) {
                set_err("tc_host_call needs 4 args");
                goto trap_poison;
            }
            inst->pending_req_ptr = as_i32(sp[0]);
            inst->pending_req_len = as_i32(sp[1]);
            inst->pending_resp_ptr = as_i32(sp[2]);
            inst->pending_resp_cap = as_i32(sp[3]);
            fr->pc = (uint32_t)(pc - code_base);
            inst->sp = (uint32_t)(sp - inst->stack);
            inst->fuel_used = fuel_used;
            inst->yielded_host = 1;
            return 1;
        }
        {
            WVal rv = {0};
            int has_rv = 0;
            if (!exec_wasi(inst, cf->imp_kind, np, sp, &rv, &has_rv)) {
                goto trap_poison;
            }
            if (inst->exited || !inst->running) {
                goto trap_poison;
            }
            if (has_rv && cf->nresults > 0u) *sp++ = rv;
        }
        NEXT();
    }

    OP_CASE(CALL_INDIRECT) {
        METER_FUEL(ins.imm.p.b);
        uint32_t expect_ty = ins.imm.p.a;
        uint32_t elem = (uint32_t)(--sp)->bits;
        if (TC_UNLIKELY(elem >= inst->table_len)) {
            set_err("wasm trap: invalid indirect call index");
            goto trap_poison;
        }
        uint32_t fidx = inst->table[elem];
        if (TC_UNLIKELY(fidx >= inst->nfuncs)) {
            set_err("wasm trap: invalid indirect call index");
            goto trap_poison;
        }
        WFunc *cf = &inst->funcs[fidx];
        if (TC_UNLIKELY(cf->type_idx != expect_ty &&
                        !types_equal(&inst->types[expect_ty], &inst->types[cf->type_idx]))) {
            set_err("wasm trap: indirect call type mismatch");
            goto trap_poison;
        }
        if (TC_LIKELY(!cf->is_import)) {
            if (TC_UNLIKELY(!cf->decoded)) {
                if (!decode_func(inst, fidx)) goto trap_poison;
            }
            if (TC_UNLIKELY(inst->fp >= TC_WASM_FRAMES_CAP)) {
                set_err("wasm call stack overflow");
                goto trap_poison;
            }
            uint32_t np = cf->nparams;
            uint32_t ntot = cf->nlocals_total;
            if (TC_UNLIKELY(inst->lp + ntot > TC_WASM_LOCALS_CAP)) {
                set_err("wasm locals overflow");
                goto trap_poison;
            }
            sp -= np;
            uint32_t new_sp_base = (uint32_t)(sp - inst->stack);
            if (TC_UNLIKELY(new_sp_base + cf->max_stack + 8u >= TC_WASM_STACK_CAP)) {
                set_err("wasm operand stack overflow");
                goto trap_poison;
            }
            fr->pc = (uint32_t)(pc - code_base);
            WVal *new_locals = inst->locals + inst->lp;
            for (uint32_t i = 0; i < np; i++) new_locals[i] = sp[i];
            if (cf->nlocals > 0u) memset(new_locals + np, 0, (size_t)cf->nlocals * sizeof(WVal));
            fr = &inst->frames[inst->fp++];
            fr->func_idx = fidx;
            fr->pc = 0u;
            fr->sp_base = new_sp_base;
            fr->lp_base = inst->lp;
            fr->nresults = cf->nresults;
            inst->lp += ntot;
            fn = cf;
            code_base = cf->insns;
            pc = code_base;
            locals = new_locals;
            NEXT();
        }
        uint32_t np = cf->nparams;
        sp -= np;
        if (cf->imp_kind == IMP_HOST_CALL) {
            if (np < 4u) {
                set_err("tc_host_call needs 4 args");
                goto trap_poison;
            }
            inst->pending_req_ptr = as_i32(sp[0]);
            inst->pending_req_len = as_i32(sp[1]);
            inst->pending_resp_ptr = as_i32(sp[2]);
            inst->pending_resp_cap = as_i32(sp[3]);
            fr->pc = (uint32_t)(pc - code_base);
            inst->sp = (uint32_t)(sp - inst->stack);
            inst->fuel_used = fuel_used;
            inst->yielded_host = 1;
            return 1;
        }
        {
            WVal rv = {0};
            int has_rv = 0;
            if (!exec_wasi(inst, cf->imp_kind, np, sp, &rv, &has_rv)) {
                goto trap_poison;
            }
            if (inst->exited || !inst->running) {
                goto trap_poison;
            }
            if (has_rv && cf->nresults > 0u) *sp++ = rv;
        }
        NEXT();
    }

    OP_CASE(DROP) {
        sp--;
        NEXT();
    }

    OP_CASE(SELECT) {
        if ((uint32_t)sp[-1].bits == 0u) sp[-3] = sp[-2];
        sp -= 2;
        NEXT();
    }

    OP_CASE(LOCAL_GET) {
        *sp++ = locals[ins.imm.u32];
        NEXT();
    }

    OP_CASE(LOCAL_SET) {
        locals[ins.imm.u32] = *--sp;
        NEXT();
    }

    OP_CASE(LOCAL_TEE) {
        locals[ins.imm.u32] = sp[-1];
        NEXT();
    }

    OP_CASE(GLOBAL_GET) {
        *sp++ = globals[ins.imm.u32].val;
        NEXT();
    }

    OP_CASE(GLOBAL_SET) {
        globals[ins.imm.u32].val = *--sp;
        NEXT();
    }

    OP_CASE(TABLE_GET) {
        uint32_t idx = (uint32_t)sp[-1].bits;
        if (TC_UNLIKELY(idx >= inst->table_len)) {
            set_err("table.get oob");
            goto trap_poison;
        }
        sp[-1].bits = inst->table[idx];
        NEXT();
    }

    OP_CASE(TABLE_SET) {
        uint32_t val = (uint32_t)sp[-1].bits;
        uint32_t idx = (uint32_t)sp[-2].bits;
        sp -= 2;
        if (TC_UNLIKELY(idx >= inst->table_len)) {
            set_err("table.set oob");
            goto trap_poison;
        }
        inst->table[idx] = val;
        NEXT();
    }

    // Memory loads
    OP_CASE(LOAD_U32) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-1].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 4u > mem_size)) goto trap_oob_load;
        uint32_t u;
        memcpy(&u, mem_base + addr, 4);
        sp[-1].bits = u;
        NEXT();
    }

    OP_CASE(LOAD_U64) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-1].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 8u > mem_size)) goto trap_oob_load;
        uint64_t u;
        memcpy(&u, mem_base + addr, 8);
        sp[-1].bits = u;
        NEXT();
    }

    OP_CASE(LOAD_I8_32) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-1].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 1u > mem_size)) goto trap_oob_load;
        sp[-1].bits = (uint32_t)(int32_t)(int8_t)mem_base[addr];
        NEXT();
    }

    OP_CASE(LOAD_U8_32) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-1].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 1u > mem_size)) goto trap_oob_load;
        sp[-1].bits = (uint32_t)mem_base[addr];
        NEXT();
    }

    OP_CASE(LOAD_I16_32) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-1].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 2u > mem_size)) goto trap_oob_load;
        int16_t s;
        memcpy(&s, mem_base + addr, 2);
        sp[-1].bits = (uint32_t)(int32_t)s;
        NEXT();
    }

    OP_CASE(LOAD_U16_32) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-1].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 2u > mem_size)) goto trap_oob_load;
        uint16_t u;
        memcpy(&u, mem_base + addr, 2);
        sp[-1].bits = (uint32_t)u;
        NEXT();
    }

    OP_CASE(LOAD_I8_64) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-1].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 1u > mem_size)) goto trap_oob_load;
        sp[-1].bits = (uint64_t)(int64_t)(int8_t)mem_base[addr];
        NEXT();
    }

    OP_CASE(LOAD_U8_64) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-1].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 1u > mem_size)) goto trap_oob_load;
        sp[-1].bits = (uint64_t)mem_base[addr];
        NEXT();
    }

    OP_CASE(LOAD_I16_64) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-1].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 2u > mem_size)) goto trap_oob_load;
        int16_t s;
        memcpy(&s, mem_base + addr, 2);
        sp[-1].bits = (uint64_t)(int64_t)s;
        NEXT();
    }

    OP_CASE(LOAD_U16_64) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-1].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 2u > mem_size)) goto trap_oob_load;
        uint16_t u;
        memcpy(&u, mem_base + addr, 2);
        sp[-1].bits = (uint64_t)u;
        NEXT();
    }

    OP_CASE(LOAD_I32_64) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-1].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 4u > mem_size)) goto trap_oob_load;
        int32_t s;
        memcpy(&s, mem_base + addr, 4);
        sp[-1].bits = (uint64_t)(int64_t)s;
        NEXT();
    }

    OP_CASE(LOAD_U32_64) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-1].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 4u > mem_size)) goto trap_oob_load;
        uint32_t u;
        memcpy(&u, mem_base + addr, 4);
        sp[-1].bits = (uint64_t)u;
        NEXT();
    }

    // Memory stores
    OP_CASE(STORE_1) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-2].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 1u > mem_size)) goto trap_oob_store;
        mem_base[addr] = (uint8_t)sp[-1].bits;
        sp -= 2;
        NEXT();
    }

    OP_CASE(STORE_2) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-2].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 2u > mem_size)) goto trap_oob_store;
        uint16_t v = (uint16_t)sp[-1].bits;
        memcpy(mem_base + addr, &v, 2);
        sp -= 2;
        NEXT();
    }

    OP_CASE(STORE_4) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-2].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 4u > mem_size)) goto trap_oob_store;
        uint32_t v = (uint32_t)sp[-1].bits;
        memcpy(mem_base + addr, &v, 4);
        sp -= 2;
        NEXT();
    }

    OP_CASE(STORE_8) {
        uint64_t addr = (uint64_t)(uint32_t)sp[-2].bits + (uint64_t)ins.imm.u32;
        if (TC_UNLIKELY(addr + 8u > mem_size)) goto trap_oob_store;
        uint64_t v = sp[-1].bits;
        memcpy(mem_base + addr, &v, 8);
        sp -= 2;
        NEXT();
    }

    OP_CASE(MEMORY_SIZE) {
        (*sp++).bits = inst->mem_pages;
        NEXT();
    }

    OP_CASE(MEMORY_GROW) {
        uint32_t d = (uint32_t)sp[-1].bits;
        int32_t oldp = -1;
        mem_grow(inst, d, &oldp);
        mem_base = inst->mem;
        mem_size = (uint64_t)inst->mem_pages * TC_WASM_PAGE_SIZE;
        sp[-1].bits = (uint32_t)oldp;
        NEXT();
    }

    OP_CASE(CONST_U64) {
        (*sp++).bits = ins.imm.u64;
        NEXT();
    }

    // i32 comparisons
    OP_CASE(I32_EQZ)  { sp[-1].bits = ((uint32_t)sp[-1].bits == 0u); NEXT(); }
    OP_CASE(I32_EQ)   { sp[-2].bits = ((uint32_t)sp[-2].bits == (uint32_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I32_NE)   { sp[-2].bits = ((uint32_t)sp[-2].bits != (uint32_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I32_LT_S) { sp[-2].bits = ((int32_t)(uint32_t)sp[-2].bits <  (int32_t)(uint32_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I32_LT_U) { sp[-2].bits = ((uint32_t)sp[-2].bits <  (uint32_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I32_GT_S) { sp[-2].bits = ((int32_t)(uint32_t)sp[-2].bits >  (int32_t)(uint32_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I32_GT_U) { sp[-2].bits = ((uint32_t)sp[-2].bits >  (uint32_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I32_LE_S) { sp[-2].bits = ((int32_t)(uint32_t)sp[-2].bits <= (int32_t)(uint32_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I32_LE_U) { sp[-2].bits = ((uint32_t)sp[-2].bits <= (uint32_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I32_GE_S) { sp[-2].bits = ((int32_t)(uint32_t)sp[-2].bits >= (int32_t)(uint32_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I32_GE_U) { sp[-2].bits = ((uint32_t)sp[-2].bits >= (uint32_t)sp[-1].bits); sp--; NEXT(); }

    // i64 comparisons
    OP_CASE(I64_EQZ)  { sp[-1].bits = (sp[-1].bits == 0ULL); NEXT(); }
    OP_CASE(I64_EQ)   { sp[-2].bits = (sp[-2].bits == sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I64_NE)   { sp[-2].bits = (sp[-2].bits != sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I64_LT_S) { sp[-2].bits = ((int64_t)sp[-2].bits <  (int64_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I64_LT_U) { sp[-2].bits = (sp[-2].bits <  sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I64_GT_S) { sp[-2].bits = ((int64_t)sp[-2].bits >  (int64_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I64_GT_U) { sp[-2].bits = (sp[-2].bits >  sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I64_LE_S) { sp[-2].bits = ((int64_t)sp[-2].bits <= (int64_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I64_LE_U) { sp[-2].bits = (sp[-2].bits <= sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I64_GE_S) { sp[-2].bits = ((int64_t)sp[-2].bits >= (int64_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I64_GE_U) { sp[-2].bits = (sp[-2].bits >= sp[-1].bits); sp--; NEXT(); }

    // f32 comparisons
    OP_CASE(F32_EQ) { sp[-2].bits = (as_f32(sp[-2]) == as_f32(sp[-1])); sp--; NEXT(); }
    OP_CASE(F32_NE) { sp[-2].bits = (as_f32(sp[-2]) != as_f32(sp[-1])); sp--; NEXT(); }
    OP_CASE(F32_LT) { sp[-2].bits = (as_f32(sp[-2]) <  as_f32(sp[-1])); sp--; NEXT(); }
    OP_CASE(F32_GT) { sp[-2].bits = (as_f32(sp[-2]) >  as_f32(sp[-1])); sp--; NEXT(); }
    OP_CASE(F32_LE) { sp[-2].bits = (as_f32(sp[-2]) <= as_f32(sp[-1])); sp--; NEXT(); }
    OP_CASE(F32_GE) { sp[-2].bits = (as_f32(sp[-2]) >= as_f32(sp[-1])); sp--; NEXT(); }

    // f64 comparisons
    OP_CASE(F64_EQ) { sp[-2].bits = (as_f64(sp[-2]) == as_f64(sp[-1])); sp--; NEXT(); }
    OP_CASE(F64_NE) { sp[-2].bits = (as_f64(sp[-2]) != as_f64(sp[-1])); sp--; NEXT(); }
    OP_CASE(F64_LT) { sp[-2].bits = (as_f64(sp[-2]) <  as_f64(sp[-1])); sp--; NEXT(); }
    OP_CASE(F64_GT) { sp[-2].bits = (as_f64(sp[-2]) >  as_f64(sp[-1])); sp--; NEXT(); }
    OP_CASE(F64_LE) { sp[-2].bits = (as_f64(sp[-2]) <= as_f64(sp[-1])); sp--; NEXT(); }
    OP_CASE(F64_GE) { sp[-2].bits = (as_f64(sp[-2]) >= as_f64(sp[-1])); sp--; NEXT(); }

    // i32 arithmetic & bitwise
    OP_CASE(I32_CLZ)    { sp[-1].bits = tc_clz32((uint32_t)sp[-1].bits); NEXT(); }
    OP_CASE(I32_CTZ)    { sp[-1].bits = tc_ctz32((uint32_t)sp[-1].bits); NEXT(); }
    OP_CASE(I32_POPCNT) { sp[-1].bits = tc_popcnt32((uint32_t)sp[-1].bits); NEXT(); }
    OP_CASE(I32_ADD)    { sp[-2].bits = (uint32_t)((uint32_t)sp[-2].bits + (uint32_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I32_SUB)    { sp[-2].bits = (uint32_t)((uint32_t)sp[-2].bits - (uint32_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I32_MUL)    { sp[-2].bits = (uint32_t)((uint32_t)sp[-2].bits * (uint32_t)sp[-1].bits); sp--; NEXT(); }
    OP_CASE(I32_DIV_S)  {
        int32_t b = (int32_t)(uint32_t)sp[-1].bits;
        int32_t a = (int32_t)(uint32_t)sp[-2].bits;
        if (TC_UNLIKELY(b == 0 || (a == INT32_MIN && b == -1))) { set_err("wasm trap: i32.div_s"); goto trap_poison; }
        sp[-2].bits = (uint32_t)(a / b);
        sp--;
        NEXT();
    }
    OP_CASE(I32_DIV_U)  {
        uint32_t b = (uint32_t)sp[-1].bits;
        uint32_t a = (uint32_t)sp[-2].bits;
        if (TC_UNLIKELY(b == 0u)) { set_err("wasm trap: i32.div_u"); goto trap_poison; }
        sp[-2].bits = a / b;
        sp--;
        NEXT();
    }
    OP_CASE(I32_REM_S)  {
        int32_t b = (int32_t)(uint32_t)sp[-1].bits;
        int32_t a = (int32_t)(uint32_t)sp[-2].bits;
        if (TC_UNLIKELY(b == 0)) { set_err("wasm trap: i32.rem_s"); goto trap_poison; }
        sp[-2].bits = (uint32_t)((a == INT32_MIN && b == -1) ? 0 : (a % b));
        sp--;
        NEXT();
    }
    OP_CASE(I32_REM_U)  {
        uint32_t b = (uint32_t)sp[-1].bits;
        uint32_t a = (uint32_t)sp[-2].bits;
        if (TC_UNLIKELY(b == 0u)) { set_err("wasm trap: i32.rem_u"); goto trap_poison; }
        sp[-2].bits = a % b;
        sp--;
        NEXT();
    }
    OP_CASE(I32_AND)    { sp[-2].bits = (uint32_t)sp[-2].bits & (uint32_t)sp[-1].bits; sp--; NEXT(); }
    OP_CASE(I32_OR)     { sp[-2].bits = (uint32_t)sp[-2].bits | (uint32_t)sp[-1].bits; sp--; NEXT(); }
    OP_CASE(I32_XOR)    { sp[-2].bits = (uint32_t)sp[-2].bits ^ (uint32_t)sp[-1].bits; sp--; NEXT(); }
    OP_CASE(I32_SHL)    { sp[-2].bits = (uint32_t)((uint32_t)sp[-2].bits << ((uint32_t)sp[-1].bits & 31u)); sp--; NEXT(); }
    OP_CASE(I32_SHR_S)  { sp[-2].bits = (uint32_t)((int32_t)(uint32_t)sp[-2].bits >> ((uint32_t)sp[-1].bits & 31u)); sp--; NEXT(); }
    OP_CASE(I32_SHR_U)  { sp[-2].bits = (uint32_t)sp[-2].bits >> ((uint32_t)sp[-1].bits & 31u); sp--; NEXT(); }
    OP_CASE(I32_ROTL)   {
        uint32_t b = (uint32_t)sp[-1].bits & 31u;
        uint32_t a = (uint32_t)sp[-2].bits;
        sp[-2].bits = b ? ((a << b) | (a >> (32u - b))) : a;
        sp--;
        NEXT();
    }
    OP_CASE(I32_ROTR)   {
        uint32_t b = (uint32_t)sp[-1].bits & 31u;
        uint32_t a = (uint32_t)sp[-2].bits;
        sp[-2].bits = b ? ((a >> b) | (a << (32u - b))) : a;
        sp--;
        NEXT();
    }

    // i64 arithmetic & bitwise
    OP_CASE(I64_CLZ)    { sp[-1].bits = tc_clz64(sp[-1].bits); NEXT(); }
    OP_CASE(I64_CTZ)    { sp[-1].bits = tc_ctz64(sp[-1].bits); NEXT(); }
    OP_CASE(I64_POPCNT) { sp[-1].bits = tc_popcnt64(sp[-1].bits); NEXT(); }
    OP_CASE(I64_ADD)    { sp[-2].bits = sp[-2].bits + sp[-1].bits; sp--; NEXT(); }
    OP_CASE(I64_SUB)    { sp[-2].bits = sp[-2].bits - sp[-1].bits; sp--; NEXT(); }
    OP_CASE(I64_MUL)    { sp[-2].bits = sp[-2].bits * sp[-1].bits; sp--; NEXT(); }
    OP_CASE(I64_DIV_S)  {
        int64_t b = (int64_t)sp[-1].bits;
        int64_t a = (int64_t)sp[-2].bits;
        if (TC_UNLIKELY(b == 0 || (a == INT64_MIN && b == -1))) { set_err("wasm trap: i64.div_s"); goto trap_poison; }
        sp[-2].bits = (uint64_t)(a / b);
        sp--;
        NEXT();
    }
    OP_CASE(I64_DIV_U)  {
        uint64_t b = sp[-1].bits;
        uint64_t a = sp[-2].bits;
        if (TC_UNLIKELY(b == 0ULL)) { set_err("wasm trap: i64.div_u"); goto trap_poison; }
        sp[-2].bits = a / b;
        sp--;
        NEXT();
    }
    OP_CASE(I64_REM_S)  {
        int64_t b = (int64_t)sp[-1].bits;
        int64_t a = (int64_t)sp[-2].bits;
        if (TC_UNLIKELY(b == 0)) { set_err("wasm trap: i64.rem_s"); goto trap_poison; }
        sp[-2].bits = (uint64_t)((a == INT64_MIN && b == -1) ? 0 : (a % b));
        sp--;
        NEXT();
    }
    OP_CASE(I64_REM_U)  {
        uint64_t b = sp[-1].bits;
        uint64_t a = sp[-2].bits;
        if (TC_UNLIKELY(b == 0ULL)) { set_err("wasm trap: i64.rem_u"); goto trap_poison; }
        sp[-2].bits = a % b;
        sp--;
        NEXT();
    }
    OP_CASE(I64_AND)    { sp[-2].bits = sp[-2].bits & sp[-1].bits; sp--; NEXT(); }
    OP_CASE(I64_OR)     { sp[-2].bits = sp[-2].bits | sp[-1].bits; sp--; NEXT(); }
    OP_CASE(I64_XOR)    { sp[-2].bits = sp[-2].bits ^ sp[-1].bits; sp--; NEXT(); }
    OP_CASE(I64_SHL)    { sp[-2].bits = sp[-2].bits << (sp[-1].bits & 63u); sp--; NEXT(); }
    OP_CASE(I64_SHR_S)  { sp[-2].bits = (uint64_t)((int64_t)sp[-2].bits >> (sp[-1].bits & 63u)); sp--; NEXT(); }
    OP_CASE(I64_SHR_U)  { sp[-2].bits = sp[-2].bits >> (sp[-1].bits & 63u); sp--; NEXT(); }
    OP_CASE(I64_ROTL)   {
        uint64_t b = sp[-1].bits & 63u;
        uint64_t a = sp[-2].bits;
        sp[-2].bits = b ? ((a << b) | (a >> (64u - b))) : a;
        sp--;
        NEXT();
    }
    OP_CASE(I64_ROTR)   {
        uint64_t b = sp[-1].bits & 63u;
        uint64_t a = sp[-2].bits;
        sp[-2].bits = b ? ((a >> b) | (a << (64u - b))) : a;
        sp--;
        NEXT();
    }

    // f32 unary & binary
    OP_CASE(F32_ABS)      { sp[-1].bits = (uint32_t)sp[-1].bits & 0x7FFFFFFFu; NEXT(); }
    OP_CASE(F32_NEG)      { sp[-1].bits = (uint32_t)sp[-1].bits ^ 0x80000000u; NEXT(); }
    OP_CASE(F32_CEIL)     { sp[-1] = w_f32(ceilf(as_f32(sp[-1]))); NEXT(); }
    OP_CASE(F32_FLOOR)    { sp[-1] = w_f32(floorf(as_f32(sp[-1]))); NEXT(); }
    OP_CASE(F32_TRUNC)    { sp[-1] = w_f32(truncf(as_f32(sp[-1]))); NEXT(); }
    OP_CASE(F32_NEAREST)  { sp[-1] = w_f32(wasm_nearest_f32(as_f32(sp[-1]))); NEXT(); }
    OP_CASE(F32_SQRT)     { sp[-1] = w_f32(sqrtf(as_f32(sp[-1]))); NEXT(); }
    OP_CASE(F32_ADD)      { sp[-2] = w_f32(as_f32(sp[-2]) + as_f32(sp[-1])); sp--; NEXT(); }
    OP_CASE(F32_SUB)      { sp[-2] = w_f32(as_f32(sp[-2]) - as_f32(sp[-1])); sp--; NEXT(); }
    OP_CASE(F32_MUL)      { sp[-2] = w_f32(as_f32(sp[-2]) * as_f32(sp[-1])); sp--; NEXT(); }
    OP_CASE(F32_DIV)      { sp[-2] = w_f32(as_f32(sp[-2]) / as_f32(sp[-1])); sp--; NEXT(); }
    OP_CASE(F32_MIN)      { sp[-2] = wasm_f32_min(sp[-2], sp[-1]); sp--; NEXT(); }
    OP_CASE(F32_MAX)      { sp[-2] = wasm_f32_max(sp[-2], sp[-1]); sp--; NEXT(); }
    OP_CASE(F32_COPYSIGN) { sp[-2].bits = ((uint32_t)sp[-2].bits & 0x7FFFFFFFu) | ((uint32_t)sp[-1].bits & 0x80000000u); sp--; NEXT(); }

    // f64 unary & binary
    OP_CASE(F64_ABS)      { sp[-1].bits = sp[-1].bits & 0x7FFFFFFFFFFFFFFFULL; NEXT(); }
    OP_CASE(F64_NEG)      { sp[-1].bits = sp[-1].bits ^ 0x8000000000000000ULL; NEXT(); }
    OP_CASE(F64_CEIL)     { sp[-1] = w_f64(ceil(as_f64(sp[-1]))); NEXT(); }
    OP_CASE(F64_FLOOR)    { sp[-1] = w_f64(floor(as_f64(sp[-1]))); NEXT(); }
    OP_CASE(F64_TRUNC)    { sp[-1] = w_f64(trunc(as_f64(sp[-1]))); NEXT(); }
    OP_CASE(F64_NEAREST)  { sp[-1] = w_f64(wasm_nearest_f64(as_f64(sp[-1]))); NEXT(); }
    OP_CASE(F64_SQRT)     { sp[-1] = w_f64(sqrt(as_f64(sp[-1]))); NEXT(); }
    OP_CASE(F64_ADD)      { sp[-2] = w_f64(as_f64(sp[-2]) + as_f64(sp[-1])); sp--; NEXT(); }
    OP_CASE(F64_SUB)      { sp[-2] = w_f64(as_f64(sp[-2]) - as_f64(sp[-1])); sp--; NEXT(); }
    OP_CASE(F64_MUL)      { sp[-2] = w_f64(as_f64(sp[-2]) * as_f64(sp[-1])); sp--; NEXT(); }
    OP_CASE(F64_DIV)      { sp[-2] = w_f64(as_f64(sp[-2]) / as_f64(sp[-1])); sp--; NEXT(); }
    OP_CASE(F64_MIN)      { sp[-2] = wasm_f64_min(sp[-2], sp[-1]); sp--; NEXT(); }
    OP_CASE(F64_MAX)      { sp[-2] = wasm_f64_max(sp[-2], sp[-1]); sp--; NEXT(); }
    OP_CASE(F64_COPYSIGN) { sp[-2].bits = (sp[-2].bits & 0x7FFFFFFFFFFFFFFFULL) | (sp[-1].bits & 0x8000000000000000ULL); sp--; NEXT(); }

    // Conversions, truncations & sign extensions
    OP_CASE(I32_WRAP_I64) { sp[-1].bits = (uint32_t)sp[-1].bits; NEXT(); }
    OP_CASE(I32_TRUNC_F32_S) {
        float a = as_f32(sp[-1]);
        if (TC_UNLIKELY(isnan(a) || a >= 2147483648.0f || a < -2147483648.0f)) { set_err("wasm trap: i32.trunc_f32_s"); goto trap_poison; }
        sp[-1].bits = (uint32_t)(int32_t)a;
        NEXT();
    }
    OP_CASE(I32_TRUNC_F32_U) {
        float a = as_f32(sp[-1]);
        if (TC_UNLIKELY(isnan(a) || a >= 4294967296.0f || a <= -1.0f)) { set_err("wasm trap: i32.trunc_f32_u"); goto trap_poison; }
        sp[-1].bits = (uint32_t)a;
        NEXT();
    }
    OP_CASE(I32_TRUNC_F64_S) {
        double a = as_f64(sp[-1]);
        if (TC_UNLIKELY(isnan(a) || a >= 2147483648.0 || a <= -2147483649.0)) { set_err("wasm trap: i32.trunc_f64_s"); goto trap_poison; }
        sp[-1].bits = (uint32_t)(int32_t)a;
        NEXT();
    }
    OP_CASE(I32_TRUNC_F64_U) {
        double a = as_f64(sp[-1]);
        if (TC_UNLIKELY(isnan(a) || a >= 4294967296.0 || a <= -1.0)) { set_err("wasm trap: i32.trunc_f64_u"); goto trap_poison; }
        sp[-1].bits = (uint32_t)a;
        NEXT();
    }
    OP_CASE(I64_EXTEND_I32_S) { sp[-1].bits = (uint64_t)(int64_t)(int32_t)(uint32_t)sp[-1].bits; NEXT(); }
    OP_CASE(I64_EXTEND_I32_U) { sp[-1].bits = (uint64_t)(uint32_t)sp[-1].bits; NEXT(); }
    OP_CASE(I64_TRUNC_F32_S) {
        float a = as_f32(sp[-1]);
        if (TC_UNLIKELY(isnan(a) || a >= 9223372036854775808.0f || a < -9223372036854775808.0f)) { set_err("wasm trap: i64.trunc_f32_s"); goto trap_poison; }
        sp[-1].bits = (uint64_t)(int64_t)a;
        NEXT();
    }
    OP_CASE(I64_TRUNC_F32_U) {
        float a = as_f32(sp[-1]);
        if (TC_UNLIKELY(isnan(a) || a >= 18446744073709551616.0f || a <= -1.0f)) { set_err("wasm trap: i64.trunc_f32_u"); goto trap_poison; }
        sp[-1].bits = (uint64_t)a;
        NEXT();
    }
    OP_CASE(I64_TRUNC_F64_S) {
        double a = as_f64(sp[-1]);
        if (TC_UNLIKELY(isnan(a) || a >= 9223372036854775808.0 || a < -9223372036854775808.0)) { set_err("wasm trap: i64.trunc_f64_s"); goto trap_poison; }
        sp[-1].bits = (uint64_t)(int64_t)a;
        NEXT();
    }
    OP_CASE(I64_TRUNC_F64_U) {
        double a = as_f64(sp[-1]);
        if (TC_UNLIKELY(isnan(a) || a >= 18446744073709551616.0 || a <= -1.0)) { set_err("wasm trap: i64.trunc_f64_u"); goto trap_poison; }
        sp[-1].bits = (uint64_t)a;
        NEXT();
    }
    OP_CASE(F32_CONVERT_I32_S) { sp[-1] = w_f32((float)(int32_t)(uint32_t)sp[-1].bits); NEXT(); }
    OP_CASE(F32_CONVERT_I32_U) { sp[-1] = w_f32((float)(uint32_t)sp[-1].bits); NEXT(); }
    OP_CASE(F32_CONVERT_I64_S) { sp[-1] = w_f32((float)(int64_t)sp[-1].bits); NEXT(); }
    OP_CASE(F32_CONVERT_I64_U) { sp[-1] = w_f32((float)sp[-1].bits); NEXT(); }
    OP_CASE(F32_DEMOTE_F64)    { sp[-1] = w_f32((float)as_f64(sp[-1])); NEXT(); }
    OP_CASE(F64_CONVERT_I32_S) { sp[-1] = w_f64((double)(int32_t)(uint32_t)sp[-1].bits); NEXT(); }
    OP_CASE(F64_CONVERT_I32_U) { sp[-1] = w_f64((double)(uint32_t)sp[-1].bits); NEXT(); }
    OP_CASE(F64_CONVERT_I64_S) { sp[-1] = w_f64((double)(int64_t)sp[-1].bits); NEXT(); }
    OP_CASE(F64_CONVERT_I64_U) { sp[-1] = w_f64((double)sp[-1].bits); NEXT(); }
    OP_CASE(F64_PROMOTE_F32)   { sp[-1] = w_f64((double)as_f32(sp[-1])); NEXT(); }
    OP_CASE(I32_EXTEND8_S)     { sp[-1].bits = (uint32_t)(int32_t)(int8_t)sp[-1].bits; NEXT(); }
    OP_CASE(I32_EXTEND16_S)    { sp[-1].bits = (uint32_t)(int32_t)(int16_t)sp[-1].bits; NEXT(); }
    OP_CASE(I64_EXTEND8_S)     { sp[-1].bits = (uint64_t)(int64_t)(int8_t)sp[-1].bits; NEXT(); }
    OP_CASE(I64_EXTEND16_S)    { sp[-1].bits = (uint64_t)(int64_t)(int16_t)sp[-1].bits; NEXT(); }
    OP_CASE(I64_EXTEND32_S)    { sp[-1].bits = (uint64_t)(int64_t)(int32_t)sp[-1].bits; NEXT(); }

    OP_CASE(REF_IS_NULL) {
        sp[-1].bits = ((uint32_t)sp[-1].bits == 0xFFFFFFFFu);
        NEXT();
    }

    // 0xFC saturating truncations
    OP_CASE(I32_TRUNC_SAT_F32_S) {
        float a = as_f32(sp[-1]);
        int32_t r = isnan(a) ? 0 : (a >= 2147483648.0f ? INT32_MAX : (a <= -2147483648.0f ? INT32_MIN : (int32_t)a));
        sp[-1].bits = (uint32_t)r;
        NEXT();
    }
    OP_CASE(I32_TRUNC_SAT_F32_U) {
        float a = as_f32(sp[-1]);
        uint32_t r = (isnan(a) || a <= 0.0f) ? 0u : (a >= 4294967296.0f ? UINT32_MAX : (uint32_t)a);
        sp[-1].bits = r;
        NEXT();
    }
    OP_CASE(I32_TRUNC_SAT_F64_S) {
        double a = as_f64(sp[-1]);
        int32_t r = isnan(a) ? 0 : (a >= 2147483648.0 ? INT32_MAX : (a <= -2147483648.0 ? INT32_MIN : (int32_t)a));
        sp[-1].bits = (uint32_t)r;
        NEXT();
    }
    OP_CASE(I32_TRUNC_SAT_F64_U) {
        double a = as_f64(sp[-1]);
        uint32_t r = (isnan(a) || a <= 0.0) ? 0u : (a >= 4294967296.0 ? UINT32_MAX : (uint32_t)a);
        sp[-1].bits = r;
        NEXT();
    }
    OP_CASE(I64_TRUNC_SAT_F32_S) {
        float a = as_f32(sp[-1]);
        int64_t r = isnan(a) ? 0 : (a >= 9223372036854775808.0f ? INT64_MAX : (a <= -9223372036854775808.0f ? INT64_MIN : (int64_t)a));
        sp[-1].bits = (uint64_t)r;
        NEXT();
    }
    OP_CASE(I64_TRUNC_SAT_F32_U) {
        float a = as_f32(sp[-1]);
        uint64_t r = (isnan(a) || a <= 0.0f) ? 0ULL : (a >= 18446744073709551616.0f ? UINT64_MAX : (uint64_t)a);
        sp[-1].bits = r;
        NEXT();
    }
    OP_CASE(I64_TRUNC_SAT_F64_S) {
        double a = as_f64(sp[-1]);
        int64_t r = isnan(a) ? 0 : (a >= 9223372036854775808.0 ? INT64_MAX : (a <= -9223372036854775808.0 ? INT64_MIN : (int64_t)a));
        sp[-1].bits = (uint64_t)r;
        NEXT();
    }
    OP_CASE(I64_TRUNC_SAT_F64_U) {
        double a = as_f64(sp[-1]);
        uint64_t r = (isnan(a) || a <= 0.0) ? 0ULL : (a >= 18446744073709551616.0 ? UINT64_MAX : (uint64_t)a);
        sp[-1].bits = r;
        NEXT();
    }

    // 0xFC bulk memory & table operations
    OP_CASE(MEMORY_INIT) {
        uint32_t di = ins.imm.u32;
        uint32_t n = (uint32_t)sp[-1].bits;
        uint32_t s = (uint32_t)sp[-2].bits;
        uint32_t d = (uint32_t)sp[-3].bits;
        sp -= 3;
        if (TC_UNLIKELY(di >= inst->ndata)) { set_err("memory.init bad seg"); goto trap_poison; }
        uint32_t slen = inst->data_segs[di].dropped ? 0u : inst->data_segs[di].len;
        if (TC_UNLIKELY(s > slen || n > slen - s || (uint64_t)d + (uint64_t)n > mem_size)) {
            set_err("memory.init oob");
            goto trap_poison;
        }
        if (n > 0u) memcpy(mem_base + d, inst->data_segs[di].bytes + s, n);
        NEXT();
    }
    OP_CASE(DATA_DROP) {
        if (ins.imm.u32 < inst->ndata) inst->data_segs[ins.imm.u32].dropped = 1;
        NEXT();
    }
    OP_CASE(MEMORY_COPY) {
        uint32_t n = (uint32_t)sp[-1].bits;
        uint32_t s = (uint32_t)sp[-2].bits;
        uint32_t d = (uint32_t)sp[-3].bits;
        sp -= 3;
        if (TC_UNLIKELY((uint64_t)s + (uint64_t)n > mem_size || (uint64_t)d + (uint64_t)n > mem_size)) {
            set_err("memory.copy oob");
            goto trap_poison;
        }
        if (n > 0u) memmove(mem_base + d, mem_base + s, n);
        NEXT();
    }
    OP_CASE(MEMORY_FILL) {
        uint32_t n = (uint32_t)sp[-1].bits;
        uint8_t val = (uint8_t)sp[-2].bits;
        uint32_t d = (uint32_t)sp[-3].bits;
        sp -= 3;
        if (TC_UNLIKELY((uint64_t)d + (uint64_t)n > mem_size)) {
            set_err("memory.fill oob");
            goto trap_poison;
        }
        if (n > 0u) memset(mem_base + d, val, n);
        NEXT();
    }
    OP_CASE(TABLE_INIT) {
        uint32_t ei = ins.imm.u32;
        uint32_t n = (uint32_t)sp[-1].bits;
        uint32_t s = (uint32_t)sp[-2].bits;
        uint32_t d = (uint32_t)sp[-3].bits;
        sp -= 3;
        if (TC_UNLIKELY(ei >= inst->nelems)) { set_err("table.init bad elem"); goto trap_poison; }
        uint32_t elen = inst->elem_segs[ei].dropped ? 0u : inst->elem_segs[ei].len;
        if (TC_UNLIKELY(s > elen || n > elen - s || d > inst->table_len || n > inst->table_len - d)) {
            set_err("table.init oob");
            goto trap_poison;
        }
        if (n > 0u) memcpy(inst->table + d, inst->elem_segs[ei].funcs + s, (size_t)n * sizeof(uint32_t));
        NEXT();
    }
    OP_CASE(ELEM_DROP) {
        if (ins.imm.u32 < inst->nelems) inst->elem_segs[ins.imm.u32].dropped = 1;
        NEXT();
    }
    OP_CASE(TABLE_COPY) {
        uint32_t n = (uint32_t)sp[-1].bits;
        uint32_t s = (uint32_t)sp[-2].bits;
        uint32_t d = (uint32_t)sp[-3].bits;
        sp -= 3;
        if (TC_UNLIKELY(s > inst->table_len || n > inst->table_len - s || d > inst->table_len || n > inst->table_len - d)) {
            set_err("table.copy oob");
            goto trap_poison;
        }
        if (n > 0u) memmove(inst->table + d, inst->table + s, (size_t)n * sizeof(uint32_t));
        NEXT();
    }
    OP_CASE(TABLE_GROW) {
        uint32_t n = (uint32_t)sp[-1].bits;
        uint32_t init_v = (uint32_t)sp[-2].bits;
        sp -= 1;
        uint32_t old_l = inst->table_len;
        uint64_t new_l = (uint64_t)old_l + (uint64_t)n;
        if (new_l > inst->table_max || new_l > 1048576u) {
            sp[-1].bits = (uint32_t)-1;
        } else {
            uint32_t *nt = (uint32_t *)realloc(inst->table, (size_t)(new_l ? new_l : 1u) * sizeof(uint32_t));
            if (!nt) {
                sp[-1].bits = (uint32_t)-1;
            } else {
                for (uint32_t i = old_l; i < (uint32_t)new_l; i++) nt[i] = init_v;
                inst->table = nt;
                inst->table_len = (uint32_t)new_l;
                sp[-1].bits = old_l;
            }
        }
        NEXT();
    }
    OP_CASE(TABLE_SIZE) {
        (*sp++).bits = inst->table_len;
        NEXT();
    }
    OP_CASE(TABLE_FILL) {
        uint32_t n = (uint32_t)sp[-1].bits;
        uint32_t val = (uint32_t)sp[-2].bits;
        uint32_t d = (uint32_t)sp[-3].bits;
        sp -= 3;
        if (TC_UNLIKELY(d > inst->table_len || n > inst->table_len - d)) {
            set_err("table.fill oob");
            goto trap_poison;
        }
        for (uint32_t i = 0; i < n; i++) inst->table[d + i] = val;
        NEXT();
    }

#if !TC_USE_COMPUTED_GOTO
    default:
        set_err("internal wasm dispatch error");
        goto trap_poison;
    }
#endif

trap_oob_load:
    set_err("wasm trap: oob load");
    goto trap_poison;

trap_oob_store:
    set_err("wasm trap: oob store");

trap_poison:
    inst->sp = (uint32_t)(sp - inst->stack);
    inst->fuel_used = fuel_used;
    inst->running = 0;
    inst->poisoned = 1;
    return -1;

#undef METER_FUEL
#undef NEXT
#undef OP_CASE
}

static int run_loop(WasmInst *inst) {
    return run_loop_impl(inst, NULL);
}

static int run_sync_call(WasmInst *inst, int32_t fidx, uint32_t nargs, const WVal *args, uint64_t *res_out) {
    (void)nargs;
    if (inst->poisoned) { set_err(TC_ERR_POISONED); return 0; }
    if (fidx < 0 || (uint32_t)fidx >= inst->nfuncs) { set_err("missing export"); return 0; }
    inst->sp = 0; inst->lp = 0; inst->fp = 0;
    inst->fuel_used = 0;
    inst->running = 1; inst->yielded_host = 0; inst->exited = 0;
    if (!push_frame(inst, (uint32_t)fidx, args)) { inst->poisoned = 1; return 0; }
    int rc = run_loop(inst);
    if (rc < 0 || inst->exited) {
        inst->poisoned = 1;
        return 0;
    }
    if (rc != 0) {
        inst->poisoned = 1;
        set_err("unexpected host call during sync wasm call");
        return 0;
    }
    if (res_out) *res_out = inst->last_result_u64;
    return 1;
}

int32_t tc_wasm_load(const uint8_t *wasm_bytes, int32_t wasm_len, uint32_t max_memory_mb, uint64_t fuel_limit) {
    if (!wasm_bytes || wasm_len < 8) { set_err("invalid wasm bytes"); return -1; }
    if (memcmp(wasm_bytes, "\0asm\x01\0\0\0", 8) != 0) { set_err("invalid wasm magic/version"); return -1; }

    int slot = -1;
    for (int i = 0; i < TC_WASM_MAX_HANDLES; i++) {
        if (!g_inst[i].in_use) { slot = i; break; }
    }
    if (slot < 0) { set_err("too many wasm instances"); return -1; }

    WasmInst *inst = &g_inst[slot];
    memset(inst, 0, sizeof(*inst));
    inst->in_use = 1;
    inst->fn_initialize = -1; inst->fn_start = -1;
    inst->fn_abi_version = -1; inst->fn_alloc = -1; inst->fn_free = -1; inst->fn_dispatch = -1;
    if (max_memory_mb < 32u) max_memory_mb = 32u;
    if (max_memory_mb > 256u) max_memory_mb = 256u;
    inst->sandbox_max_pages = max_memory_mb * 16u;
    inst->mem_max_pages = inst->sandbox_max_pages;
    inst->fuel_limit = fuel_limit > 0 ? fuel_limit : TC_WASM_DEFAULT_FUEL;

    inst->stack = (WVal *)calloc(TC_WASM_STACK_CAP, sizeof(WVal));
    inst->locals = (WVal *)calloc(TC_WASM_LOCALS_CAP, sizeof(WVal));
    inst->frames = (WFrame *)calloc(TC_WASM_FRAMES_CAP, sizeof(WFrame));
    inst->log_buf = (uint8_t *)malloc(TC_WASM_LOG_CAP);
    inst->wasm_copy = (uint8_t *)malloc((size_t)wasm_len);
    if (!inst->stack || !inst->locals || !inst->frames || !inst->log_buf || !inst->wasm_copy) {
        free_inst(inst); set_err("oom"); return -1;
    }
    memcpy(inst->wasm_copy, wasm_bytes, (size_t)wasm_len);
    inst->wasm_len = (uint32_t)wasm_len;

    const uint8_t *buf = inst->wasm_copy;
    uint32_t len = inst->wasm_len;
    uint32_t pos = 8;
    int ok = 1;
    uint32_t imp_funcs = 0;
    uint32_t *decl_types = NULL;
    uint32_t n_decl_funcs = 0;

    while (pos < len && ok) {
        uint8_t sec_id = buf[pos++];
        uint32_t sec_len = read_leb_u32(buf, len, &pos, &ok);
        if (!ok || pos + sec_len > len) { ok = 0; set_err("truncated wasm section"); break; }
        uint32_t sec_end = pos + sec_len;

        if (sec_id == 1) { // Type
            uint32_t n = read_leb_u32(buf, sec_end, &pos, &ok);
            inst->types = (WType *)calloc(n ? n : 1, sizeof(WType));
            inst->ntypes = n;
            for (uint32_t i = 0; i < n && ok; i++) {
                uint8_t form = buf[pos++];
                if (form != 0x60) { ok = 0; set_err("bad type form"); break; }
                uint32_t np = read_leb_u32(buf, sec_end, &pos, &ok);
                inst->types[i].nparams = np;
                inst->types[i].params = np ? (uint8_t *)malloc(np) : NULL;
                for (uint32_t p = 0; p < np && pos < sec_end; p++) inst->types[i].params[p] = buf[pos++];
                uint32_t nr = read_leb_u32(buf, sec_end, &pos, &ok);
                inst->types[i].nresults = nr;
                inst->types[i].results = nr ? (uint8_t *)malloc(nr) : NULL;
                for (uint32_t r = 0; r < nr && pos < sec_end; r++) inst->types[i].results[r] = buf[pos++];
            }
        } else if (sec_id == 2) { // Import
            uint32_t n = read_leb_u32(buf, sec_end, &pos, &ok);
            inst->funcs = (WFunc *)calloc(n ? n : 1, sizeof(WFunc));
            for (uint32_t i = 0; i < n && ok; i++) {
                uint32_t mlen = read_leb_u32(buf, sec_end, &pos, &ok);
                const char *mod = (const char *)(buf + pos); pos += mlen;
                uint32_t nlen = read_leb_u32(buf, sec_end, &pos, &ok);
                const char *nm = (const char *)(buf + pos); pos += nlen;
                if (pos >= sec_end) { ok = 0; break; }
                uint8_t kind = buf[pos++];
                if (kind == 0) { // func
                    uint32_t ti = read_leb_u32(buf, sec_end, &pos, &ok);
                    WFunc *f = &inst->funcs[imp_funcs++];
                    f->type_idx = ti;
                    f->is_import = 1;
                    f->imp_kind = classify_import(mod, mlen, nm, nlen);
                } else if (kind == 1) { // table
                    pos++;
                    uint8_t fl = buf[pos++];
                    uint32_t minl = read_leb_u32(buf, sec_end, &pos, &ok);
                    uint32_t maxl = (fl & 1) ? read_leb_u32(buf, sec_end, &pos, &ok) : 65536u;
                    inst->table_len = minl; inst->table_max = maxl;
                    inst->table = minl ? (uint32_t *)malloc(minl * sizeof(uint32_t)) : NULL;
                    if (inst->table) memset(inst->table, 0xFF, minl * sizeof(uint32_t));
                } else if (kind == 2) { // memory
                    uint8_t fl = buf[pos++];
                    uint32_t minp = read_leb_u32(buf, sec_end, &pos, &ok);
                    uint32_t maxp = (fl & 1) ? read_leb_u32(buf, sec_end, &pos, &ok) : inst->sandbox_max_pages;
                    if (minp > inst->sandbox_max_pages) { ok = 0; set_err("initial wasm memory exceeds sandbox limit"); break; }
                    inst->mem_pages = minp;
                    inst->mem_max_pages = maxp < inst->sandbox_max_pages ? maxp : inst->sandbox_max_pages;
                    inst->mem = minp ? (uint8_t *)calloc((size_t)minp * TC_WASM_PAGE_SIZE, 1) : NULL;
                } else if (kind == 3) { // global
                    pos += 2;
                }
            }
            inst->n_imp_funcs = imp_funcs;
            inst->nfuncs = imp_funcs;
        } else if (sec_id == 3) { // Function
            n_decl_funcs = read_leb_u32(buf, sec_end, &pos, &ok);
            decl_types = n_decl_funcs ? (uint32_t *)malloc(n_decl_funcs * sizeof(uint32_t)) : NULL;
            for (uint32_t i = 0; i < n_decl_funcs && ok; i++) decl_types[i] = read_leb_u32(buf, sec_end, &pos, &ok);
            inst->nfuncs = imp_funcs + n_decl_funcs;
            inst->funcs = (WFunc *)realloc(inst->funcs, (inst->nfuncs ? inst->nfuncs : 1) * sizeof(WFunc));
            memset(inst->funcs + imp_funcs, 0, n_decl_funcs * sizeof(WFunc));
            for (uint32_t i = 0; i < n_decl_funcs; i++) inst->funcs[imp_funcs + i].type_idx = decl_types[i];
        } else if (sec_id == 4) { // Table
            uint32_t n = read_leb_u32(buf, sec_end, &pos, &ok);
            if (n > 0) {
                pos++; // elem type
                uint8_t fl = buf[pos++];
                uint32_t minl = read_leb_u32(buf, sec_end, &pos, &ok);
                uint32_t maxl = (fl & 1) ? read_leb_u32(buf, sec_end, &pos, &ok) : 1048576u;
                inst->table_len = minl; inst->table_max = maxl;
                inst->table = minl ? (uint32_t *)malloc(minl * sizeof(uint32_t)) : NULL;
                if (inst->table) memset(inst->table, 0xFF, minl * sizeof(uint32_t));
            }
        } else if (sec_id == 5) { // Memory
            uint32_t n = read_leb_u32(buf, sec_end, &pos, &ok);
            if (n > 0) {
                uint8_t fl = buf[pos++];
                uint32_t minp = read_leb_u32(buf, sec_end, &pos, &ok);
                uint32_t maxp = (fl & 1) ? read_leb_u32(buf, sec_end, &pos, &ok) : inst->sandbox_max_pages;
                if (minp > inst->sandbox_max_pages) { ok = 0; set_err("initial wasm memory exceeds sandbox limit"); break; }
                inst->mem_pages = minp;
                inst->mem_max_pages = maxp < inst->sandbox_max_pages ? maxp : inst->sandbox_max_pages;
                inst->mem = minp ? (uint8_t *)calloc((size_t)minp * TC_WASM_PAGE_SIZE, 1) : NULL;
            }
        } else if (sec_id == 6) { // Global
            uint32_t n = read_leb_u32(buf, sec_end, &pos, &ok);
            inst->globals = (WGlobal *)calloc(n ? n : 1, sizeof(WGlobal));
            inst->nglobals = n;
            for (uint32_t i = 0; i < n && ok; i++) {
                inst->globals[i].valtype = buf[pos++];
                inst->globals[i].mut = buf[pos++];
                inst->globals[i].val.bits = (uint64_t)eval_const_expr(inst, buf, sec_end, &pos, &ok);
            }
        } else if (sec_id == 7) { // Export
            uint32_t n = read_leb_u32(buf, sec_end, &pos, &ok);
            for (uint32_t i = 0; i < n && ok; i++) {
                uint32_t nlen = read_leb_u32(buf, sec_end, &pos, &ok);
                const char *nm = (const char *)(buf + pos); pos += nlen;
                uint8_t kind = buf[pos++];
                uint32_t idx = read_leb_u32(buf, sec_end, &pos, &ok);
                if (kind == 0) {
                    if (str_eq(nm, nlen, "_initialize")) inst->fn_initialize = (int32_t)idx;
                    else if (str_eq(nm, nlen, "_start")) inst->has_cmd_start_export = 1;
                    else if (str_eq(nm, nlen, "tc_abi_version")) inst->fn_abi_version = (int32_t)idx;
                    else if (str_eq(nm, nlen, "tc_alloc")) inst->fn_alloc = (int32_t)idx;
                    else if (str_eq(nm, nlen, "tc_free")) inst->fn_free = (int32_t)idx;
                    else if (str_eq(nm, nlen, "tc_dispatch")) inst->fn_dispatch = (int32_t)idx;
                }
            }
        } else if (sec_id == 8) { // Start
            inst->fn_start = (int32_t)read_leb_u32(buf, sec_end, &pos, &ok);
        } else if (sec_id == 9) { // Element
            uint32_t n = read_leb_u32(buf, sec_end, &pos, &ok);
            inst->elem_segs = (WElemSeg *)calloc(n ? n : 1, sizeof(WElemSeg));
            inst->nelems = n;
            for (uint32_t i = 0; i < n && ok; i++) {
                uint32_t flags = read_leb_u32(buf, sec_end, &pos, &ok);
                int active = ((flags & 1u) == 0u);
                int has_table = ((flags & 3u) == 2u);
                int uses_expr = ((flags & 4u) != 0u);
                uint32_t off = 0;
                if (active) {
                    if (has_table) (void)read_leb_u32(buf, sec_end, &pos, &ok);
                    off = (uint32_t)eval_const_expr(inst, buf, sec_end, &pos, &ok);
                }
                if (flags != 0u && flags != 4u) {
                    pos++; // elemkind or reftype
                }
                uint32_t cnt = read_leb_u32(buf, sec_end, &pos, &ok);
                uint32_t *fvec = (!active && cnt) ? (uint32_t *)malloc(cnt * sizeof(uint32_t)) : NULL;
                for (uint32_t k = 0; k < cnt && ok; k++) {
                    uint32_t fi = uses_expr
                        ? (uint32_t)eval_const_expr(inst, buf, sec_end, &pos, &ok)
                        : read_leb_u32(buf, sec_end, &pos, &ok);
                    if (active) {
                        if (inst->table && off + k < inst->table_len) inst->table[off + k] = fi;
                    } else if (fvec) {
                        fvec[k] = fi;
                    }
                }
                if (!active) {
                    inst->elem_segs[i].funcs = fvec;
                    inst->elem_segs[i].len = cnt;
                    inst->elem_segs[i].dropped = ((flags & 3u) == 3u) ? 1 : 0;
                } else {
                    inst->elem_segs[i].dropped = 1;
                }
            }
        } else if (sec_id == 10) { // Code
            uint32_t n = read_leb_u32(buf, sec_end, &pos, &ok);
            for (uint32_t i = 0; i < n && ok; i++) {
                uint32_t bsz = read_leb_u32(buf, sec_end, &pos, &ok);
                if (pos + bsz > sec_end) { ok = 0; break; }
                uint32_t fidx = imp_funcs + i;
                if (fidx < inst->nfuncs) {
                    WFunc *f = &inst->funcs[fidx];
                    f->code = buf + pos;
                    f->code_len = bsz;
                    uint32_t lp = 0;
                    uint32_t groups = read_leb_u32(f->code, f->code_len, &lp, &ok);
                    uint32_t nloc = 0;
                    for (uint32_t g = 0; g < groups && ok; g++) {
                        uint32_t c = read_leb_u32(f->code, f->code_len, &lp, &ok);
                        lp++; // valtype
                        nloc += c;
                    }
                    f->nlocals = nloc;
                    f->body_off = lp;
                }
                pos += bsz;
            }
        } else if (sec_id == 11) { // Data
            uint32_t n = read_leb_u32(buf, sec_end, &pos, &ok);
            inst->data_segs = (WDataSeg *)calloc(n ? n : 1, sizeof(WDataSeg));
            inst->ndata = n;
            for (uint32_t i = 0; i < n && ok; i++) {
                uint32_t mode = read_leb_u32(buf, sec_end, &pos, &ok);
                uint32_t off = 0;
                int active = 0;
                if (mode == 0) { active = 1; off = (uint32_t)eval_const_expr(inst, buf, sec_end, &pos, &ok); }
                else if (mode == 2) { active = 1; (void)read_leb_u32(buf, sec_end, &pos, &ok); off = (uint32_t)eval_const_expr(inst, buf, sec_end, &pos, &ok); }
                uint32_t dlen = read_leb_u32(buf, sec_end, &pos, &ok);
                if (pos + dlen > sec_end) { ok = 0; break; }
                if (active) {
                    if (!mem_bounds_ok(inst, off, dlen)) { ok = 0; set_err("data segment oob"); break; }
                    if (dlen) memcpy(inst->mem + off, buf + pos, dlen);
                    inst->data_segs[i].dropped = 1;
                } else {
                    inst->data_segs[i].len = dlen;
                    inst->data_segs[i].bytes = dlen ? (uint8_t *)malloc(dlen) : NULL;
                    if (dlen && inst->data_segs[i].bytes) memcpy(inst->data_segs[i].bytes, buf + pos, dlen);
                }
                pos += dlen;
            }
        }
        pos = sec_end;
    }
    free(decl_types);

    if (ok) {
        for (uint32_t i = 0; i < inst->nfuncs; i++) {
            WFunc *f = &inst->funcs[i];
            if (f->type_idx >= inst->ntypes) {
                ok = 0;
                set_err("invalid function type index");
                break;
            }
            f->nparams = inst->types[f->type_idx].nparams;
            f->nresults = inst->types[f->type_idx].nresults;
            f->nlocals_total = f->nparams + f->nlocals;
        }
    }

    if (!ok) {
        if (g_last_err[0] == '\0') set_err("failed to parse wasm module");
        free_inst(inst);
        return -1;
    }
    if (inst->fn_initialize < 0 && inst->has_cmd_start_export) {
        free_inst(inst);
        set_err("WASM module exports WASI command _start instead of reactor _initialize");
        return -1;
    }
    if (inst->fn_start >= 0) {
        if (!run_sync_call(inst, inst->fn_start, 0, NULL, NULL)) { free_inst(inst); return -1; }
    }
    if (inst->fn_initialize >= 0) {
        if (!run_sync_call(inst, inst->fn_initialize, 0, NULL, NULL)) { free_inst(inst); return -1; }
    }
    return slot;
}

void tc_wasm_free(int32_t handle) {
    if (handle >= 0 && handle < TC_WASM_MAX_HANDLES) free_inst(&g_inst[handle]);
}

int32_t tc_wasm_is_poisoned(int32_t handle) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return 0;
    return g_inst[handle].poisoned ? 1 : 0;
}

uint64_t tc_wasm_abi_version(int32_t handle) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return 0;
    WasmInst *inst = &g_inst[handle];
    if (inst->poisoned) { set_err(TC_ERR_POISONED); return 0; }
    uint64_t res = 0;
    if (!run_sync_call(inst, inst->fn_abi_version, 0, NULL, &res)) return 0;
    return res;
}

int32_t tc_wasm_alloc(int32_t handle, uint32_t size) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return -1;
    WasmInst *inst = &g_inst[handle];
    if (inst->poisoned) { set_err(TC_ERR_POISONED); return -1; }
    WVal a = w_u32(size);
    uint64_t res = 0;
    if (!run_sync_call(inst, inst->fn_alloc, 1, &a, &res)) return -1;
    return (int32_t)(uint32_t)res;
}

void tc_wasm_guest_free(int32_t handle, uint32_t ptr) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return;
    WasmInst *inst = &g_inst[handle];
    if (inst->poisoned) { set_err(TC_ERR_POISONED); return; }
    if (inst->fn_free < 0) return;
    WVal a = w_u32(ptr);
    (void)run_sync_call(inst, inst->fn_free, 1, &a, NULL);
}

int32_t tc_wasm_mem_write(int32_t handle, uint32_t ptr, const uint8_t *src, uint32_t len) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return 0;
    WasmInst *inst = &g_inst[handle];
    if (!mem_bounds_ok(inst, ptr, len)) return 0;
    if (len > 0 && src) memcpy(inst->mem + ptr, src, len);
    return 1;
}

int32_t tc_wasm_mem_read(int32_t handle, uint32_t ptr, uint8_t *dst, uint32_t len) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return 0;
    WasmInst *inst = &g_inst[handle];
    if (!mem_bounds_ok(inst, ptr, len)) return 0;
    if (len > 0 && dst) memcpy(dst, inst->mem + ptr, len);
    return 1;
}

uint32_t tc_wasm_mem_size(int32_t handle) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return 0;
    return g_inst[handle].mem_pages * TC_WASM_PAGE_SIZE;
}

void tc_wasm_set_deadline_ms(int32_t handle, uint32_t timeout_ms) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return;
    WasmInst *inst = &g_inst[handle];
    if (timeout_ms == 0) {
        inst->deadline_ns = 0;
    } else {
        inst->deadline_ns = host_monotonic_or_wall_ns(1) + (uint64_t)timeout_ms * 1000000ULL;
    }
}

void tc_wasm_set_fuel(int32_t handle, uint64_t fuel_limit) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return;
    g_inst[handle].fuel_limit = fuel_limit > 0 ? fuel_limit : TC_WASM_DEFAULT_FUEL;
}

int32_t tc_wasm_read_logs(int32_t handle, uint8_t *dst, int32_t cap) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use || !dst || cap <= 0) return 0;
    WasmInst *inst = &g_inst[handle];
    uint32_t n = inst->log_len;
    if (n == 0) return 0;
    if ((int32_t)n > cap) n = (uint32_t)cap;
    memcpy(dst, inst->log_buf, n);
    if (n < inst->log_len) {
        memmove(inst->log_buf, inst->log_buf + n, inst->log_len - n);
        inst->log_len -= n;
    } else {
        inst->log_len = 0;
    }
    return (int32_t)n;
}

int32_t tc_wasm_has_required_exports(int32_t handle) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return 0;
    WasmInst *inst = &g_inst[handle];
    return (inst->fn_abi_version >= 0 && inst->fn_alloc >= 0 && inst->fn_dispatch >= 0) ? 1 : 0;
}

int32_t tc_wasm_dispatch_begin(int32_t handle, uint32_t req_ptr, uint32_t req_len) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return -1;
    WasmInst *inst = &g_inst[handle];
    if (inst->poisoned) { set_err(TC_ERR_POISONED); return -1; }
    if (inst->fn_dispatch < 0) { set_err("missing tc_dispatch export"); return -1; }
    WVal args[2] = { w_u32(req_ptr), w_u32(req_len) };
    inst->sp = 0; inst->lp = 0; inst->fp = 0;
    inst->fuel_used = 0;
    inst->running = 1; inst->yielded_host = 0; inst->exited = 0;
    inst->last_result_u64 = 0;
    if (!push_frame(inst, (uint32_t)inst->fn_dispatch, args)) {
        inst->running = 0;
        inst->poisoned = 1;
        return -1;
    }
    return 0;
}

// Returns:
//   0 = finished (out_vals[0] = packed u64 result)
//   1 = cooperative tc_host_call pending (out_vals[0..3] = req_ptr, req_len, resp_ptr, resp_cap)
//  -1 = trap/error (instance is poisoned)
int32_t tc_wasm_dispatch_step(int32_t handle, uint64_t *out_vals, int32_t out_cap) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return -1;
    WasmInst *inst = &g_inst[handle];
    if (inst->poisoned) { set_err(TC_ERR_POISONED); return -1; }
    int rc = run_loop(inst);
    if (rc == 1 && inst->yielded_host) {
        if (out_vals && out_cap >= 4) {
            out_vals[0] = (uint32_t)inst->pending_req_ptr;
            out_vals[1] = (uint32_t)inst->pending_req_len;
            out_vals[2] = (uint32_t)inst->pending_resp_ptr;
            out_vals[3] = (uint32_t)inst->pending_resp_cap;
        }
        return 1;
    }
    if (rc == 0 && !inst->exited) {
        if (out_vals && out_cap >= 1) out_vals[0] = inst->last_result_u64;
        return 0;
    }
    inst->poisoned = 1;
    return -1;
}

void tc_wasm_dispatch_host_reply(int32_t handle, int32_t ret_val) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return;
    WasmInst *inst = &g_inst[handle];
    if (inst->poisoned) return;
    if (inst->yielded_host) {
        inst->yielded_host = 0;
        inst->stack[inst->sp++] = w_i32(ret_val);
    }
}

int32_t tc_wasm_last_error(uint8_t *dst, int32_t cap) {
    if (!dst || cap <= 0) return 0;
    int32_t n = (int32_t)strlen(g_last_err);
    if (n > cap) n = cap;
    if (n > 0) memcpy(dst, g_last_err, (size_t)n);
    return n;
}

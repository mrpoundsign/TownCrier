// Portable, zero-dependency C99 WebAssembly 1.0 + Sign-Ext + Bulk-Memory + WASI Preview1 VM
// designed specifically for TownCrier's plugin ABI:
//   imports: towncrier.tc_host_call(req_ptr, req_len, resp_ptr, resp_cap) -> i32
//            wasi_snapshot_preview1.*
//   exports: _initialize, tc_abi_version() -> u64, tc_alloc(u32) -> u32,
//            tc_free(u32), tc_dispatch(req_ptr, req_len) -> u64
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

#define TC_WASM_PAGE_SIZE 65536u
#define TC_WASM_MAX_HANDLES 64
#define TC_WASM_MAX_STACK 4096
#define TC_WASM_MAX_FRAMES 256
#define TC_WASM_MAX_LOCALS 8192
#define TC_WASM_MAX_LABELS 1024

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

typedef struct {
    uint32_t nparams;
    uint32_t nresults;
    uint8_t *params;
    uint8_t *results;
} WType;

typedef enum {
    IMP_NONE = 0,
    IMP_HOST_CALL,
    IMP_WASI_FD_WRITE,
    IMP_WASI_FD_READ,
    IMP_WASI_FD_CLOSE,
    IMP_WASI_FD_FDSTAT_GET,
    IMP_WASI_FD_PRESTAT_GET,
    IMP_WASI_FD_PRESTAT_DIR_NAME,
    IMP_WASI_FD_SEEK,
    IMP_WASI_CLOCK_TIME_GET,
    IMP_WASI_RANDOM_GET,
    IMP_WASI_ARGS_SIZES_GET,
    IMP_WASI_ARGS_GET,
    IMP_WASI_ENVIRON_SIZES_GET,
    IMP_WASI_ENVIRON_GET,
    IMP_WASI_POLL_ONEOFF,
    IMP_WASI_SCHED_YIELD,
    IMP_WASI_PROC_EXIT,
    IMP_UNKNOWN
} ImportKind;

typedef struct {
    uint32_t type_idx;
    int is_import;
    ImportKind imp_kind;
    const uint8_t *code;
    uint32_t code_len;
    uint32_t nlocals;
    uint32_t body_off; // offset from code start to first opcode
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
    uint32_t pc;
    uint32_t end_pc;
    uint32_t cont_pc;
    uint32_t sp_base;
    uint32_t arity;
    uint8_t kind; // 0=block, 1=loop, 2=if
} WLabel;

typedef struct {
    uint32_t func_idx;
    uint32_t pc;
    uint32_t sp_base;
    uint32_t lp_base;
    uint32_t lb_base;
    uint32_t nparams;
    uint32_t nresults;
    uint32_t nlocals_total;
} WFrame;

typedef struct {
    int in_use;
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

    int32_t fn_initialize;
    int32_t fn_start;
    int32_t fn_abi_version;
    int32_t fn_alloc;
    int32_t fn_free;
    int32_t fn_dispatch;
    int has_cmd_start_export;

    // Runtime execution state (persisted across cooperative host calls)
    WVal stack[TC_WASM_MAX_STACK];
    uint32_t sp;
    WVal locals[TC_WASM_MAX_LOCALS];
    uint32_t lp;
    WLabel labels[TC_WASM_MAX_LABELS];
    uint32_t lbp;
    WFrame frames[TC_WASM_MAX_FRAMES];
    uint32_t fp;

    uint64_t fuel_limit;
    uint64_t fuel_used;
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

static uint32_t block_arity(const WasmInst *inst, int64_t bt) {
    if (bt == -64) return 0; // empty 0x40
    if (bt < 0) return 1;    // single value type (0x7F..0x7C)
    uint32_t ti = (uint32_t)bt;
    if (ti < inst->ntypes) return inst->types[ti].nresults;
    return 0;
}

static uint32_t find_matching_else_or_end(const uint8_t *code, uint32_t len, uint32_t start_pc, int want_else) {
    uint32_t pc = start_pc;
    int depth = 0;
    int ok = 1;
    while (pc < len && ok) {
        uint8_t op = code[pc++];
        switch (op) {
            case 0x02: case 0x03: case 0x04: // block, loop, if
                (void)read_leb_i64(code, len, &pc, &ok);
                depth++;
                break;
            case 0x05: // else
                if (depth == 0 && want_else) return pc;
                break;
            case 0x0B: // end
                if (depth == 0) return pc;
                depth--;
                break;
            case 0x0C: case 0x0D: case 0x10: case 0x20: case 0x21: case 0x22: case 0x23: case 0x24:
            case 0x3F: case 0x40: case 0x41:
                (void)read_leb_i32(code, len, &pc, &ok);
                break;
            case 0x42:
                (void)read_leb_i64(code, len, &pc, &ok);
                break;
            case 0x43: pc += 4; break;
            case 0x44: pc += 8; break;
            case 0x0E: { // br_table
                uint32_t cnt = read_leb_u32(code, len, &pc, &ok);
                for (uint32_t i = 0; i <= cnt && ok; i++) (void)read_leb_u32(code, len, &pc, &ok);
                break;
            }
            case 0x11: // call_indirect
                (void)read_leb_u32(code, len, &pc, &ok);
                (void)read_leb_u32(code, len, &pc, &ok);
                break;
            case 0x28: case 0x29: case 0x2A: case 0x2B: case 0x2C: case 0x2D: case 0x2E: case 0x2F:
            case 0x30: case 0x31: case 0x32: case 0x33: case 0x34: case 0x35: case 0x36: case 0x37:
            case 0x38: case 0x39: case 0x3A: case 0x3B: case 0x3C: case 0x3D: case 0x3E:
                (void)read_leb_u32(code, len, &pc, &ok); // align
                (void)read_leb_u32(code, len, &pc, &ok); // offset
                break;
            case 0xFC: {
                uint32_t sub = read_leb_u32(code, len, &pc, &ok);
                if (sub == 8) { (void)read_leb_u32(code, len, &pc, &ok); (void)read_leb_u32(code, len, &pc, &ok); }
                else if (sub == 9) { (void)read_leb_u32(code, len, &pc, &ok); }
                else if (sub == 10) { (void)read_leb_u32(code, len, &pc, &ok); (void)read_leb_u32(code, len, &pc, &ok); }
                else if (sub == 11) { (void)read_leb_u32(code, len, &pc, &ok); }
                break;
            }
            default:
                break;
        }
    }
    return len;
}

static ImportKind classify_import(const char *mod, uint32_t mlen, const char *name, uint32_t nlen) {
    if (mlen == 9 && memcmp(mod, "towncrier", 9) == 0 && nlen == 12 && memcmp(name, "tc_host_call", 12) == 0) {
        return IMP_HOST_CALL;
    }
    if (mlen == 22 && memcmp(mod, "wasi_snapshot_preview1", 22) == 0) {
        if (nlen == 8 && memcmp(name, "fd_write", 8) == 0) return IMP_WASI_FD_WRITE;
        if (nlen == 7 && memcmp(name, "fd_read", 7) == 0) return IMP_WASI_FD_READ;
        if (nlen == 8 && memcmp(name, "fd_close", 8) == 0) return IMP_WASI_FD_CLOSE;
        if (nlen == 13 && memcmp(name, "fd_fdstat_get", 13) == 0) return IMP_WASI_FD_FDSTAT_GET;
        if (nlen == 14 && memcmp(name, "fd_prestat_get", 14) == 0) return IMP_WASI_FD_PRESTAT_GET;
        if (nlen == 19 && memcmp(name, "fd_prestat_dir_name", 19) == 0) return IMP_WASI_FD_PRESTAT_DIR_NAME;
        if (nlen == 7 && memcmp(name, "fd_seek", 7) == 0) return IMP_WASI_FD_SEEK;
        if (nlen == 14 && memcmp(name, "clock_time_get", 14) == 0) return IMP_WASI_CLOCK_TIME_GET;
        if (nlen == 10 && memcmp(name, "random_get", 10) == 0) return IMP_WASI_RANDOM_GET;
        if (nlen == 14 && memcmp(name, "args_sizes_get", 14) == 0) return IMP_WASI_ARGS_SIZES_GET;
        if (nlen == 8 && memcmp(name, "args_get", 8) == 0) return IMP_WASI_ARGS_GET;
        if (nlen == 17 && memcmp(name, "environ_sizes_get", 17) == 0) return IMP_WASI_ENVIRON_SIZES_GET;
        if (nlen == 11 && memcmp(name, "environ_get", 11) == 0) return IMP_WASI_ENVIRON_GET;
        if (nlen == 11 && memcmp(name, "poll_oneoff", 11) == 0) return IMP_WASI_POLL_ONEOFF;
        if (nlen == 11 && memcmp(name, "sched_yield", 11) == 0) return IMP_WASI_SCHED_YIELD;
        if (nlen == 9 && memcmp(name, "proc_exit", 9) == 0) return IMP_WASI_PROC_EXIT;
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
    free(inst->funcs);
    free(inst->table);
    free(inst->mem);
    free(inst->globals);
    if (inst->data_segs) {
        for (uint32_t i = 0; i < inst->ndata; i++) free(inst->data_segs[i].bytes);
        free(inst->data_segs);
    }
    free(inst->wasm_copy);
    memset(inst, 0, sizeof(*inst));
}

static int mem_bounds_ok(const WasmInst *inst, uint64_t addr, uint64_t sz) {
    if (!inst->mem) return 0;
    uint64_t total = (uint64_t)inst->mem_pages * TC_WASM_PAGE_SIZE;
    return addr <= total && sz <= total - addr;
}

static int mem_grow(WasmInst *inst, uint32_t delta, int32_t *old_pages_out) {
    uint32_t old_p = inst->mem_pages;
    if (delta == 0) { *old_pages_out = (int32_t)old_p; return 1; }
    uint64_t new_p = (uint64_t)old_p + (uint64_t)delta;
    if (new_p > inst->sandbox_max_pages || new_p > inst->mem_max_pages || new_p > 65536u) {
        *old_pages_out = -1;
        return 1; // WASM returns -1 on failed grow instead of trapping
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
        (void)fread(dst, 1, len, f);
        fclose(f);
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
            uint32_t written = 0;
            for (uint32_t i = 0; i < iovs_len; i++) {
                uint64_t off = (uint64_t)iovs + (uint64_t)i * 8u;
                if (!mem_bounds_ok(inst, off, 8u)) { *ret_out = w_i32(21); return 1; }
                uint32_t ptr = 0, blen = 0;
                memcpy(&ptr, inst->mem + off, 4);
                memcpy(&blen, inst->mem + off + 4, 4);
                if (!mem_bounds_ok(inst, ptr, blen)) { *ret_out = w_i32(21); return 1; }
                if (fd == 1 || fd == 2) { written += blen; }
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
        case IMP_WASI_SCHED_YIELD:
        case IMP_WASI_POLL_ONEOFF:
            *ret_out = w_i32(0);
            return 1;
        case IMP_WASI_FD_FDSTAT_GET: {
            if (nparams >= 2 && mem_bounds_ok(inst, as_u32(args[1]), 24u)) {
                memset(inst->mem + as_u32(args[1]), 0, 24u);
                inst->mem[as_u32(args[1])] = 2; // character device
            }
            *ret_out = w_i32(0);
            return 1;
        }
        case IMP_WASI_FD_PRESTAT_GET:
        case IMP_WASI_FD_PRESTAT_DIR_NAME:
            *ret_out = w_i32(8); // EBADF (no preopened host dirs -> sandboxed!)
            return 1;
        case IMP_WASI_FD_SEEK:
            *ret_out = w_i32(70); // ESPIPE
            return 1;
        case IMP_WASI_CLOCK_TIME_GET: {
            if (nparams >= 3 && mem_bounds_ok(inst, as_u32(args[2]), 8u)) {
                uint64_t ns = host_monotonic_or_wall_ns((int)as_u32(args[0]));
                memcpy(inst->mem + as_u32(args[2]), &ns, 8);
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
        case IMP_WASI_PROC_EXIT:
            inst->exited = 1;
            inst->exit_code = nparams >= 1 ? as_i32(args[0]) : 0;
            inst->running = 0;
            *has_ret = 0;
            return 1;
        default:
            set_err("unsupported imported function called");
            return 0;
    }
}

static int push_frame(WasmInst *inst, uint32_t func_idx, const WVal *args) {
    if (func_idx >= inst->nfuncs) { set_err("invalid function index"); return 0; }
    WFunc *fn = &inst->funcs[func_idx];
    if (fn->type_idx >= inst->ntypes) { set_err("invalid type index"); return 0; }
    WType *ty = &inst->types[fn->type_idx];
    if (inst->fp >= TC_WASM_MAX_FRAMES) { set_err("wasm call stack overflow"); return 0; }
    uint32_t ntot = ty->nparams + fn->nlocals;
    if (inst->lp + ntot > TC_WASM_MAX_LOCALS) { set_err("wasm locals overflow"); return 0; }

    WFrame *fr = &inst->frames[inst->fp++];
    fr->func_idx = func_idx;
    fr->pc = fn->body_off;
    fr->sp_base = inst->sp;
    fr->lp_base = inst->lp;
    fr->lb_base = inst->lbp;
    fr->nparams = ty->nparams;
    fr->nresults = ty->nresults;
    fr->nlocals_total = ntot;

    for (uint32_t i = 0; i < ty->nparams; i++) inst->locals[inst->lp + i] = args[i];
    for (uint32_t i = ty->nparams; i < ntot; i++) inst->locals[inst->lp + i].bits = 0;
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
        } else { *ok = 0; return 0; }
    }
    *ok = 0;
    return 0;
}

// Execute current call stack until completion (0), cooperative host call (1), or trap/error (-1).
static int run_loop(WasmInst *inst) {
    while (inst->running && inst->fp > 0) {
        if (++inst->fuel_used > inst->fuel_limit) {
            inst->running = 0;
            set_err("wasm fuel limit exceeded");
            return -1;
        }
        WFrame *fr = &inst->frames[inst->fp - 1];
        WFunc *fn = &inst->funcs[fr->func_idx];
        const uint8_t *code = fn->code;
        uint32_t clen = fn->code_len;
        if (fr->pc >= clen) {
            inst->running = 0;
            set_err("unexpected end of wasm code");
            return -1;
        }
        uint8_t op = code[fr->pc++];
        int ok = 1;
        switch (op) {
            case 0x00: // unreachable
                inst->running = 0; set_err("wasm trap: unreachable"); return -1;
            case 0x01: // nop
                break;
            case 0x02: { // block
                int64_t bt = read_leb_i64(code, clen, &fr->pc, &ok);
                if (!ok || inst->lbp >= TC_WASM_MAX_LABELS) { set_err("label overflow"); return -1; }
                uint32_t end_pc = find_matching_else_or_end(code, clen, fr->pc, 0);
                WLabel *lb = &inst->labels[inst->lbp++];
                lb->pc = fr->pc; lb->end_pc = end_pc; lb->cont_pc = end_pc;
                lb->sp_base = inst->sp; lb->arity = block_arity(inst, bt); lb->kind = 0;
                break;
            }
            case 0x03: { // loop
                int64_t bt = read_leb_i64(code, clen, &fr->pc, &ok);
                if (!ok || inst->lbp >= TC_WASM_MAX_LABELS) { set_err("label overflow"); return -1; }
                uint32_t end_pc = find_matching_else_or_end(code, clen, fr->pc, 0);
                WLabel *lb = &inst->labels[inst->lbp++];
                lb->pc = fr->pc; lb->end_pc = end_pc; lb->cont_pc = fr->pc;
                lb->sp_base = inst->sp; lb->arity = block_arity(inst, bt); lb->kind = 1;
                break;
            }
            case 0x04: { // if
                int64_t bt = read_leb_i64(code, clen, &fr->pc, &ok);
                if (!ok || inst->sp == 0 || inst->lbp >= TC_WASM_MAX_LABELS) { set_err("if underflow"); return -1; }
                int32_t cond = as_i32(inst->stack[--inst->sp]);
                uint32_t end_pc = find_matching_else_or_end(code, clen, fr->pc, 0);
                if (cond) {
                    WLabel *lb = &inst->labels[inst->lbp++];
                    lb->pc = fr->pc; lb->end_pc = end_pc; lb->cont_pc = end_pc;
                    lb->sp_base = inst->sp; lb->arity = block_arity(inst, bt); lb->kind = 2;
                } else {
                    uint32_t else_pc = find_matching_else_or_end(code, clen, fr->pc, 1);
                    if (else_pc < end_pc) {
                        fr->pc = else_pc;
                        WLabel *lb = &inst->labels[inst->lbp++];
                        lb->pc = else_pc; lb->end_pc = end_pc; lb->cont_pc = end_pc;
                        lb->sp_base = inst->sp; lb->arity = block_arity(inst, bt); lb->kind = 2;
                    } else {
                        fr->pc = end_pc;
                    }
                }
                break;
            }
            case 0x05: { // else (reached at end of true branch -> jump to end)
                if (inst->lbp <= fr->lb_base) { set_err("misplaced else"); return -1; }
                WLabel lb = inst->labels[--inst->lbp];
                fr->pc = lb.end_pc;
                break;
            }
            case 0x0B: { // end
                if (inst->lbp > fr->lb_base) {
                    inst->lbp--;
                } else {
                    // Return from function frame
                    uint32_t nr = fr->nresults;
                    WVal res_tmp[8];
                    if (nr > 8 || inst->sp < nr) { set_err("return stack mismatch"); return -1; }
                    for (uint32_t i = 0; i < nr; i++) res_tmp[nr - 1 - i] = inst->stack[--inst->sp];
                    inst->sp = fr->sp_base;
                    inst->lp = fr->lp_base;
                    inst->lbp = fr->lb_base;
                    inst->fp--;
                    for (uint32_t i = 0; i < nr; i++) inst->stack[inst->sp++] = res_tmp[i];
                }
                break;
            }
            case 0x0C: // br
            case 0x0D: { // br_if
                uint32_t depth = read_leb_u32(code, clen, &fr->pc, &ok);
                if (!ok) { set_err("bad br depth"); return -1; }
                int do_br = 1;
                if (op == 0x0D) {
                    if (inst->sp == 0) { set_err("br_if underflow"); return -1; }
                    do_br = (as_i32(inst->stack[--inst->sp]) != 0);
                }
                if (do_br) {
                    if (depth >= (inst->lbp - fr->lb_base)) {
                        // Branch out of function body == return
                        uint32_t nr = fr->nresults;
                        WVal res_tmp[8];
                        if (nr > 8 || inst->sp < nr) { set_err("br return mismatch"); return -1; }
                        for (uint32_t i = 0; i < nr; i++) res_tmp[nr - 1 - i] = inst->stack[--inst->sp];
                        inst->sp = fr->sp_base; inst->lp = fr->lp_base; inst->lbp = fr->lb_base; inst->fp--;
                        for (uint32_t i = 0; i < nr; i++) inst->stack[inst->sp++] = res_tmp[i];
                    } else {
                        uint32_t target_idx = inst->lbp - 1 - depth;
                        WLabel lb = inst->labels[target_idx];
                        if (lb.kind == 1) { // loop
                            inst->sp = lb.sp_base;
                            inst->lbp = target_idx + 1;
                            fr->pc = lb.cont_pc;
                        } else {
                            uint32_t ar = lb.arity;
                            WVal tmp[8];
                            if (ar > 8 || inst->sp < ar) { set_err("br arity mismatch"); return -1; }
                            for (uint32_t i = 0; i < ar; i++) tmp[ar - 1 - i] = inst->stack[--inst->sp];
                            inst->sp = lb.sp_base;
                            inst->lbp = target_idx;
                            for (uint32_t i = 0; i < ar; i++) inst->stack[inst->sp++] = tmp[i];
                            fr->pc = lb.end_pc;
                        }
                    }
                }
                break;
            }
            case 0x0E: { // br_table
                uint32_t cnt = read_leb_u32(code, clen, &fr->pc, &ok);
                uint32_t *tgs = (uint32_t *)malloc((size_t)(cnt + 1) * sizeof(uint32_t));
                if (!tgs) return -1;
                for (uint32_t i = 0; i <= cnt && ok; i++) tgs[i] = read_leb_u32(code, clen, &fr->pc, &ok);
                if (!ok || inst->sp == 0) { free(tgs); set_err("bad br_table"); return -1; }
                uint32_t idx = as_u32(inst->stack[--inst->sp]);
                uint32_t depth = idx < cnt ? tgs[idx] : tgs[cnt];
                free(tgs);
                if (depth >= (inst->lbp - fr->lb_base)) {
                    uint32_t nr = fr->nresults;
                    WVal res_tmp[8];
                    if (nr > 8 || inst->sp < nr) return -1;
                    for (uint32_t i = 0; i < nr; i++) res_tmp[nr - 1 - i] = inst->stack[--inst->sp];
                    inst->sp = fr->sp_base; inst->lp = fr->lp_base; inst->lbp = fr->lb_base; inst->fp--;
                    for (uint32_t i = 0; i < nr; i++) inst->stack[inst->sp++] = res_tmp[i];
                } else {
                    uint32_t target_idx = inst->lbp - 1 - depth;
                    WLabel lb = inst->labels[target_idx];
                    if (lb.kind == 1) {
                        inst->sp = lb.sp_base; inst->lbp = target_idx + 1; fr->pc = lb.cont_pc;
                    } else {
                        uint32_t ar = lb.arity;
                        WVal tmp[8];
                        if (ar > 8 || inst->sp < ar) return -1;
                        for (uint32_t i = 0; i < ar; i++) tmp[ar - 1 - i] = inst->stack[--inst->sp];
                        inst->sp = lb.sp_base; inst->lbp = target_idx;
                        for (uint32_t i = 0; i < ar; i++) inst->stack[inst->sp++] = tmp[i];
                        fr->pc = lb.end_pc;
                    }
                }
                break;
            }
            case 0x0F: { // return
                uint32_t nr = fr->nresults;
                WVal res_tmp[8];
                if (nr > 8 || inst->sp < nr) { set_err("return underflow"); return -1; }
                for (uint32_t i = 0; i < nr; i++) res_tmp[nr - 1 - i] = inst->stack[--inst->sp];
                inst->sp = fr->sp_base; inst->lp = fr->lp_base; inst->lbp = fr->lb_base; inst->fp--;
                for (uint32_t i = 0; i < nr; i++) inst->stack[inst->sp++] = res_tmp[i];
                break;
            }
            case 0x10: // call
            case 0x11: { // call_indirect
                uint32_t fidx = 0;
                if (op == 0x10) {
                    fidx = read_leb_u32(code, clen, &fr->pc, &ok);
                } else {
                    (void)read_leb_u32(code, clen, &fr->pc, &ok); // type_idx
                    (void)read_leb_u32(code, clen, &fr->pc, &ok); // table_idx
                    if (!ok || inst->sp == 0) { set_err("call_indirect underflow"); return -1; }
                    uint32_t elem = as_u32(inst->stack[--inst->sp]);
                    if (elem >= inst->table_len || inst->table[elem] == 0xFFFFFFFFu) {
                        set_err("wasm trap: invalid indirect call index");
                        return -1;
                    }
                    fidx = inst->table[elem];
                }
                if (!ok || fidx >= inst->nfuncs) { set_err("bad call target"); return -1; }
                WFunc *cf = &inst->funcs[fidx];
                WType *cty = &inst->types[cf->type_idx];
                if (inst->sp < cty->nparams) { set_err("call arg underflow"); return -1; }
                WVal args[16];
                if (cty->nparams > 16) { set_err("too many call args"); return -1; }
                for (uint32_t i = 0; i < cty->nparams; i++) args[cty->nparams - 1 - i] = inst->stack[--inst->sp];
                if (cf->is_import) {
                    if (cf->imp_kind == IMP_HOST_CALL) {
                        if (cty->nparams < 4) { set_err("tc_host_call needs 4 args"); return -1; }
                        inst->pending_req_ptr = as_i32(args[0]);
                        inst->pending_req_len = as_i32(args[1]);
                        inst->pending_resp_ptr = as_i32(args[2]);
                        inst->pending_resp_cap = as_i32(args[3]);
                        inst->yielded_host = 1;
                        return 1; // cooperative yield to Blood host!
                    }
                    WVal rv = {0}; int has_rv = 0;
                    if (!exec_wasi(inst, cf->imp_kind, cty->nparams, args, &rv, &has_rv)) {
                        inst->running = 0;
                        return -1;
                    }
                    if (!inst->running) return 0; // proc_exit
                    if (has_rv && cty->nresults > 0) inst->stack[inst->sp++] = rv;
                } else {
                    if (!push_frame(inst, fidx, args)) { inst->running = 0; return -1; }
                }
                break;
            }
            case 0x1A: // drop
                if (inst->sp > 0) inst->sp--;
                break;
            case 0x1B: { // select
                if (inst->sp < 3) { set_err("select underflow"); return -1; }
                int32_t c = as_i32(inst->stack[--inst->sp]);
                WVal b = inst->stack[--inst->sp];
                WVal a = inst->stack[--inst->sp];
                inst->stack[inst->sp++] = c ? a : b;
                break;
            }
            case 0x20: { uint32_t i = read_leb_u32(code, clen, &fr->pc, &ok); inst->stack[inst->sp++] = inst->locals[fr->lp_base + i]; break; }
            case 0x21: { uint32_t i = read_leb_u32(code, clen, &fr->pc, &ok); inst->locals[fr->lp_base + i] = inst->stack[--inst->sp]; break; }
            case 0x22: { uint32_t i = read_leb_u32(code, clen, &fr->pc, &ok); inst->locals[fr->lp_base + i] = inst->stack[inst->sp - 1]; break; }
            case 0x23: { uint32_t i = read_leb_u32(code, clen, &fr->pc, &ok); if (i < inst->nglobals) inst->stack[inst->sp++] = inst->globals[i].val; break; }
            case 0x24: { uint32_t i = read_leb_u32(code, clen, &fr->pc, &ok); if (i < inst->nglobals) inst->globals[i].val = inst->stack[--inst->sp]; break; }
            case 0x28: case 0x29: case 0x2A: case 0x2B: case 0x2C: case 0x2D: case 0x2E: case 0x2F:
            case 0x30: case 0x31: case 0x32: case 0x33: case 0x34: case 0x35: {
                (void)read_leb_u32(code, clen, &fr->pc, &ok); // align
                uint32_t off = read_leb_u32(code, clen, &fr->pc, &ok);
                uint64_t addr = (uint64_t)as_u32(inst->stack[--inst->sp]) + (uint64_t)off;
                uint32_t sz = (op == 0x29 || op == 0x2B) ? 8 : (op == 0x28 || op == 0x2A || op == 0x34 || op == 0x35) ? 4 : (op == 0x2C || op == 0x2D || op == 0x30 || op == 0x31) ? 1 : 2;
                if (!mem_bounds_ok(inst, addr, sz)) { inst->running = 0; set_err("wasm trap: oob load"); return -1; }
                const uint8_t *p = inst->mem + addr;
                switch (op) {
                    case 0x28: case 0x2A: { uint32_t u; memcpy(&u, p, 4); inst->stack[inst->sp++] = w_u32(u); break; }
                    case 0x29: case 0x2B: { uint64_t u; memcpy(&u, p, 8); inst->stack[inst->sp++] = w_u64(u); break; }
                    case 0x2C: inst->stack[inst->sp++] = w_i32((int8_t)p[0]); break;
                    case 0x2D: inst->stack[inst->sp++] = w_u32(p[0]); break;
                    case 0x2E: { int16_t s; memcpy(&s, p, 2); inst->stack[inst->sp++] = w_i32(s); break; }
                    case 0x2F: { uint16_t u; memcpy(&u, p, 2); inst->stack[inst->sp++] = w_u32(u); break; }
                    case 0x30: inst->stack[inst->sp++] = w_i64((int8_t)p[0]); break;
                    case 0x31: inst->stack[inst->sp++] = w_u64(p[0]); break;
                    case 0x32: { int16_t s; memcpy(&s, p, 2); inst->stack[inst->sp++] = w_i64(s); break; }
                    case 0x33: { uint16_t u; memcpy(&u, p, 2); inst->stack[inst->sp++] = w_u64(u); break; }
                    case 0x34: { int32_t s; memcpy(&s, p, 4); inst->stack[inst->sp++] = w_i64(s); break; }
                    case 0x35: { uint32_t u; memcpy(&u, p, 4); inst->stack[inst->sp++] = w_u64(u); break; }
                }
                break;
            }
            case 0x36: case 0x37: case 0x38: case 0x39: case 0x3A: case 0x3B: case 0x3C: case 0x3D: case 0x3E: {
                (void)read_leb_u32(code, clen, &fr->pc, &ok);
                uint32_t off = read_leb_u32(code, clen, &fr->pc, &ok);
                WVal v = inst->stack[--inst->sp];
                uint64_t addr = (uint64_t)as_u32(inst->stack[--inst->sp]) + (uint64_t)off;
                uint32_t sz = (op == 0x37 || op == 0x39) ? 8 : (op == 0x36 || op == 0x38 || op == 0x3E) ? 4 : (op == 0x3A || op == 0x3C) ? 1 : 2;
                if (!mem_bounds_ok(inst, addr, sz)) { inst->running = 0; set_err("wasm trap: oob store"); return -1; }
                memcpy(inst->mem + addr, &v.bits, sz);
                break;
            }
            case 0x3F: (void)read_leb_u32(code, clen, &fr->pc, &ok); inst->stack[inst->sp++] = w_u32(inst->mem_pages); break;
            case 0x40: {
                (void)read_leb_u32(code, clen, &fr->pc, &ok);
                uint32_t d = as_u32(inst->stack[--inst->sp]);
                int32_t oldp = -1;
                mem_grow(inst, d, &oldp);
                inst->stack[inst->sp++] = w_i32(oldp);
                break;
            }
            case 0x41: inst->stack[inst->sp++] = w_i32(read_leb_i32(code, clen, &fr->pc, &ok)); break;
            case 0x42: inst->stack[inst->sp++] = w_i64(read_leb_i64(code, clen, &fr->pc, &ok)); break;
            case 0x43: { uint32_t u; memcpy(&u, code + fr->pc, 4); fr->pc += 4; inst->stack[inst->sp++] = w_u32(u); break; }
            case 0x44: { uint64_t u; memcpy(&u, code + fr->pc, 8); fr->pc += 8; inst->stack[inst->sp++] = w_u64(u); break; }
            // i32 comparisons
            case 0x45: { int32_t a = as_i32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a == 0); break; }
            case 0x46: { int32_t b = as_i32(inst->stack[--inst->sp]), a = as_i32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a == b); break; }
            case 0x47: { int32_t b = as_i32(inst->stack[--inst->sp]), a = as_i32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a != b); break; }
            case 0x48: { int32_t b = as_i32(inst->stack[--inst->sp]), a = as_i32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a < b); break; }
            case 0x49: { uint32_t b = as_u32(inst->stack[--inst->sp]), a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a < b); break; }
            case 0x4A: { int32_t b = as_i32(inst->stack[--inst->sp]), a = as_i32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a > b); break; }
            case 0x4B: { uint32_t b = as_u32(inst->stack[--inst->sp]), a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a > b); break; }
            case 0x4C: { int32_t b = as_i32(inst->stack[--inst->sp]), a = as_i32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a <= b); break; }
            case 0x4D: { uint32_t b = as_u32(inst->stack[--inst->sp]), a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a <= b); break; }
            case 0x4E: { int32_t b = as_i32(inst->stack[--inst->sp]), a = as_i32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a >= b); break; }
            case 0x4F: { uint32_t b = as_u32(inst->stack[--inst->sp]), a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a >= b); break; }
            // i64 comparisons
            case 0x50: { int64_t a = as_i64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a == 0); break; }
            case 0x51: { int64_t b = as_i64(inst->stack[--inst->sp]), a = as_i64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a == b); break; }
            case 0x52: { int64_t b = as_i64(inst->stack[--inst->sp]), a = as_i64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a != b); break; }
            case 0x53: { int64_t b = as_i64(inst->stack[--inst->sp]), a = as_i64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a < b); break; }
            case 0x54: { uint64_t b = as_u64(inst->stack[--inst->sp]), a = as_u64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a < b); break; }
            case 0x55: { int64_t b = as_i64(inst->stack[--inst->sp]), a = as_i64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a > b); break; }
            case 0x56: { uint64_t b = as_u64(inst->stack[--inst->sp]), a = as_u64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a > b); break; }
            case 0x57: { int64_t b = as_i64(inst->stack[--inst->sp]), a = as_i64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a <= b); break; }
            case 0x58: { uint64_t b = as_u64(inst->stack[--inst->sp]), a = as_u64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a <= b); break; }
            case 0x59: { int64_t b = as_i64(inst->stack[--inst->sp]), a = as_i64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a >= b); break; }
            case 0x5A: { uint64_t b = as_u64(inst->stack[--inst->sp]), a = as_u64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a >= b); break; }
            // i32 arithmetic/bitwise
            case 0x6A: { uint32_t b = as_u32(inst->stack[--inst->sp]), a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u32(a + b); break; }
            case 0x6B: { uint32_t b = as_u32(inst->stack[--inst->sp]), a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u32(a - b); break; }
            case 0x6C: { uint32_t b = as_u32(inst->stack[--inst->sp]), a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u32(a * b); break; }
            case 0x6D: { int32_t b = as_i32(inst->stack[--inst->sp]), a = as_i32(inst->stack[--inst->sp]); if (b == 0) { set_err("div0"); return -1; } inst->stack[inst->sp++] = w_i32((a == INT32_MIN && b == -1) ? a : a / b); break; }
            case 0x6E: { uint32_t b = as_u32(inst->stack[--inst->sp]), a = as_u32(inst->stack[--inst->sp]); if (b == 0) { set_err("div0"); return -1; } inst->stack[inst->sp++] = w_u32(a / b); break; }
            case 0x6F: { int32_t b = as_i32(inst->stack[--inst->sp]), a = as_i32(inst->stack[--inst->sp]); if (b == 0) { set_err("div0"); return -1; } inst->stack[inst->sp++] = w_i32((a == INT32_MIN && b == -1) ? 0 : a % b); break; }
            case 0x70: { uint32_t b = as_u32(inst->stack[--inst->sp]), a = as_u32(inst->stack[--inst->sp]); if (b == 0) { set_err("div0"); return -1; } inst->stack[inst->sp++] = w_u32(a % b); break; }
            case 0x71: { uint32_t b = as_u32(inst->stack[--inst->sp]), a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u32(a & b); break; }
            case 0x72: { uint32_t b = as_u32(inst->stack[--inst->sp]), a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u32(a | b); break; }
            case 0x73: { uint32_t b = as_u32(inst->stack[--inst->sp]), a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u32(a ^ b); break; }
            case 0x74: { uint32_t b = as_u32(inst->stack[--inst->sp]) & 31u, a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u32(a << b); break; }
            case 0x75: { uint32_t b = as_u32(inst->stack[--inst->sp]) & 31u; int32_t a = as_i32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32(a >> b); break; }
            case 0x76: { uint32_t b = as_u32(inst->stack[--inst->sp]) & 31u, a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u32(a >> b); break; }
            case 0x77: { uint32_t b = as_u32(inst->stack[--inst->sp]) & 31u, a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u32(b ? (a << b) | (a >> (32u - b)) : a); break; }
            case 0x78: { uint32_t b = as_u32(inst->stack[--inst->sp]) & 31u, a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u32(b ? (a >> b) | (a << (32u - b)) : a); break; }
            // i64 arithmetic/bitwise
            case 0x7C: { uint64_t b = as_u64(inst->stack[--inst->sp]), a = as_u64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u64(a + b); break; }
            case 0x7D: { uint64_t b = as_u64(inst->stack[--inst->sp]), a = as_u64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u64(a - b); break; }
            case 0x7E: { uint64_t b = as_u64(inst->stack[--inst->sp]), a = as_u64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u64(a * b); break; }
            case 0x83: { uint64_t b = as_u64(inst->stack[--inst->sp]), a = as_u64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u64(a & b); break; }
            case 0x84: { uint64_t b = as_u64(inst->stack[--inst->sp]), a = as_u64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u64(a | b); break; }
            case 0x85: { uint64_t b = as_u64(inst->stack[--inst->sp]), a = as_u64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u64(a ^ b); break; }
            case 0x86: { uint64_t b = as_u64(inst->stack[--inst->sp]) & 63u, a = as_u64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u64(a << b); break; }
            case 0x87: { uint64_t b = as_u64(inst->stack[--inst->sp]) & 63u; int64_t a = as_i64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i64(a >> b); break; }
            case 0x88: { uint64_t b = as_u64(inst->stack[--inst->sp]) & 63u, a = as_u64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u64(a >> b); break; }
            // conversions & sign extension
            case 0xA7: { uint64_t a = as_u64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u32((uint32_t)a); break; }
            case 0xAC: { int32_t a = as_i32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i64((int64_t)a); break; }
            case 0xAD: { uint32_t a = as_u32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_u64((uint64_t)a); break; }
            case 0xC0: { int32_t a = as_i32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32((int8_t)a); break; }
            case 0xC1: { int32_t a = as_i32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i32((int16_t)a); break; }
            case 0xC2: { int64_t a = as_i64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i64((int8_t)a); break; }
            case 0xC3: { int64_t a = as_i64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i64((int16_t)a); break; }
            case 0xC4: { int64_t a = as_i64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_i64((int32_t)a); break; }
            case 0x92: { float b = as_f32(inst->stack[--inst->sp]), a = as_f32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_f32(a + b); break; }
            case 0x93: { float b = as_f32(inst->stack[--inst->sp]), a = as_f32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_f32(a - b); break; }
            case 0x94: { float b = as_f32(inst->stack[--inst->sp]), a = as_f32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_f32(a * b); break; }
            case 0x95: { float b = as_f32(inst->stack[--inst->sp]), a = as_f32(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_f32(a / b); break; }
            case 0xA0: { double b = as_f64(inst->stack[--inst->sp]), a = as_f64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_f64(a + b); break; }
            case 0xA1: { double b = as_f64(inst->stack[--inst->sp]), a = as_f64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_f64(a - b); break; }
            case 0xA2: { double b = as_f64(inst->stack[--inst->sp]), a = as_f64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_f64(a * b); break; }
            case 0xA3: { double b = as_f64(inst->stack[--inst->sp]), a = as_f64(inst->stack[--inst->sp]); inst->stack[inst->sp++] = w_f64(a / b); break; }
            case 0xFC: { // bulk memory & saturating conversions
                uint32_t sub = read_leb_u32(code, clen, &fr->pc, &ok);
                if (sub == 8) { // memory.init
                    uint32_t di = read_leb_u32(code, clen, &fr->pc, &ok);
                    (void)read_leb_u32(code, clen, &fr->pc, &ok);
                    uint32_t n = as_u32(inst->stack[--inst->sp]);
                    uint32_t s = as_u32(inst->stack[--inst->sp]);
                    uint32_t d = as_u32(inst->stack[--inst->sp]);
                    if (di >= inst->ndata || inst->data_segs[di].dropped || s + n > inst->data_segs[di].len || !mem_bounds_ok(inst, d, n)) {
                        inst->running = 0; set_err("memory.init oob"); return -1;
                    }
                    if (n > 0) memcpy(inst->mem + d, inst->data_segs[di].bytes + s, n);
                } else if (sub == 9) { // data.drop
                    uint32_t di = read_leb_u32(code, clen, &fr->pc, &ok);
                    if (di < inst->ndata) inst->data_segs[di].dropped = 1;
                } else if (sub == 10) { // memory.copy
                    (void)read_leb_u32(code, clen, &fr->pc, &ok);
                    (void)read_leb_u32(code, clen, &fr->pc, &ok);
                    uint32_t n = as_u32(inst->stack[--inst->sp]);
                    uint32_t s = as_u32(inst->stack[--inst->sp]);
                    uint32_t d = as_u32(inst->stack[--inst->sp]);
                    if (!mem_bounds_ok(inst, s, n) || !mem_bounds_ok(inst, d, n)) {
                        inst->running = 0; set_err("memory.copy oob"); return -1;
                    }
                    if (n > 0) memmove(inst->mem + d, inst->mem + s, n);
                } else if (sub == 11) { // memory.fill
                    (void)read_leb_u32(code, clen, &fr->pc, &ok);
                    uint32_t n = as_u32(inst->stack[--inst->sp]);
                    uint8_t val = (uint8_t)as_u32(inst->stack[--inst->sp]);
                    uint32_t d = as_u32(inst->stack[--inst->sp]);
                    if (!mem_bounds_ok(inst, d, n)) {
                        inst->running = 0; set_err("memory.fill oob"); return -1;
                    }
                    if (n > 0) memset(inst->mem + d, val, n);
                } else {
                    inst->running = 0; set_err("unsupported 0xFC wasm opcode"); return -1;
                }
                break;
            }
            default: {
                char msg[96];
                snprintf(msg, sizeof(msg), "unsupported wasm opcode 0x%02X", op);
                inst->running = 0;
                set_err(msg);
                return -1;
            }
        }
    }
    if (inst->fp == 0 && inst->running) {
        inst->running = 0;
        if (inst->sp > 0) {
            inst->last_result_u64 = inst->stack[--inst->sp].bits;
        }
    }
    return 0;
}

static int run_sync_call(WasmInst *inst, int32_t fidx, uint32_t nargs, const WVal *args, uint64_t *res_out) {
    if (fidx < 0 || (uint32_t)fidx >= inst->nfuncs) { set_err("missing export"); return 0; }
    inst->sp = 0; inst->lp = 0; inst->lbp = 0; inst->fp = 0;
    inst->fuel_used = 0;
    inst->running = 1; inst->yielded_host = 0; inst->exited = 0;
    if (!push_frame(inst, (uint32_t)fidx, args)) return 0;
    int rc = run_loop(inst);
    if (rc != 0) return 0;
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
    inst->fuel_limit = fuel_limit > 0 ? fuel_limit : 20000000ULL;

    inst->wasm_copy = (uint8_t *)malloc((size_t)wasm_len);
    if (!inst->wasm_copy) { free_inst(inst); set_err("oom"); return -1; }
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
                    (void)read_leb_u32(buf, sec_end, &pos, &ok);
                    if (fl & 1) (void)read_leb_u32(buf, sec_end, &pos, &ok);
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
                uint32_t maxl = (fl & 1) ? read_leb_u32(buf, sec_end, &pos, &ok) : minl;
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
                    if (nlen == 11 && memcmp(nm, "_initialize", 11) == 0) inst->fn_initialize = (int32_t)idx;
                    else if (nlen == 6 && memcmp(nm, "_start", 6) == 0) inst->has_cmd_start_export = 1;
                    else if (nlen == 14 && memcmp(nm, "tc_abi_version", 14) == 0) inst->fn_abi_version = (int32_t)idx;
                    else if (nlen == 8 && memcmp(nm, "tc_alloc", 8) == 0) inst->fn_alloc = (int32_t)idx;
                    else if (nlen == 7 && memcmp(nm, "tc_free", 7) == 0) inst->fn_free = (int32_t)idx;
                    else if (nlen == 11 && memcmp(nm, "tc_dispatch", 11) == 0) inst->fn_dispatch = (int32_t)idx;
                }
            }
        } else if (sec_id == 8) { // Start
            inst->fn_start = (int32_t)read_leb_u32(buf, sec_end, &pos, &ok);
        } else if (sec_id == 9) { // Element
            uint32_t n = read_leb_u32(buf, sec_end, &pos, &ok);
            for (uint32_t i = 0; i < n && ok; i++) {
                uint32_t flags = read_leb_u32(buf, sec_end, &pos, &ok);
                if (flags == 0) {
                    uint32_t off = (uint32_t)eval_const_expr(inst, buf, sec_end, &pos, &ok);
                    uint32_t cnt = read_leb_u32(buf, sec_end, &pos, &ok);
                    for (uint32_t k = 0; k < cnt && ok; k++) {
                        uint32_t fi = read_leb_u32(buf, sec_end, &pos, &ok);
                        if (inst->table && off + k < inst->table_len) inst->table[off + k] = fi;
                    }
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
                inst->data_segs[i].len = dlen;
                inst->data_segs[i].bytes = dlen ? (uint8_t *)malloc(dlen) : NULL;
                if (dlen) memcpy(inst->data_segs[i].bytes, buf + pos, dlen);
                if (active) {
                    if (!mem_bounds_ok(inst, off, dlen)) { ok = 0; set_err("data segment oob"); break; }
                    if (dlen) memcpy(inst->mem + off, buf + pos, dlen);
                    inst->data_segs[i].dropped = 1;
                }
                pos += dlen;
            }
        }
        pos = sec_end;
    }
    free(decl_types);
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

uint64_t tc_wasm_abi_version(int32_t handle) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return 0;
    uint64_t res = 0;
    if (!run_sync_call(&g_inst[handle], g_inst[handle].fn_abi_version, 0, NULL, &res)) return 0;
    return res;
}

int32_t tc_wasm_alloc(int32_t handle, uint32_t size) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return -1;
    WVal a = w_u32(size);
    uint64_t res = 0;
    if (!run_sync_call(&g_inst[handle], g_inst[handle].fn_alloc, 1, &a, &res)) return -1;
    return (int32_t)(uint32_t)res;
}

void tc_wasm_guest_free(int32_t handle, uint32_t ptr) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return;
    if (g_inst[handle].fn_free < 0) return;
    WVal a = w_u32(ptr);
    (void)run_sync_call(&g_inst[handle], g_inst[handle].fn_free, 1, &a, NULL);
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

int32_t tc_wasm_dispatch_begin(int32_t handle, uint32_t req_ptr, uint32_t req_len) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return -1;
    WasmInst *inst = &g_inst[handle];
    if (inst->fn_dispatch < 0) { set_err("missing tc_dispatch export"); return -1; }
    WVal args[2] = { w_u32(req_ptr), w_u32(req_len) };
    inst->sp = 0; inst->lp = 0; inst->lbp = 0; inst->fp = 0;
    inst->fuel_used = 0;
    inst->running = 1; inst->yielded_host = 0; inst->exited = 0;
    inst->last_result_u64 = 0;
    return push_frame(inst, (uint32_t)inst->fn_dispatch, args) ? 0 : -1;
}

// Returns:
//   0 = finished (out_vals[0] = packed u64 result)
//   1 = cooperative tc_host_call pending (out_vals[0..3] = req_ptr, req_len, resp_ptr, resp_cap)
//  -1 = trap/error
int32_t tc_wasm_dispatch_step(int32_t handle, uint64_t *out_vals, int32_t out_cap) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return -1;
    WasmInst *inst = &g_inst[handle];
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
    if (rc == 0) {
        if (out_vals && out_cap >= 1) out_vals[0] = inst->last_result_u64;
        return 0;
    }
    return -1;
}

void tc_wasm_dispatch_host_reply(int32_t handle, int32_t ret_val) {
    if (handle < 0 || handle >= TC_WASM_MAX_HANDLES || !g_inst[handle].in_use) return;
    WasmInst *inst = &g_inst[handle];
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

// Dual-OS piped subprocess bridge for TownCrier (Blood):
// - Used by tc-stt (towncrier-whisper binary stdio TCWS/TCW2),
//   tc-models (tar -xjf archive extraction), and tc-pluginhost (native TCRP plugins).
// - Zero external deps; Linux uses fork/execvp/pipe/poll, Windows uses CreateProcessA/CreatePipe/PeekNamedPipe.

#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <stdio.h>

#define TC_MAX_PROCS 32

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>

typedef struct {
    int used;
    HANDLE proc;
    HANDLE thread;
    HANDLE stdin_w;
    HANDLE stdout_r;
} tc_proc_slot_t;

static SRWLOCK g_mu = SRWLOCK_INIT;
static tc_proc_slot_t g_slots[TC_MAX_PROCS];

static void mu_lock(void) { AcquireSRWLockExclusive(&g_mu); }
static void mu_unlock(void) { ReleaseSRWLockExclusive(&g_mu); }

static void close_slot_locked(tc_proc_slot_t *s) {
    if (!s->used) return;
    if (s->stdin_w) { CloseHandle(s->stdin_w); s->stdin_w = NULL; }
    if (s->stdout_r) { CloseHandle(s->stdout_r); s->stdout_r = NULL; }
    if (s->proc) {
        TerminateProcess(s->proc, 1);
        WaitForSingleObject(s->proc, 500);
        CloseHandle(s->proc);
        s->proc = NULL;
    }
    if (s->thread) { CloseHandle(s->thread); s->thread = NULL; }
    s->used = 0;
}

static void quote_win_arg(const char *arg, char *out, size_t cap, size_t *pos) {
    size_t len = strlen(arg);
    int need_q = (len == 0);
    for (size_t i = 0; i < len; i++) {
        if (arg[i] == ' ' || arg[i] == '\t' || arg[i] == '"') { need_q = 1; break; }
    }
    if (!need_q) {
        if (*pos + len + 1 < cap) { memcpy(out + *pos, arg, len); *pos += len; }
        return;
    }
    if (*pos + 1 < cap) out[(*pos)++] = '"';
    for (size_t i = 0; i < len; i++) {
        if (arg[i] == '"') {
            if (*pos + 2 < cap) { out[(*pos)++] = '\\'; out[(*pos)++] = '"'; }
        } else {
            if (*pos + 1 < cap) out[(*pos)++] = arg[i];
        }
    }
    if (*pos + 1 < cap) out[(*pos)++] = '"';
}

static char *build_win_env(const uint8_t *env_buf, int32_t env_len, int32_t envc) {
    if (!env_buf || env_len <= 0 || envc <= 0) return NULL;
    LPCH base = GetEnvironmentStringsA();
    if (!base) return NULL;
    size_t base_len = 0;
    while (base[base_len] != '\0' || base[base_len + 1] != '\0') {
        base_len++;
    }
    base_len += 2; // double NUL
    size_t extra_len = (size_t)env_len + 4;
    char *merged = (char *)malloc(base_len + extra_len);
    if (!merged) { FreeEnvironmentStringsA(base); return NULL; }
    size_t pos = 0;
    // Copy base entries except keys overridden in env_buf
    const char *cur = base;
    while (*cur) {
        size_t clen = strlen(cur);
        const char *eq = strchr(cur, '=');
        int overridden = 0;
        if (eq) {
            size_t klen = (size_t)(eq - cur);
            const char *ov = (const char *)env_buf;
            int32_t left = env_len;
            while (left > 0 && *ov) {
                size_t olen = strnlen(ov, (size_t)left);
                const char *oeq = strchr(ov, '=');
                if (oeq && (size_t)(oeq - ov) == klen && _strnicmp(ov, cur, klen) == 0) {
                    overridden = 1;
                    break;
                }
                ov += olen + 1;
                left -= (int32_t)(olen + 1);
            }
        }
        if (!overridden) {
            memcpy(merged + pos, cur, clen + 1);
            pos += clen + 1;
        }
        cur += clen + 1;
    }
    FreeEnvironmentStringsA(base);
    // Append overrides
    const char *ov = (const char *)env_buf;
    int32_t left = env_len;
    while (left > 0 && *ov) {
        size_t olen = strnlen(ov, (size_t)left);
        memcpy(merged + pos, ov, olen);
        pos += olen;
        merged[pos++] = '\0';
        ov += olen + 1;
        left -= (int32_t)(olen + 1);
    }
    merged[pos++] = '\0';
    return merged;
}

int32_t tc_proc_spawn(
    const uint8_t *exe_p, int32_t exe_len,
    const uint8_t *argv_p, int32_t argv_len, int32_t argc,
    const uint8_t *env_p, int32_t env_len, int32_t envc
) {
    char exe[1024];
    if (!exe_p || exe_len <= 0 || exe_len >= (int32_t)sizeof(exe)) return -1;
    memcpy(exe, exe_p, (size_t)exe_len);
    exe[exe_len] = '\0';

    char cmdline[8192];
    size_t pos = 0;
    quote_win_arg(exe, cmdline, sizeof(cmdline), &pos);
    if (argv_p && argv_len > 0 && argc > 0) {
        const char *cur = (const char *)argv_p;
        int32_t left = argv_len;
        for (int32_t i = 0; i < argc && left > 0; i++) {
            size_t alen = strnlen(cur, (size_t)left);
            if (pos + 1 < sizeof(cmdline)) cmdline[pos++] = ' ';
            char arg[2048];
            size_t cp = alen < sizeof(arg) - 1 ? alen : sizeof(arg) - 1;
            memcpy(arg, cur, cp);
            arg[cp] = '\0';
            quote_win_arg(arg, cmdline, sizeof(cmdline), &pos);
            cur += alen + 1;
            left -= (int32_t)(alen + 1);
        }
    }
    cmdline[pos] = '\0';

    SECURITY_ATTRIBUTES sa;
    memset(&sa, 0, sizeof(sa));
    sa.nLength = sizeof(sa);
    sa.bInheritHandle = TRUE;

    HANDLE in_r = NULL, in_w = NULL, out_r = NULL, out_w = NULL;
    if (!CreatePipe(&in_r, &in_w, &sa, 0)) return -1;
    if (!CreatePipe(&out_r, &out_w, &sa, 0)) { CloseHandle(in_r); CloseHandle(in_w); return -1; }
    SetHandleInformation(in_w, HANDLE_FLAG_INHERIT, 0);
    SetHandleInformation(out_r, HANDLE_FLAG_INHERIT, 0);

    // Redirect child stderr to NUL so stderr warnings/Vulkan logs never corrupt
    // binary framed stdout protocols (e.g. towncrier-whisper.exe TCWS/TCW2).
    HANDLE err_w = CreateFileA(
        "NUL",
        GENERIC_WRITE,
        FILE_SHARE_READ | FILE_SHARE_WRITE,
        &sa,
        OPEN_EXISTING,
        FILE_ATTRIBUTE_NORMAL,
        NULL
    );
    if (err_w == INVALID_HANDLE_VALUE) {
        err_w = NULL;
    }

    STARTUPINFOA si;
    PROCESS_INFORMATION pi;
    memset(&si, 0, sizeof(si));
    si.cb = sizeof(si);
    si.dwFlags = STARTF_USESTDHANDLES;
    si.hStdInput = in_r;
    si.hStdOutput = out_w;
    si.hStdError = err_w ? err_w : GetStdHandle(STD_ERROR_HANDLE);
    memset(&pi, 0, sizeof(pi));

    char *env_block = build_win_env(env_p, env_len, envc);
    BOOL ok = CreateProcessA(
        NULL, cmdline, NULL, NULL, TRUE,
        CREATE_NO_WINDOW,
        env_block, NULL, &si, &pi
    );
    if (env_block) free(env_block);
    CloseHandle(in_r);
    CloseHandle(out_w);
    if (err_w) CloseHandle(err_w);
    if (!ok) {
        CloseHandle(in_w);
        CloseHandle(out_r);
        return -1;
    }

    mu_lock();
    int32_t h = -1;
    for (int32_t i = 0; i < TC_MAX_PROCS; i++) {
        if (!g_slots[i].used) {
            g_slots[i].used = 1;
            g_slots[i].proc = pi.hProcess;
            g_slots[i].thread = pi.hThread;
            g_slots[i].stdin_w = in_w;
            g_slots[i].stdout_r = out_r;
            h = i;
            break;
        }
    }
    mu_unlock();
    if (h < 0) {
        TerminateProcess(pi.hProcess, 1);
        CloseHandle(pi.hProcess);
        CloseHandle(pi.hThread);
        CloseHandle(in_w);
        CloseHandle(out_r);
    }
    return h;
}

int32_t tc_proc_write(int32_t h, const uint8_t *buf, int32_t len) {
    if (h < 0 || h >= TC_MAX_PROCS || !buf || len < 0) return -1;
    mu_lock();
    HANDLE w = g_slots[h].used ? g_slots[h].stdin_w : NULL;
    mu_unlock();
    if (!w) return -1;
    int32_t total = 0;
    while (total < len) {
        DWORD wrote = 0;
        if (!WriteFile(w, buf + total, (DWORD)(len - total), &wrote, NULL) || wrote == 0) {
            return -1;
        }
        total += (int32_t)wrote;
    }
    return total;
}

int32_t tc_proc_read_exact(int32_t h, uint8_t *dst, int32_t len, int32_t timeout_ms) {
    if (h < 0 || h >= TC_MAX_PROCS || !dst || len < 0) return -1;
    mu_lock();
    HANDLE r = g_slots[h].used ? g_slots[h].stdout_r : NULL;
    mu_unlock();
    if (!r) return -1;
    ULONGLONG start = GetTickCount64();
    int32_t got = 0;
    while (got < len) {
        DWORD avail = 0;
        if (!PeekNamedPipe(r, NULL, 0, NULL, &avail, NULL)) {
            return got > 0 ? got : -1;
        }
        if (avail == 0) {
            if (timeout_ms >= 0 && (int64_t)(GetTickCount64() - start) >= (int64_t)timeout_ms) {
                return got;
            }
            Sleep(5);
            continue;
        }
        DWORD want = (DWORD)(len - got);
        if (want > avail) want = avail;
        DWORD nread = 0;
        if (!ReadFile(r, dst + got, want, &nread, NULL) || nread == 0) {
            return got > 0 ? got : -1;
        }
        got += (int32_t)nread;
    }
    return got;
}

int32_t tc_proc_kill(int32_t h) {
    if (h < 0 || h >= TC_MAX_PROCS) return 0;
    mu_lock();
    close_slot_locked(&g_slots[h]);
    mu_unlock();
    return 1;
}

int32_t tc_proc_is_alive(int32_t h) {
    if (h < 0 || h >= TC_MAX_PROCS) return 0;
    mu_lock();
    HANDLE p = g_slots[h].used ? g_slots[h].proc : NULL;
    mu_unlock();
    if (!p) return 0;
    return WaitForSingleObject(p, 0) == WAIT_TIMEOUT ? 1 : 0;
}

int32_t tc_proc_exe_dir(uint8_t *dst, int32_t cap) {
    if (!dst || cap <= 0) return 0;
    char path[1024];
    DWORD n = GetModuleFileNameA(NULL, path, (DWORD)sizeof(path));
    if (n == 0 || n >= sizeof(path)) return 0;
    char *slash = strrchr(path, '\\');
    if (slash) *slash = '\0';
    int32_t len = (int32_t)strlen(path);
    if (len > cap) len = cap;
    memcpy(dst, path, (size_t)len);
    return len;
}

int32_t tc_proc_file_exists(const uint8_t *path_p, int32_t len) {
    char p[1024];
    if (!path_p || len <= 0 || len >= (int32_t)sizeof(p)) return 0;
    memcpy(p, path_p, (size_t)len);
    p[len] = '\0';
    DWORD attr = GetFileAttributesA(p);
    return (attr != INVALID_FILE_ATTRIBUTES && !(attr & FILE_ATTRIBUTE_DIRECTORY)) ? 1 : 0;
}

#else

#include <errno.h>
#include <poll.h>
#include <pthread.h>
#include <signal.h>
#include <sys/stat.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>

typedef struct {
    int used;
    pid_t pid;
    int stdin_w;
    int stdout_r;
} tc_proc_slot_t;

static pthread_mutex_t g_mu = PTHREAD_MUTEX_INITIALIZER;
static tc_proc_slot_t g_slots[TC_MAX_PROCS];

static void mu_lock(void) { pthread_mutex_lock(&g_mu); }
static void mu_unlock(void) { pthread_mutex_unlock(&g_mu); }

static int64_t now_ms_mono(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (int64_t)ts.tv_sec * 1000LL + (int64_t)(ts.tv_nsec / 1000000LL);
}

static void close_slot_locked(tc_proc_slot_t *s) {
    if (!s->used) return;
    if (s->stdin_w >= 0) { close(s->stdin_w); s->stdin_w = -1; }
    if (s->stdout_r >= 0) { close(s->stdout_r); s->stdout_r = -1; }
    if (s->pid > 0) {
        kill(s->pid, SIGKILL);
        int st = 0;
        waitpid(s->pid, &st, 0);
        s->pid = -1;
    }
    s->used = 0;
}

int32_t tc_proc_spawn(
    const uint8_t *exe_p, int32_t exe_len,
    const uint8_t *argv_p, int32_t argv_len, int32_t argc,
    const uint8_t *env_p, int32_t env_len, int32_t envc
) {
    char exe[1024];
    if (!exe_p || exe_len <= 0 || exe_len >= (int32_t)sizeof(exe)) return -1;
    memcpy(exe, exe_p, (size_t)exe_len);
    exe[exe_len] = '\0';

    char *argv_ptrs[66];
    char argv_copy[8192];
    int n_args = 0;
    argv_ptrs[n_args++] = exe;
    if (argv_p && argv_len > 0 && argc > 0) {
        int32_t cp = argv_len < (int32_t)sizeof(argv_copy) - 1 ? argv_len : (int32_t)sizeof(argv_copy) - 1;
        memcpy(argv_copy, argv_p, (size_t)cp);
        argv_copy[cp] = '\0';
        char *cur = argv_copy;
        int32_t left = cp;
        for (int32_t i = 0; i < argc && n_args < 65 && left > 0; i++) {
            argv_ptrs[n_args++] = cur;
            size_t alen = strnlen(cur, (size_t)left);
            cur += alen + 1;
            left -= (int32_t)(alen + 1);
        }
    }
    argv_ptrs[n_args] = NULL;

    char env_copy[4096];
    int32_t env_cp = 0;
    if (env_p && env_len > 0 && envc > 0) {
        env_cp = env_len < (int32_t)sizeof(env_copy) - 1 ? env_len : (int32_t)sizeof(env_copy) - 1;
        memcpy(env_copy, env_p, (size_t)env_cp);
        env_copy[env_cp] = '\0';
    }

    int in_pipe[2], out_pipe[2];
    if (pipe(in_pipe) != 0) return -1;
    if (pipe(out_pipe) != 0) { close(in_pipe[0]); close(in_pipe[1]); return -1; }

    pid_t pid = fork();
    if (pid < 0) {
        close(in_pipe[0]); close(in_pipe[1]);
        close(out_pipe[0]); close(out_pipe[1]);
        return -1;
    }
    if (pid == 0) {
        dup2(in_pipe[0], STDIN_FILENO);
        dup2(out_pipe[1], STDOUT_FILENO);
        close(in_pipe[0]); close(in_pipe[1]);
        close(out_pipe[0]); close(out_pipe[1]);
        if (env_cp > 0) {
            char *cur = env_copy;
            int32_t left = env_cp;
            for (int32_t i = 0; i < envc && left > 0; i++) {
                size_t elen = strnlen(cur, (size_t)left);
                char *eq = strchr(cur, '=');
                if (eq) {
                    *eq = '\0';
                    setenv(cur, eq + 1, 1);
                    *eq = '=';
                }
                cur += elen + 1;
                left -= (int32_t)(elen + 1);
            }
        }
        execvp(exe, argv_ptrs);
        _exit(127);
    }
    close(in_pipe[0]);
    close(out_pipe[1]);

    mu_lock();
    int32_t h = -1;
    for (int32_t i = 0; i < TC_MAX_PROCS; i++) {
        if (!g_slots[i].used) {
            g_slots[i].used = 1;
            g_slots[i].pid = pid;
            g_slots[i].stdin_w = in_pipe[1];
            g_slots[i].stdout_r = out_pipe[0];
            h = i;
            break;
        }
    }
    mu_unlock();
    if (h < 0) {
        close(in_pipe[1]);
        close(out_pipe[0]);
        kill(pid, SIGKILL);
        int st = 0;
        waitpid(pid, &st, 0);
    }
    return h;
}

int32_t tc_proc_write(int32_t h, const uint8_t *buf, int32_t len) {
    if (h < 0 || h >= TC_MAX_PROCS || !buf || len < 0) return -1;
    mu_lock();
    int fd = g_slots[h].used ? g_slots[h].stdin_w : -1;
    mu_unlock();
    if (fd < 0) return -1;
    int32_t total = 0;
    while (total < len) {
        ssize_t w = write(fd, buf + total, (size_t)(len - total));
        if (w < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        if (w == 0) return -1;
        total += (int32_t)w;
    }
    return total;
}

int32_t tc_proc_read_exact(int32_t h, uint8_t *dst, int32_t len, int32_t timeout_ms) {
    if (h < 0 || h >= TC_MAX_PROCS || !dst || len < 0) return -1;
    mu_lock();
    int fd = g_slots[h].used ? g_slots[h].stdout_r : -1;
    mu_unlock();
    if (fd < 0) return -1;
    int64_t deadline = timeout_ms >= 0 ? now_ms_mono() + (int64_t)timeout_ms : -1;
    int32_t got = 0;
    while (got < len) {
        int wait_ms = -1;
        if (deadline >= 0) {
            int64_t rem = deadline - now_ms_mono();
            if (rem <= 0) return got;
            wait_ms = rem > 500 ? 500 : (int)rem;
        }
        struct pollfd pfd;
        pfd.fd = fd;
        pfd.events = POLLIN;
        pfd.revents = 0;
        int pr = poll(&pfd, 1, wait_ms);
        if (pr < 0) {
            if (errno == EINTR) continue;
            return got > 0 ? got : -1;
        }
        if (pr == 0) continue;
        ssize_t n = read(fd, dst + got, (size_t)(len - got));
        if (n < 0) {
            if (errno == EINTR) continue;
            return got > 0 ? got : -1;
        }
        if (n == 0) return got;
        got += (int32_t)n;
    }
    return got;
}

int32_t tc_proc_kill(int32_t h) {
    if (h < 0 || h >= TC_MAX_PROCS) return 0;
    mu_lock();
    close_slot_locked(&g_slots[h]);
    mu_unlock();
    return 1;
}

int32_t tc_proc_is_alive(int32_t h) {
    if (h < 0 || h >= TC_MAX_PROCS) return 0;
    mu_lock();
    pid_t pid = g_slots[h].used ? g_slots[h].pid : -1;
    mu_unlock();
    if (pid <= 0) return 0;
    int st = 0;
    pid_t r = waitpid(pid, &st, WNOHANG);
    return r == 0 ? 1 : 0;
}

int32_t tc_proc_exe_dir(uint8_t *dst, int32_t cap) {
    if (!dst || cap <= 0) return 0;
    char path[1024];
    ssize_t n = readlink("/proc/self/exe", path, sizeof(path) - 1);
    if (n <= 0) return 0;
    path[n] = '\0';
    char *slash = strrchr(path, '/');
    if (slash) *slash = '\0';
    int32_t len = (int32_t)strlen(path);
    if (len > cap) len = cap;
    memcpy(dst, path, (size_t)len);
    return len;
}

int32_t tc_proc_file_exists(const uint8_t *path_p, int32_t len) {
    char p[1024];
    if (!path_p || len <= 0 || len >= (int32_t)sizeof(p)) return 0;
    memcpy(p, path_p, (size_t)len);
    p[len] = '\0';
    struct stat st;
    return (stat(p, &st) == 0 && S_ISREG(st.st_mode)) ? 1 : 0;
}

#endif

int32_t tc_proc_run_capture(
    const uint8_t *exe_p, int32_t exe_len,
    const uint8_t *argv_p, int32_t argv_len, int32_t argc,
    uint8_t *dst, int32_t cap, int32_t timeout_ms
) {
    int32_t h = tc_proc_spawn(exe_p, exe_len, argv_p, argv_len, argc, NULL, 0, 0);
    if (h < 0) return -1;
    int32_t got = 0;
    if (dst && cap > 0) {
        got = tc_proc_read_exact(h, dst, cap, timeout_ms);
        if (got < 0) got = 0;
    }
    tc_proc_kill(h);
    return got;
}

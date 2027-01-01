// Windows Desktop Shell helper for TownCrier (Blood):
// - Per-config-dir single-instance named mutex + foreground existing window
// - System Tray icon (Shell_NotifyIconW: Show/Hide, Panic Mute / Unmute Panic, Quit)
// - Optional keep_in_tray_on_close WM_CLOSE interception (hide to tray instead of exit)
// - OS-wide Global Hotkeys (RegisterHotKey: Panic Mute, Cycle TTS Mode)
// - Window visibility, maximize, and geometry persistence queries
// Clean deterministic helpers + no-op Win32 stubs on non-Windows targets.

#include <stdint.h>
#include <stdio.h>
#include <string.h>

static uint64_t fnv1a_norm_path(const char *dir) {
    uint64_t h = 14695981039346656037ULL;
    if (!dir) return h;
    // Trim leading whitespace
    while (*dir == ' ' || *dir == '\t' || *dir == '\r' || *dir == '\n') dir++;
    size_t len = strlen(dir);
    // Trim trailing whitespace and path separators
    while (len > 0 && (dir[len - 1] == ' ' || dir[len - 1] == '\t' ||
                       dir[len - 1] == '\r' || dir[len - 1] == '\n' ||
                       dir[len - 1] == '/' || dir[len - 1] == '\\')) {
        len--;
    }
    for (size_t i = 0; i < len; i++) {
        unsigned char c = (unsigned char)dir[i];
        if (c == '/') c = '\\';
        if (c >= 'A' && c <= 'Z') c = (unsigned char)(c - 'A' + 'a');
        h ^= (uint64_t)c;
        h *= 1099511628211ULL;
    }
    return h;
}

int32_t tc_win_single_instance_mutex_name(const char *config_dir, uint8_t *dst, int32_t cap) {
    if (!dst || cap <= 0) return 0;
    char buf[128];
    if (!config_dir || !config_dir[0]) {
        snprintf(buf, sizeof(buf), "Local\\TownCrier-Blood-SingleInstance");
    } else {
        // Check if trimmed dir is empty
        const char *p = config_dir;
        while (*p == ' ' || *p == '\t' || *p == '\r' || *p == '\n') p++;
        if (!*p) {
            snprintf(buf, sizeof(buf), "Local\\TownCrier-Blood-SingleInstance");
        } else {
            uint64_t h = fnv1a_norm_path(config_dir);
            snprintf(buf, sizeof(buf), "Local\\TownCrier-SingleInstance-%016llx", (unsigned long long)h);
        }
    }
    int32_t len = (int32_t)strlen(buf);
    if (len > cap) len = cap;
    memcpy(dst, buf, (size_t)len);
    return len;
}

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <shellapi.h>
#include <commdlg.h>
#include <shlobj.h>

#define TC_TRAY_UID 1001
#define TC_TRAY_MSG (WM_APP + 41)
#define TC_TRAY_UPDATE_MSG (WM_APP + 42)
#define TC_MENU_SHOW 2001
#define TC_MENU_PANIC 2002
#define TC_MENU_QUIT 2003
#define TC_HK_PANIC 1
#define TC_HK_MODE 2

// Event bitmask returned by tc_win_shell_poll_events:
//  1 = panic hotkey
//  2 = mode hotkey
//  4 = show/restore from tray
//  8 = toggle panic from tray menu
// 16 = quit from tray menu
// 32 = main window hidden to tray via WM_CLOSE intercept

static HANDLE g_single_mutex = NULL;
static HANDLE g_shell_thread = NULL;
static HWND g_shell_hwnd = NULL;
static DWORD g_shell_tid = 0;
static volatile LONG g_shell_events = 0;
static volatile LONG g_enable_tray = 0;
static volatile LONG g_panicked = 0;
static volatile LONG g_keep_in_tray_on_close = 0;
static volatile LONG g_allow_real_close = 0;
static volatile LONG g_panic_mods = 0;
static volatile LONG g_panic_vk = 0;
static volatile LONG g_mode_mods = 0;
static volatile LONG g_mode_vk = 0;

static HWND g_subclassed_hwnd = NULL;
static WNDPROC g_orig_main_wndproc = NULL;
static NOTIFYICONDATAW g_tray_nid;
static int g_tray_added = 0;

typedef struct {
    DWORD pid;
    HWND found;
} tc_find_win_ctx_t;

static BOOL CALLBACK enum_proc_main_win(HWND hwnd, LPARAM lp) {
    tc_find_win_ctx_t *ctx = (tc_find_win_ctx_t *)lp;
    if (hwnd == g_shell_hwnd) return TRUE;
    DWORD pid = 0;
    GetWindowThreadProcessId(hwnd, &pid);
    if (pid != ctx->pid) return TRUE;
    if (GetWindow(hwnd, GW_OWNER) != NULL) return TRUE;
    WCHAR title[128];
    if (GetWindowTextW(hwnd, title, 128) > 0) {
        if (wcsstr(title, L"TownCrier") != NULL) {
            ctx->found = hwnd;
            return FALSE;
        }
    }
    return TRUE;
}

static HWND find_tc_window(void) {
    HWND h = FindWindowW(NULL, L"TownCrier (Blood)");
    if (h) return h;
    h = FindWindowW(NULL, L"TownCrier");
    if (h) return h;
    tc_find_win_ctx_t ctx;
    ctx.pid = GetCurrentProcessId();
    ctx.found = NULL;
    EnumWindows(enum_proc_main_win, (LPARAM)&ctx);
    return ctx.found;
}

static LRESULT CALLBACK tc_main_wndproc(HWND hwnd, UINT msg, WPARAM wp, LPARAM lp) {
    if (msg == WM_CLOSE) {
        if (g_keep_in_tray_on_close && !g_allow_real_close && g_enable_tray) {
            ShowWindow(hwnd, SW_HIDE);
            InterlockedOr(&g_shell_events, 32);
            return 0;
        }
    }
    WNDPROC orig = g_orig_main_wndproc;
    if (msg == WM_NCDESTROY) {
        if (g_subclassed_hwnd == hwnd && orig) {
            SetWindowLongPtrW(hwnd, GWLP_WNDPROC, (LONG_PTR)orig);
            g_subclassed_hwnd = NULL;
            g_orig_main_wndproc = NULL;
        }
    }
    if (orig) {
        return CallWindowProcW(orig, hwnd, msg, wp, lp);
    }
    return DefWindowProcW(hwnd, msg, wp, lp);
}

static void maybe_attach_close_subclass(void) {
    if (!g_keep_in_tray_on_close) return;
    if (g_subclassed_hwnd && IsWindow(g_subclassed_hwnd)) return;
    HWND hwnd = find_tc_window();
    if (!hwnd) return;
    WNDPROC prev = (WNDPROC)SetWindowLongPtrW(hwnd, GWLP_WNDPROC, (LONG_PTR)tc_main_wndproc);
    if (prev && prev != tc_main_wndproc) {
        g_orig_main_wndproc = prev;
        g_subclassed_hwnd = hwnd;
    }
}

static void detach_close_subclass(void) {
    if (g_subclassed_hwnd && g_orig_main_wndproc && IsWindow(g_subclassed_hwnd)) {
        SetWindowLongPtrW(g_subclassed_hwnd, GWLP_WNDPROC, (LONG_PTR)g_orig_main_wndproc);
    }
    g_subclassed_hwnd = NULL;
    g_orig_main_wndproc = NULL;
}

static HICON load_app_tray_icon(HINSTANCE hinst) {
    HICON ic = LoadIconW(hinst, MAKEINTRESOURCEW(1));
    if (ic) return ic;
    WCHAR exe[MAX_PATH];
    DWORD n = GetModuleFileNameW(NULL, exe, MAX_PATH);
    if (n > 0 && n < MAX_PATH) {
        HICON extracted = ExtractIconW(hinst, exe, 0);
        if (extracted && extracted != (HICON)1) {
            return extracted;
        }
    }
    return LoadIconW(NULL, MAKEINTRESOURCEW(32512));
}

static LRESULT CALLBACK tc_shell_wndproc(HWND hwnd, UINT msg, WPARAM wp, LPARAM lp) {
    if (msg == TC_TRAY_MSG) {
        if (lp == WM_LBUTTONDBLCLK || lp == WM_LBUTTONUP) {
            InterlockedOr(&g_shell_events, 4);
            return 0;
        }
        if (lp == WM_RBUTTONUP || lp == WM_CONTEXTMENU) {
            HMENU menu = CreatePopupMenu();
            if (menu) {
                AppendMenuW(menu, MF_STRING, TC_MENU_SHOW, L"Show TownCrier");
                AppendMenuW(menu, MF_STRING, TC_MENU_PANIC, g_panicked ? L"Unmute Panic" : L"Panic Mute");
                AppendMenuW(menu, MF_SEPARATOR, 0, NULL);
                AppendMenuW(menu, MF_STRING, TC_MENU_QUIT, L"Quit");
                POINT pt;
                GetCursorPos(&pt);
                SetForegroundWindow(hwnd);
                TrackPopupMenu(menu, TPM_BOTTOMALIGN | TPM_LEFTALIGN, pt.x, pt.y, 0, hwnd, NULL);
                DestroyMenu(menu);
            }
            return 0;
        }
    } else if (msg == TC_TRAY_UPDATE_MSG) {
        if (g_tray_added) {
            lstrcpynW(
                g_tray_nid.szTip,
                g_panicked ? L"TownCrier — Panic Muted" : L"TownCrier",
                (int)(sizeof(g_tray_nid.szTip) / sizeof(WCHAR))
            );
            Shell_NotifyIconW(NIM_MODIFY, &g_tray_nid);
        }
        return 0;
    } else if (msg == WM_COMMAND) {
        UINT cmd = LOWORD(wp);
        if (cmd == TC_MENU_SHOW) {
            InterlockedOr(&g_shell_events, 4);
            return 0;
        }
        if (cmd == TC_MENU_PANIC) {
            InterlockedOr(&g_shell_events, 8);
            return 0;
        }
        if (cmd == TC_MENU_QUIT) {
            InterlockedExchange(&g_allow_real_close, 1);
            InterlockedOr(&g_shell_events, 16);
            return 0;
        }
    } else if (msg == WM_HOTKEY) {
        if (wp == TC_HK_PANIC) {
            InterlockedOr(&g_shell_events, 1);
            return 0;
        }
        if (wp == TC_HK_MODE) {
            InterlockedOr(&g_shell_events, 2);
            return 0;
        }
    } else if (msg == WM_DESTROY) {
        PostQuitMessage(0);
        return 0;
    }
    return DefWindowProcW(hwnd, msg, wp, lp);
}

static DWORD WINAPI tc_shell_thread_main(LPVOID unused) {
    (void)unused;
    HINSTANCE hinst = GetModuleHandleW(NULL);
    WNDCLASSW wc;
    memset(&wc, 0, sizeof(wc));
    wc.lpfnWndProc = tc_shell_wndproc;
    wc.hInstance = hinst;
    wc.lpszClassName = L"TownCrierBloodShellHost";
    RegisterClassW(&wc);

    HWND hwnd = CreateWindowExW(0, wc.lpszClassName, L"TownCrierShell", 0, 0, 0, 0, 0, HWND_MESSAGE, NULL, hinst, NULL);
    g_shell_hwnd = hwnd;
    if (!hwnd) return 0;

    memset(&g_tray_nid, 0, sizeof(g_tray_nid));
    g_tray_nid.cbSize = sizeof(g_tray_nid);
    g_tray_nid.hWnd = hwnd;
    g_tray_nid.uID = TC_TRAY_UID;
    g_tray_nid.uFlags = NIF_MESSAGE | NIF_TIP | NIF_ICON;
    g_tray_nid.uCallbackMessage = TC_TRAY_MSG;
    g_tray_nid.hIcon = load_app_tray_icon(hinst);
    lstrcpynW(
        g_tray_nid.szTip,
        g_panicked ? L"TownCrier — Panic Muted" : L"TownCrier",
        (int)(sizeof(g_tray_nid.szTip) / sizeof(WCHAR))
    );

    g_tray_added = 0;
    if (g_enable_tray) {
        g_tray_added = Shell_NotifyIconW(NIM_ADD, &g_tray_nid) ? 1 : 0;
    }
    if (g_panic_vk > 0) {
        RegisterHotKey(hwnd, TC_HK_PANIC, (UINT)g_panic_mods | MOD_NOREPEAT, (UINT)g_panic_vk);
    }
    if (g_mode_vk > 0) {
        RegisterHotKey(hwnd, TC_HK_MODE, (UINT)g_mode_mods | MOD_NOREPEAT, (UINT)g_mode_vk);
    }

    MSG msg;
    while (GetMessageW(&msg, NULL, 0, 0) > 0) {
        TranslateMessage(&msg);
        DispatchMessageW(&msg);
    }

    UnregisterHotKey(hwnd, TC_HK_PANIC);
    UnregisterHotKey(hwnd, TC_HK_MODE);
    if (g_tray_added) {
        Shell_NotifyIconW(NIM_DELETE, &g_tray_nid);
        g_tray_added = 0;
    }
    g_shell_hwnd = NULL;
    return 0;
}

int32_t tc_win_single_instance_acquire(const char *name) {
    if (g_single_mutex) return 1;
    HANDLE h = CreateMutexA(NULL, TRUE, (name && name[0]) ? name : "Local\\TownCrier-Blood-SingleInstance");
    if (!h) return 1;
    if (GetLastError() == ERROR_ALREADY_EXISTS) {
        CloseHandle(h);
        HWND existing = find_tc_window();
        if (existing) {
            ShowWindow(existing, SW_RESTORE);
            ShowWindow(existing, SW_SHOW);
            SetForegroundWindow(existing);
        }
        return 0;
    }
    g_single_mutex = h;
    return 1;
}

int32_t tc_win_single_instance_acquire_for_dir(const char *config_dir) {
    char name[128];
    int32_t n = tc_win_single_instance_mutex_name(config_dir, (uint8_t *)name, (int32_t)(sizeof(name) - 1));
    name[n] = '\0';
    return tc_win_single_instance_acquire(name);
}

int32_t tc_win_single_instance_release(void) {
    if (g_single_mutex) {
        CloseHandle(g_single_mutex);
        g_single_mutex = NULL;
    }
    return 1;
}

int32_t tc_win_shell_start(int32_t enable_tray, int32_t panic_mods, int32_t panic_vk, int32_t mode_mods, int32_t mode_vk) {
    if (g_shell_thread) return 1;
    InterlockedExchange(&g_shell_events, 0);
    InterlockedExchange(&g_allow_real_close, 0);
    g_enable_tray = enable_tray ? 1 : 0;
    g_panic_mods = panic_mods;
    g_panic_vk = panic_vk;
    g_mode_mods = mode_mods;
    g_mode_vk = mode_vk;
    g_shell_thread = CreateThread(NULL, 0, tc_shell_thread_main, NULL, 0, &g_shell_tid);
    maybe_attach_close_subclass();
    return g_shell_thread ? 1 : 0;
}

int32_t tc_win_shell_set_keep_in_tray(int32_t enabled) {
    InterlockedExchange(&g_keep_in_tray_on_close, enabled ? 1 : 0);
    if (enabled) {
        maybe_attach_close_subclass();
    } else {
        detach_close_subclass();
    }
    return 1;
}

int32_t tc_win_shell_allow_close(int32_t allow) {
    InterlockedExchange(&g_allow_real_close, allow ? 1 : 0);
    return 1;
}

int32_t tc_win_shell_set_panicked(int32_t panicked) {
    InterlockedExchange(&g_panicked, panicked ? 1 : 0);
    if (g_shell_hwnd) {
        PostMessageW(g_shell_hwnd, TC_TRAY_UPDATE_MSG, 0, 0);
    }
    return 1;
}

int32_t tc_win_shell_poll_events(void) {
    if (g_keep_in_tray_on_close && !g_subclassed_hwnd) {
        maybe_attach_close_subclass();
    }
    return (int32_t)InterlockedExchange(&g_shell_events, 0);
}

int32_t tc_win_shell_set_visible(int32_t visible) {
    HWND hwnd = find_tc_window();
    if (!hwnd) return 0;
    if (visible) {
        ShowWindow(hwnd, SW_RESTORE);
        ShowWindow(hwnd, SW_SHOW);
        SetForegroundWindow(hwnd);
    } else {
        ShowWindow(hwnd, SW_HIDE);
    }
    return 1;
}

int32_t tc_win_shell_maximize(void) {
    HWND hwnd = find_tc_window();
    if (!hwnd) return 0;
    ShowWindow(hwnd, SW_MAXIMIZE);
    return 1;
}

int32_t tc_win_shell_get_geometry(int32_t *out_w, int32_t *out_h, int32_t *out_max) {
    HWND hwnd = find_tc_window();
    if (!hwnd) return 0;
    RECT rc;
    if (!GetWindowRect(hwnd, &rc)) return 0;
    if (out_w) *out_w = (int32_t)(rc.right - rc.left);
    if (out_h) *out_h = (int32_t)(rc.bottom - rc.top);
    if (out_max) *out_max = IsZoomed(hwnd) ? 1 : 0;
    return 1;
}

int32_t tc_win_shell_stop(void) {
    InterlockedExchange(&g_allow_real_close, 1);
    detach_close_subclass();
    if (g_shell_hwnd) {
        PostMessageW(g_shell_hwnd, WM_CLOSE, 0, 0);
    }
    if (g_shell_thread) {
        WaitForSingleObject(g_shell_thread, 2000);
        CloseHandle(g_shell_thread);
        g_shell_thread = NULL;
    }
    return 1;
}

int32_t tc_win_clipboard_set(const char *utf8, int32_t len) {
    if (!utf8 || len < 0) return 0;
    int wlen = MultiByteToWideChar(CP_UTF8, 0, utf8, len, NULL, 0);
    if (wlen < 0) return 0;
    SIZE_T bytes = (SIZE_T)(wlen + 1) * sizeof(WCHAR);
    HGLOBAL hmem = GlobalAlloc(GMEM_MOVEABLE, bytes);
    if (!hmem) return 0;
    WCHAR *dst = (WCHAR *)GlobalLock(hmem);
    if (!dst) { GlobalFree(hmem); return 0; }
    if (wlen > 0) {
        MultiByteToWideChar(CP_UTF8, 0, utf8, len, dst, wlen);
    }
    dst[wlen] = L'\0';
    GlobalUnlock(hmem);
    if (!OpenClipboard(NULL)) { GlobalFree(hmem); return 0; }
    EmptyClipboard();
    if (!SetClipboardData(CF_UNICODETEXT, hmem)) {
        CloseClipboard();
        GlobalFree(hmem);
        return 0;
    }
    CloseClipboard();
    return 1;
}

int32_t tc_win_open_url(const char *utf8, int32_t len) {
    if (!utf8 || len <= 0) return 0;
    int is_http = (len > 7 && strncmp(utf8, "http://", 7) == 0);
    int is_https = (len > 8 && strncmp(utf8, "https://", 8) == 0);
    if (!is_http && !is_https) return 0;
    int wlen = MultiByteToWideChar(CP_UTF8, 0, utf8, len, NULL, 0);
    if (wlen <= 0 || wlen > 4096) return 0;
    WCHAR *wurl = (WCHAR *)HeapAlloc(GetProcessHeap(), 0, (SIZE_T)(wlen + 1) * sizeof(WCHAR));
    if (!wurl) return 0;
    MultiByteToWideChar(CP_UTF8, 0, utf8, len, wurl, wlen);
    wurl[wlen] = L'\0';
    HINSTANCE r = ShellExecuteW(NULL, L"open", wurl, NULL, NULL, SW_SHOWNORMAL);
    HeapFree(GetProcessHeap(), 0, wurl);
    return ((intptr_t)r > 32) ? 1 : 0;
}

int32_t tc_win_launch_self(const char *args_utf8, int32_t len) {
    WCHAR exe[MAX_PATH];
    DWORD n = GetModuleFileNameW(NULL, exe, MAX_PATH);
    if (n == 0 || n >= MAX_PATH) return 0;
    int awlen = (args_utf8 && len > 0) ? MultiByteToWideChar(CP_UTF8, 0, args_utf8, len, NULL, 0) : 0;
    if (awlen < 0 || awlen > 2048) return 0;
    SIZE_T cap = (SIZE_T)n + (SIZE_T)awlen + 16;
    WCHAR *cmd = (WCHAR *)HeapAlloc(GetProcessHeap(), 0, cap * sizeof(WCHAR));
    if (!cmd) return 0;
    cmd[0] = L'"';
    memcpy(cmd + 1, exe, (SIZE_T)n * sizeof(WCHAR));
    cmd[1 + n] = L'"';
    DWORD pos = 2 + n;
    if (awlen > 0) {
        cmd[pos++] = L' ';
        MultiByteToWideChar(CP_UTF8, 0, args_utf8, len, cmd + pos, awlen);
        pos += (DWORD)awlen;
    }
    cmd[pos] = L'\0';
    STARTUPINFOW si;
    PROCESS_INFORMATION pi;
    memset(&si, 0, sizeof(si));
    memset(&pi, 0, sizeof(pi));
    si.cb = sizeof(si);
    BOOL ok = CreateProcessW(NULL, cmd, NULL, NULL, FALSE, DETACHED_PROCESS, NULL, NULL, &si, &pi);
    HeapFree(GetProcessHeap(), 0, cmd);
    if (!ok) return 0;
    CloseHandle(pi.hThread);
    CloseHandle(pi.hProcess);
    return 1;
}

static int tc_ascii_icontains(const char *hay, const char *needle) {
    if (!hay || !needle || !needle[0]) return 0;
    size_t nlen = strlen(needle);
    for (size_t i = 0; hay[i]; i++) {
        size_t j = 0;
        while (j < nlen && hay[i + j]) {
            unsigned char a = (unsigned char)hay[i + j];
            unsigned char b = (unsigned char)needle[j];
            if (a >= 'A' && a <= 'Z') a = (unsigned char)(a - 'A' + 'a');
            if (b >= 'A' && b <= 'Z') b = (unsigned char)(b - 'A' + 'a');
            if (a != b) break;
            j++;
        }
        if (j == nlen) return 1;
    }
    return 0;
}

static int tc_ascii_ends_with_ci(const char *s, const char *suffix) {
    if (!s || !suffix) return 0;
    size_t slen = strlen(s);
    size_t suflen = strlen(suffix);
    if (slen < suflen) return 0;
    const char *p = s + (slen - suflen);
    for (size_t i = 0; i < suflen; i++) {
        unsigned char a = (unsigned char)p[i];
        unsigned char b = (unsigned char)suffix[i];
        if (a >= 'A' && a <= 'Z') a = (unsigned char)(a - 'A' + 'a');
        if (b >= 'A' && b <= 'Z') b = (unsigned char)(b - 'A' + 'a');
        if (a != b) return 0;
    }
    return 1;
}

int32_t tc_win_save_file_dialog(const char *default_name, const char *mime_type, uint8_t *out_path, int32_t out_cap) {
    if (!out_path || out_cap <= 1) return -1;
    out_path[0] = 0;

    WCHAR file_buf[4096];
    memset(file_buf, 0, sizeof(file_buf));
    if (default_name && default_name[0]) {
        // Use basename only so GetSaveFileNameW never fails on embedded slashes.
        const char *base = default_name;
        for (const char *p = default_name; *p; p++) {
            if (*p == '/' || *p == '\\') base = p + 1;
        }
        if (base[0]) {
            int wlen = MultiByteToWideChar(CP_UTF8, 0, base, -1, file_buf, (int)(sizeof(file_buf) / sizeof(WCHAR)) - 1);
            if (wlen <= 0) {
                file_buf[0] = L'\0';
            }
            file_buf[(sizeof(file_buf) / sizeof(WCHAR)) - 1] = L'\0';
        }
    }

    const WCHAR *filter = L"All Files (*.*)\0*.*\0";
    const WCHAR *def_ext = NULL;
    if ((mime_type && tc_ascii_icontains(mime_type, "svg")) || tc_ascii_ends_with_ci(default_name, ".svg")) {
        filter = L"SVG Image (*.svg)\0*.svg\0All Files (*.*)\0*.*\0";
        def_ext = L"svg";
    } else if ((mime_type && tc_ascii_icontains(mime_type, "png")) || tc_ascii_ends_with_ci(default_name, ".png")) {
        filter = L"PNG Image (*.png)\0*.png\0All Files (*.*)\0*.*\0";
        def_ext = L"png";
    } else if ((mime_type && (tc_ascii_icontains(mime_type, "jpeg") || tc_ascii_icontains(mime_type, "jpg"))) ||
               tc_ascii_ends_with_ci(default_name, ".jpg") || tc_ascii_ends_with_ci(default_name, ".jpeg")) {
        filter = L"JPEG Image (*.jpg;*.jpeg)\0*.jpg;*.jpeg\0All Files (*.*)\0*.*\0";
        def_ext = L"jpg";
    } else if ((mime_type && tc_ascii_icontains(mime_type, "json")) || tc_ascii_ends_with_ci(default_name, ".json")) {
        filter = L"JSON File (*.json)\0*.json\0All Files (*.*)\0*.*\0";
        def_ext = L"json";
    } else if ((mime_type && tc_ascii_icontains(mime_type, "html")) ||
               tc_ascii_ends_with_ci(default_name, ".html") || tc_ascii_ends_with_ci(default_name, ".htm")) {
        filter = L"HTML Document (*.html;*.htm)\0*.html;*.htm\0All Files (*.*)\0*.*\0";
        def_ext = L"html";
    } else if ((mime_type && tc_ascii_icontains(mime_type, "text/plain")) || tc_ascii_ends_with_ci(default_name, ".txt")) {
        filter = L"Text File (*.txt)\0*.txt\0All Files (*.*)\0*.*\0";
        def_ext = L"txt";
    }

    OPENFILENAMEW ofn;
    memset(&ofn, 0, sizeof(ofn));
    ofn.lStructSize = sizeof(ofn);
    ofn.hwndOwner = find_tc_window();
    ofn.lpstrFilter = filter;
    ofn.nFilterIndex = 1;
    ofn.lpstrFile = file_buf;
    ofn.nMaxFile = (DWORD)(sizeof(file_buf) / sizeof(WCHAR));
    ofn.lpstrDefExt = def_ext;
    ofn.Flags = OFN_OVERWRITEPROMPT | OFN_PATHMUSTEXIST | OFN_NOCHANGEDIR;

    if (!GetSaveFileNameW(&ofn)) {
        DWORD err = CommDlgExtendedError();
        return (err == 0) ? 0 : -1;
    }

    int written = WideCharToMultiByte(CP_UTF8, 0, file_buf, -1, (char *)out_path, out_cap, NULL, NULL);
    if (written <= 0) {
        out_path[0] = 0;
        return -1;
    }
    out_path[out_cap - 1] = 0;
    return 1;
}

int32_t tc_win_open_file_dialog(const char *title, const char *filter_kind, uint8_t *out_path, int32_t out_cap) {
    if (!out_path || out_cap <= 1) return -1;
    out_path[0] = 0;

    WCHAR title_buf[256];
    const WCHAR *wtitle = NULL;
    if (title && title[0]) {
        int tlen = MultiByteToWideChar(CP_UTF8, 0, title, -1, title_buf, (int)(sizeof(title_buf) / sizeof(WCHAR)) - 1);
        if (tlen > 0) {
            title_buf[(sizeof(title_buf) / sizeof(WCHAR)) - 1] = L'\0';
            wtitle = title_buf;
        }
    }

    const WCHAR *filter = L"All Files (*.*)\0*.*\0";
    if (filter_kind && filter_kind[0]) {
        if (strcmp(filter_kind, "audio") == 0) {
            filter = L"Audio Files (*.wav;*.mp3;*.ogg;*.flac)\0*.wav;*.mp3;*.ogg;*.flac\0All Files (*.*)\0*.*\0";
        } else if (strcmp(filter_kind, "backup") == 0) {
            filter = L"Backup & Config (*.zip;*.json)\0*.zip;*.json\0All Files (*.*)\0*.*\0";
        } else if (strcmp(filter_kind, "db") == 0) {
            filter = L"SQLite Database (*.db;*.sqlite;*.sqlite3)\0*.db;*.sqlite;*.sqlite3\0All Files (*.*)\0*.*\0";
        }
    }

    WCHAR file_buf[4096];
    memset(file_buf, 0, sizeof(file_buf));

    OPENFILENAMEW ofn;
    memset(&ofn, 0, sizeof(ofn));
    ofn.lStructSize = sizeof(ofn);
    ofn.hwndOwner = find_tc_window();
    ofn.lpstrFilter = filter;
    ofn.nFilterIndex = 1;
    ofn.lpstrFile = file_buf;
    ofn.nMaxFile = (DWORD)(sizeof(file_buf) / sizeof(WCHAR));
    ofn.lpstrTitle = wtitle;
    ofn.Flags = OFN_FILEMUSTEXIST | OFN_PATHMUSTEXIST | OFN_NOCHANGEDIR;

    if (!GetOpenFileNameW(&ofn)) {
        DWORD err = CommDlgExtendedError();
        return (err == 0) ? 0 : -1;
    }

    int written = WideCharToMultiByte(CP_UTF8, 0, file_buf, -1, (char *)out_path, out_cap, NULL, NULL);
    if (written <= 0) {
        out_path[0] = 0;
        return -1;
    }
    out_path[out_cap - 1] = 0;
    return 1;
}

int32_t tc_win_pick_folder_dialog(const char *title, uint8_t *out_path, int32_t out_cap) {
    if (!out_path || out_cap <= 1) return -1;
    out_path[0] = 0;

    WCHAR title_buf[256];
    const WCHAR *wtitle = NULL;
    if (title && title[0]) {
        int tlen = MultiByteToWideChar(CP_UTF8, 0, title, -1, title_buf, (int)(sizeof(title_buf) / sizeof(WCHAR)) - 1);
        if (tlen > 0) {
            title_buf[(sizeof(title_buf) / sizeof(WCHAR)) - 1] = L'\0';
            wtitle = title_buf;
        }
    }

    HRESULT hr = CoInitializeEx(NULL, COINIT_APARTMENTTHREADED);
    int need_uninit = (hr == S_OK || hr == S_FALSE);
    if (FAILED(hr) && hr != RPC_E_CHANGED_MODE) {
        return -1;
    }

    BROWSEINFOW bi;
    memset(&bi, 0, sizeof(bi));
    bi.hwndOwner = find_tc_window();
    bi.lpszTitle = wtitle;
    bi.ulFlags = BIF_RETURNONLYFSDIRS | BIF_NEWDIALOGSTYLE;

    LPITEMIDLIST pidl = SHBrowseForFolderW(&bi);
    if (!pidl) {
        if (need_uninit) CoUninitialize();
        return 0;
    }

    WCHAR wpath[MAX_PATH];
    memset(wpath, 0, sizeof(wpath));
    BOOL ok = SHGetPathFromIDListW(pidl, wpath);
    CoTaskMemFree(pidl);
    if (need_uninit) CoUninitialize();

    if (!ok) {
        out_path[0] = 0;
        return -1;
    }

    int written = WideCharToMultiByte(CP_UTF8, 0, wpath, -1, (char *)out_path, out_cap, NULL, NULL);
    if (written <= 0) {
        out_path[0] = 0;
        return -1;
    }
    out_path[out_cap - 1] = 0;
    return 1;
}

#else
static int32_t g_stub_keep_in_tray = 0;
static int32_t g_stub_allow_close = 0;
static int32_t g_stub_panicked = 0;

int32_t tc_win_single_instance_acquire(const char *name) { (void)name; return 1; }
int32_t tc_win_single_instance_acquire_for_dir(const char *config_dir) { (void)config_dir; return 1; }
int32_t tc_win_single_instance_release(void) { return 1; }
int32_t tc_win_shell_start(int32_t enable_tray, int32_t panic_mods, int32_t panic_vk, int32_t mode_mods, int32_t mode_vk) {
    (void)enable_tray; (void)panic_mods; (void)panic_vk; (void)mode_mods; (void)mode_vk;
    return 0;
}
int32_t tc_win_shell_set_keep_in_tray(int32_t enabled) { g_stub_keep_in_tray = enabled ? 1 : 0; return 1; }
int32_t tc_win_shell_allow_close(int32_t allow) { g_stub_allow_close = allow ? 1 : 0; return 1; }
int32_t tc_win_shell_set_panicked(int32_t panicked) { g_stub_panicked = panicked ? 1 : 0; return 1; }
int32_t tc_win_shell_poll_events(void) { (void)g_stub_keep_in_tray; (void)g_stub_allow_close; (void)g_stub_panicked; return 0; }
int32_t tc_win_shell_set_visible(int32_t visible) { (void)visible; return 0; }
int32_t tc_win_shell_maximize(void) { return 0; }
int32_t tc_win_shell_get_geometry(int32_t *out_w, int32_t *out_h, int32_t *out_max) {
    if (out_w) *out_w = 0;
    if (out_h) *out_h = 0;
    if (out_max) *out_max = 0;
    return 0;
}
int32_t tc_win_shell_stop(void) { return 1; }
int32_t tc_win_clipboard_set(const char *utf8, int32_t len) { (void)utf8; (void)len; return 0; }
int32_t tc_win_open_url(const char *utf8, int32_t len) { (void)utf8; (void)len; return 0; }
int32_t tc_win_launch_self(const char *args_utf8, int32_t len) { (void)args_utf8; (void)len; return 0; }
int32_t tc_win_save_file_dialog(const char *default_name, const char *mime_type, uint8_t *out_path, int32_t out_cap) {
    (void)default_name; (void)mime_type; (void)out_path; (void)out_cap;
    return -2;
}
int32_t tc_win_open_file_dialog(const char *title, const char *filter_kind, uint8_t *out_path, int32_t out_cap) {
    (void)title; (void)filter_kind; (void)out_path; (void)out_cap;
    return -2;
}
int32_t tc_win_pick_folder_dialog(const char *title, uint8_t *out_path, int32_t out_cap) {
    (void)title; (void)out_path; (void)out_cap;
    return -2;
}
#endif

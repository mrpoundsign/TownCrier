// Windows Desktop Shell helper for TownCrier (Blood):
// - Single-instance named mutex + foreground existing window
// - System Tray icon (Shell_NotifyIconW: Show/Hide, Panic Mute, Quit)
// - OS-wide Global Hotkeys (RegisterHotKey: Panic Mute, Cycle TTS Mode)
// - Window visibility, maximize, and geometry persistence queries
// Clean no-op stubs on non-Windows targets.

#include <stdint.h>

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <shellapi.h>

#define TC_TRAY_UID 1001
#define TC_TRAY_MSG (WM_APP + 41)
#define TC_MENU_SHOW 2001
#define TC_MENU_PANIC 2002
#define TC_MENU_QUIT 2003
#define TC_HK_PANIC 1
#define TC_HK_MODE 2

static HANDLE g_single_mutex = NULL;
static HANDLE g_shell_thread = NULL;
static HWND g_shell_hwnd = NULL;
static DWORD g_shell_tid = 0;
static volatile LONG g_shell_events = 0;
static volatile LONG g_enable_tray = 0;
static volatile LONG g_panic_mods = 0;
static volatile LONG g_panic_vk = 0;
static volatile LONG g_mode_mods = 0;
static volatile LONG g_mode_vk = 0;

static HWND find_tc_window(void) {
    return FindWindowW(NULL, L"TownCrier (Blood)");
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
                AppendMenuW(menu, MF_STRING, TC_MENU_PANIC, L"Toggle Panic Mute");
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

    NOTIFYICONDATAW nid;
    memset(&nid, 0, sizeof(nid));
    nid.cbSize = sizeof(nid);
    nid.hWnd = hwnd;
    nid.uID = TC_TRAY_UID;
    nid.uFlags = NIF_MESSAGE | NIF_TIP | NIF_ICON;
    nid.uCallbackMessage = TC_TRAY_MSG;
    nid.hIcon = LoadIconW(NULL, MAKEINTRESOURCEW(32512));
    lstrcpynW(nid.szTip, L"TownCrier (Blood)", (int)(sizeof(nid.szTip) / sizeof(WCHAR)));

    int tray_added = 0;
    if (g_enable_tray) {
        tray_added = Shell_NotifyIconW(NIM_ADD, &nid) ? 1 : 0;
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
    if (tray_added) {
        Shell_NotifyIconW(NIM_DELETE, &nid);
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
    g_enable_tray = enable_tray ? 1 : 0;
    g_panic_mods = panic_mods;
    g_panic_vk = panic_vk;
    g_mode_mods = mode_mods;
    g_mode_vk = mode_vk;
    g_shell_thread = CreateThread(NULL, 0, tc_shell_thread_main, NULL, 0, &g_shell_tid);
    return g_shell_thread ? 1 : 0;
}

int32_t tc_win_shell_poll_events(void) {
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

#else
int32_t tc_win_single_instance_acquire(const char *name) { (void)name; return 1; }
int32_t tc_win_single_instance_release(void) { return 1; }
int32_t tc_win_shell_start(int32_t enable_tray, int32_t panic_mods, int32_t panic_vk, int32_t mode_mods, int32_t mode_vk) {
    (void)enable_tray; (void)panic_mods; (void)panic_vk; (void)mode_mods; (void)mode_vk;
    return 0;
}
int32_t tc_win_shell_poll_events(void) { return 0; }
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
#endif

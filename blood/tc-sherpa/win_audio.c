// Native Windows audio output + microphone capture via winmm (zero external DLLs).
// On Linux/macOS, all entry points compile to 1-line stubs returning 0 so PulseAudio is used.

#include <stdint.h>

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <mmsystem.h>
#include <ctype.h>
#include <stdlib.h>
#include <string.h>

#ifndef WAVE_FORMAT_IEEE_FLOAT
#define WAVE_FORMAT_IEEE_FLOAT 3
#endif

#define WIN_RING_SLOTS 6
#define WIN_MIC_SLOTS 8
#define WIN_MIC_CHUNK_SAMPLES 256
#define WIN_MIC_RING_CAP 32768
#define WIN_MIC_WAIT_MS 20

static SRWLOCK g_out_mu = SRWLOCK_INIT;
static HWAVEOUT g_hwo = NULL;
static WAVEHDR g_out_hdrs[WIN_RING_SLOTS];
static float *g_out_bufs[WIN_RING_SLOTS];
static int32_t g_out_caps[WIN_RING_SLOTS];
static int g_out_next = 0;
static volatile LONG g_out_abort = 0;

static SRWLOCK g_mic_mu = SRWLOCK_INIT;
static HWAVEIN g_hwi = NULL;
static HANDLE g_mic_evt = NULL;
static WAVEHDR g_mic_hdrs[WIN_MIC_SLOTS];
static int16_t *g_mic_bufs[WIN_MIC_SLOTS];
static float g_mic_ring[WIN_MIC_RING_CAP];
static int g_mic_next = 0;
static int32_t g_mic_rpos = 0;
static int32_t g_mic_wpos = 0;
static int32_t g_mic_count = 0;
static int32_t g_mic_err = 0;
static volatile LONG g_mic_closing = 0;

static int str_contains_ci(const char *hay, const char *needle) {
    if (!hay || !needle || !needle[0]) return 1;
    size_t nlen = strlen(needle);
    for (const char *p = hay; *p; p++) {
        size_t i = 0;
        while (i < nlen && p[i] && tolower((unsigned char)p[i]) == tolower((unsigned char)needle[i])) {
            i++;
        }
        if (i == nlen) return 1;
    }
    return 0;
}

int32_t tc_winaudio_available(void) {
    return 1;
}

int32_t tc_winaudio_sink_count(void) {
    return (int32_t)waveOutGetNumDevs();
}

int32_t tc_winaudio_sink_name(int32_t idx, uint8_t *dst, int32_t cap) {
    if (!dst || cap <= 0 || idx < 0) return 0;
    WAVEOUTCAPSA caps;
    memset(&caps, 0, sizeof(caps));
    if (waveOutGetDevCapsA((UINT_PTR)idx, &caps, sizeof(caps)) != MMSYSERR_NOERROR) {
        return 0;
    }
    int32_t len = (int32_t)strlen(caps.szPname);
    if (len > cap) len = cap;
    memcpy(dst, caps.szPname, (size_t)len);
    return len;
}

int32_t tc_winaudio_source_count(void) {
    return (int32_t)waveInGetNumDevs();
}

int32_t tc_winaudio_source_name(int32_t idx, uint8_t *dst, int32_t cap) {
    if (!dst || cap <= 0 || idx < 0) return 0;
    WAVEINCAPSA caps;
    memset(&caps, 0, sizeof(caps));
    if (waveInGetDevCapsA((UINT_PTR)idx, &caps, sizeof(caps)) != MMSYSERR_NOERROR) {
        return 0;
    }
    int32_t len = (int32_t)strlen(caps.szPname);
    if (len > cap) len = cap;
    memcpy(dst, caps.szPname, (size_t)len);
    return len;
}

static void close_out_locked(void) {
    if (!g_hwo) return;
    waveOutReset(g_hwo);
    for (int i = 0; i < WIN_RING_SLOTS; i++) {
        if (g_out_hdrs[i].dwFlags & WHDR_PREPARED) {
            waveOutUnprepareHeader(g_hwo, &g_out_hdrs[i], sizeof(WAVEHDR));
        }
        if (g_out_bufs[i]) {
            free(g_out_bufs[i]);
            g_out_bufs[i] = NULL;
        }
        g_out_caps[i] = 0;
        memset(&g_out_hdrs[i], 0, sizeof(WAVEHDR));
    }
    waveOutClose(g_hwo);
    g_hwo = NULL;
    g_out_next = 0;
}

int32_t tc_winaudio_open(const char *sink_name, int32_t sample_rate) {
    if (sample_rate <= 0) sample_rate = 24000;
    UINT dev_id = WAVE_MAPPER;
    if (sink_name && sink_name[0]) {
        UINT n = waveOutGetNumDevs();
        for (UINT i = 0; i < n; i++) {
            WAVEOUTCAPSA caps;
            memset(&caps, 0, sizeof(caps));
            if (waveOutGetDevCapsA(i, &caps, sizeof(caps)) == MMSYSERR_NOERROR) {
                if (str_contains_ci(caps.szPname, sink_name)) {
                    dev_id = i;
                    break;
                }
            }
        }
    }

    WAVEFORMATEX wfx;
    memset(&wfx, 0, sizeof(wfx));
    wfx.wFormatTag = WAVE_FORMAT_IEEE_FLOAT;
    wfx.nChannels = 2;
    wfx.nSamplesPerSec = (DWORD)sample_rate;
    wfx.wBitsPerSample = 32;
    wfx.nBlockAlign = (WORD)(wfx.nChannels * (wfx.wBitsPerSample / 8));
    wfx.nAvgBytesPerSec = wfx.nSamplesPerSec * wfx.nBlockAlign;

    AcquireSRWLockExclusive(&g_out_mu);
    close_out_locked();
    InterlockedExchange(&g_out_abort, 0);
    MMRESULT rc = waveOutOpen(&g_hwo, dev_id, &wfx, 0, 0, CALLBACK_NULL);
    if (rc != MMSYSERR_NOERROR) {
        g_hwo = NULL;
        ReleaseSRWLockExclusive(&g_out_mu);
        return 0;
    }
    for (int i = 0; i < WIN_RING_SLOTS; i++) {
        memset(&g_out_hdrs[i], 0, sizeof(WAVEHDR));
        g_out_bufs[i] = (float *)malloc(1024 * sizeof(float));
        g_out_caps[i] = g_out_bufs[i] ? 1024 : 0;
    }
    g_out_next = 0;
    ReleaseSRWLockExclusive(&g_out_mu);
    return 1;
}

int32_t tc_winaudio_clear_abort(void) {
    InterlockedExchange(&g_out_abort, 0);
    return 1;
}

int32_t tc_winaudio_write_f32(const float *stereo, int32_t num_floats) {
    if (!stereo || num_floats <= 0) return 0;
    if (InterlockedCompareExchange(&g_out_abort, 0, 0) != 0) return 0;

    for (;;) {
        if (InterlockedCompareExchange(&g_out_abort, 0, 0) != 0) return 0;
        AcquireSRWLockExclusive(&g_out_mu);
        if (!g_hwo) {
            ReleaseSRWLockExclusive(&g_out_mu);
            return 0;
        }
        int slot = g_out_next;
        if (!(g_out_hdrs[slot].dwFlags & WHDR_INQUEUE)) {
            if (g_out_hdrs[slot].dwFlags & WHDR_PREPARED) {
                waveOutUnprepareHeader(g_hwo, &g_out_hdrs[slot], sizeof(WAVEHDR));
            }
            if (g_out_caps[slot] < num_floats) {
                float *nb = (float *)realloc(g_out_bufs[slot], (size_t)num_floats * sizeof(float));
                if (!nb) {
                    ReleaseSRWLockExclusive(&g_out_mu);
                    return 0;
                }
                g_out_bufs[slot] = nb;
                g_out_caps[slot] = num_floats;
            }
            memcpy(g_out_bufs[slot], stereo, (size_t)num_floats * sizeof(float));
            memset(&g_out_hdrs[slot], 0, sizeof(WAVEHDR));
            g_out_hdrs[slot].lpData = (LPSTR)g_out_bufs[slot];
            g_out_hdrs[slot].dwBufferLength = (DWORD)((size_t)num_floats * sizeof(float));
            MMRESULT p_rc = waveOutPrepareHeader(g_hwo, &g_out_hdrs[slot], sizeof(WAVEHDR));
            if (p_rc != MMSYSERR_NOERROR) {
                ReleaseSRWLockExclusive(&g_out_mu);
                return 0;
            }
            MMRESULT w_rc = waveOutWrite(g_hwo, &g_out_hdrs[slot], sizeof(WAVEHDR));
            if (w_rc != MMSYSERR_NOERROR) {
                waveOutUnprepareHeader(g_hwo, &g_out_hdrs[slot], sizeof(WAVEHDR));
                ReleaseSRWLockExclusive(&g_out_mu);
                return 0;
            }
            g_out_next = (slot + 1) % WIN_RING_SLOTS;
            ReleaseSRWLockExclusive(&g_out_mu);
            return 1;
        }
        ReleaseSRWLockExclusive(&g_out_mu);
        Sleep(2);
    }
}

int32_t tc_winaudio_flush(void) {
    InterlockedExchange(&g_out_abort, 1);
    AcquireSRWLockExclusive(&g_out_mu);
    if (g_hwo) {
        waveOutReset(g_hwo);
    }
    ReleaseSRWLockExclusive(&g_out_mu);
    return 1;
}

int32_t tc_winaudio_drain(void) {
    for (;;) {
        if (InterlockedCompareExchange(&g_out_abort, 0, 0) != 0) return 0;
        AcquireSRWLockExclusive(&g_out_mu);
        if (!g_hwo) {
            ReleaseSRWLockExclusive(&g_out_mu);
            return 0;
        }
        int busy = 0;
        for (int i = 0; i < WIN_RING_SLOTS; i++) {
            if (g_out_hdrs[i].dwFlags & WHDR_INQUEUE) {
                busy = 1;
                break;
            }
        }
        ReleaseSRWLockExclusive(&g_out_mu);
        if (!busy) return 1;
        Sleep(5);
    }
}

int32_t tc_winaudio_close(void) {
    InterlockedExchange(&g_out_abort, 1);
    AcquireSRWLockExclusive(&g_out_mu);
    close_out_locked();
    ReleaseSRWLockExclusive(&g_out_mu);
    return 1;
}

// Drains completed WinMM capture headers in FIFO order and re-queues them outside any OS callback.
// Caller must hold g_mic_mu.
static void drain_mic_headers_locked(void) {
    if (!g_hwi) return;
    for (int step = 0; step < WIN_MIC_SLOTS; step++) {
        int idx = g_mic_next;
        WAVEHDR *hdr = &g_mic_hdrs[idx];
        if (!(hdr->dwFlags & WHDR_DONE)) {
            break;
        }
        if (hdr->lpData && hdr->dwBytesRecorded > 0) {
            int32_t n = (int32_t)(hdr->dwBytesRecorded / sizeof(int16_t));
            const int16_t *pcm = (const int16_t *)hdr->lpData;
            for (int32_t i = 0; i < n; i++) {
                float f = (float)pcm[i] / 32768.0f;
                g_mic_ring[g_mic_wpos] = f;
                g_mic_wpos = (g_mic_wpos + 1) % WIN_MIC_RING_CAP;
                if (g_mic_count < WIN_MIC_RING_CAP) {
                    g_mic_count++;
                } else {
                    g_mic_rpos = (g_mic_rpos + 1) % WIN_MIC_RING_CAP;
                }
            }
        }
        hdr->dwBytesRecorded = 0;
        hdr->dwFlags &= ~(DWORD)WHDR_DONE;
        if (InterlockedCompareExchange(&g_mic_closing, 0, 0) == 0) {
            MMRESULT rc = waveInAddBuffer(g_hwi, hdr, sizeof(WAVEHDR));
            if (rc != MMSYSERR_NOERROR) {
                g_mic_err = 1;
                break;
            }
        }
        g_mic_next = (idx + 1) % WIN_MIC_SLOTS;
    }
}

static void close_mic_locked(void) {
    if (g_mic_evt) {
        // Wake any blocked reader before resetting the device.
        SetEvent(g_mic_evt);
    }
    if (g_hwi) {
        waveInReset(g_hwi);
        for (int i = 0; i < WIN_MIC_SLOTS; i++) {
            if (g_mic_hdrs[i].dwFlags & WHDR_PREPARED) {
                waveInUnprepareHeader(g_hwi, &g_mic_hdrs[i], sizeof(WAVEHDR));
            }
            if (g_mic_bufs[i]) {
                free(g_mic_bufs[i]);
                g_mic_bufs[i] = NULL;
            }
            memset(&g_mic_hdrs[i], 0, sizeof(WAVEHDR));
        }
        waveInClose(g_hwi);
        g_hwi = NULL;
    } else {
        for (int i = 0; i < WIN_MIC_SLOTS; i++) {
            if (g_mic_bufs[i]) {
                free(g_mic_bufs[i]);
                g_mic_bufs[i] = NULL;
            }
            memset(&g_mic_hdrs[i], 0, sizeof(WAVEHDR));
        }
    }
    if (g_mic_evt) {
        CloseHandle(g_mic_evt);
        g_mic_evt = NULL;
    }
    g_mic_next = 0;
    g_mic_rpos = 0;
    g_mic_wpos = 0;
    g_mic_count = 0;
    g_mic_err = 0;
}

int32_t tc_winaudio_mic_open(const char *source_name, int32_t sample_rate) {
    if (sample_rate <= 0) sample_rate = 16000;
    UINT dev_id = WAVE_MAPPER;
    if (source_name && source_name[0]) {
        UINT n = waveInGetNumDevs();
        for (UINT i = 0; i < n; i++) {
            WAVEINCAPSA caps;
            memset(&caps, 0, sizeof(caps));
            if (waveInGetDevCapsA(i, &caps, sizeof(caps)) == MMSYSERR_NOERROR) {
                if (str_contains_ci(caps.szPname, source_name)) {
                    dev_id = i;
                    break;
                }
            }
        }
    }

    WAVEFORMATEX wfx;
    memset(&wfx, 0, sizeof(wfx));
    wfx.wFormatTag = WAVE_FORMAT_PCM;
    wfx.nChannels = 1;
    wfx.nSamplesPerSec = (DWORD)sample_rate;
    wfx.wBitsPerSample = 16;
    wfx.nBlockAlign = 2;
    wfx.nAvgBytesPerSec = wfx.nSamplesPerSec * 2;

    InterlockedExchange(&g_mic_closing, 1);
    AcquireSRWLockExclusive(&g_mic_mu);
    close_mic_locked();
    InterlockedExchange(&g_mic_closing, 0);

    g_mic_evt = CreateEventA(NULL, FALSE, FALSE, NULL);
    if (!g_mic_evt) {
        ReleaseSRWLockExclusive(&g_mic_mu);
        return 0;
    }
    MMRESULT rc = waveInOpen(&g_hwi, dev_id, &wfx, (DWORD_PTR)g_mic_evt, 0, CALLBACK_EVENT);
    if (rc != MMSYSERR_NOERROR) {
        g_hwi = NULL;
        close_mic_locked();
        ReleaseSRWLockExclusive(&g_mic_mu);
        return 0;
    }
    for (int i = 0; i < WIN_MIC_SLOTS; i++) {
        g_mic_bufs[i] = (int16_t *)calloc(WIN_MIC_CHUNK_SAMPLES, sizeof(int16_t));
        memset(&g_mic_hdrs[i], 0, sizeof(WAVEHDR));
        if (!g_mic_bufs[i]) {
            close_mic_locked();
            ReleaseSRWLockExclusive(&g_mic_mu);
            return 0;
        }
        g_mic_hdrs[i].lpData = (LPSTR)g_mic_bufs[i];
        g_mic_hdrs[i].dwBufferLength = (DWORD)(WIN_MIC_CHUNK_SAMPLES * sizeof(int16_t));
        if (waveInPrepareHeader(g_hwi, &g_mic_hdrs[i], sizeof(WAVEHDR)) != MMSYSERR_NOERROR ||
            waveInAddBuffer(g_hwi, &g_mic_hdrs[i], sizeof(WAVEHDR)) != MMSYSERR_NOERROR) {
            close_mic_locked();
            ReleaseSRWLockExclusive(&g_mic_mu);
            return 0;
        }
    }
    g_mic_next = 0;
    g_mic_rpos = 0;
    g_mic_wpos = 0;
    g_mic_count = 0;
    g_mic_err = 0;
    ResetEvent(g_mic_evt);
    if (waveInStart(g_hwi) != MMSYSERR_NOERROR) {
        close_mic_locked();
        ReleaseSRWLockExclusive(&g_mic_mu);
        return 0;
    }
    ReleaseSRWLockExclusive(&g_mic_mu);
    return 1;
}

int32_t tc_winaudio_mic_read_f32(float *dst, int32_t cap) {
    if (!dst || cap <= 0) return 0;
    AcquireSRWLockExclusive(&g_mic_mu);
    if (!g_hwi || InterlockedCompareExchange(&g_mic_closing, 0, 0) != 0) {
        ReleaseSRWLockExclusive(&g_mic_mu);
        return -1;
    }
    drain_mic_headers_locked();
    if (g_mic_count == 0 && !g_mic_err && g_mic_evt != NULL) {
        HANDLE wait_evt = NULL;
        if (DuplicateHandle(GetCurrentProcess(), g_mic_evt, GetCurrentProcess(), &wait_evt, SYNCHRONIZE, FALSE, 0)) {
            ReleaseSRWLockExclusive(&g_mic_mu);
            WaitForSingleObject(wait_evt, WIN_MIC_WAIT_MS);
            CloseHandle(wait_evt);
            AcquireSRWLockExclusive(&g_mic_mu);
            if (!g_hwi || InterlockedCompareExchange(&g_mic_closing, 0, 0) != 0) {
                ReleaseSRWLockExclusive(&g_mic_mu);
                return -1;
            }
            drain_mic_headers_locked();
        }
    }
    int32_t n = g_mic_count < cap ? g_mic_count : cap;
    for (int32_t i = 0; i < n; i++) {
        dst[i] = g_mic_ring[g_mic_rpos];
        g_mic_rpos = (g_mic_rpos + 1) % WIN_MIC_RING_CAP;
    }
    g_mic_count -= n;
    int32_t failed = (n == 0 && g_mic_err) ? 1 : 0;
    ReleaseSRWLockExclusive(&g_mic_mu);
    return failed ? -1 : n;
}

int32_t tc_winaudio_mic_close(void) {
    InterlockedExchange(&g_mic_closing, 1);
    AcquireSRWLockExclusive(&g_mic_mu);
    close_mic_locked();
    ReleaseSRWLockExclusive(&g_mic_mu);
    return 1;
}

int64_t tc_win_idle_ms(void) {
    LASTINPUTINFO lii;
    lii.cbSize = sizeof(LASTINPUTINFO);
    if (!GetLastInputInfo(&lii)) {
        return 0;
    }
    DWORD diff = GetTickCount() - lii.dwTime;
    return (int64_t)diff;
}

#else
// Non-Windows stubs (Linux/WSLg uses pure-Blood PulseAudio driver).
int32_t tc_winaudio_available(void) { return 0; }
int32_t tc_winaudio_sink_count(void) { return 0; }
int32_t tc_winaudio_sink_name(int32_t idx, uint8_t *dst, int32_t cap) { (void)idx; (void)dst; (void)cap; return 0; }
int32_t tc_winaudio_source_count(void) { return 0; }
int32_t tc_winaudio_source_name(int32_t idx, uint8_t *dst, int32_t cap) { (void)idx; (void)dst; (void)cap; return 0; }
int32_t tc_winaudio_open(const char *sink_name, int32_t sample_rate) { (void)sink_name; (void)sample_rate; return 0; }
int32_t tc_winaudio_clear_abort(void) { return 0; }
int32_t tc_winaudio_write_f32(const float *stereo, int32_t num_floats) { (void)stereo; (void)num_floats; return 0; }
int32_t tc_winaudio_flush(void) { return 0; }
int32_t tc_winaudio_drain(void) { return 0; }
int32_t tc_winaudio_close(void) { return 0; }
int32_t tc_winaudio_mic_open(const char *source_name, int32_t sample_rate) { (void)source_name; (void)sample_rate; return 0; }
int32_t tc_winaudio_mic_read_f32(float *dst, int32_t cap) { (void)dst; (void)cap; return -1; }
int32_t tc_winaudio_mic_close(void) { return 0; }
int64_t tc_win_idle_ms(void) { return 0; }
#endif

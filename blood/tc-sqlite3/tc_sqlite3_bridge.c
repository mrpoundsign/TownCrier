// Handle-table-backed SQLite 3 C bridge for TownCrier (Blood).
//
// Bundled SQLite 3 amalgamation (sqlite3.c / sqlite3.h):
//   The author disclaims copyright to the SQLite source code. In place of
//   a legal notice, SQLite is dedicated to the public domain:
//     https://www.sqlite.org/copyright.html
//
// This bridge avoids GNU-only C extensions so it compiles cleanly under both
// Linux clang and Windows clang/lld-link.

#include "sqlite3.h"

#include <stdint.h>
#include <stdlib.h>
#include <string.h>

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
typedef SRWLOCK tc_sq3_mutex_t;
#define TC_SQ3_MUTEX_INIT SRWLOCK_INIT
static void tc_sq3_lock(tc_sq3_mutex_t *m) { AcquireSRWLockExclusive(m); }
static void tc_sq3_unlock(tc_sq3_mutex_t *m) { ReleaseSRWLockExclusive(m); }
#else
#include <pthread.h>
typedef pthread_mutex_t tc_sq3_mutex_t;
#define TC_SQ3_MUTEX_INIT PTHREAD_MUTEX_INITIALIZER
static void tc_sq3_lock(tc_sq3_mutex_t *m) { pthread_mutex_lock(m); }
static void tc_sq3_unlock(tc_sq3_mutex_t *m) { pthread_mutex_unlock(m); }
#endif

#define TC_SQ3_MAX_DBS   64
#define TC_SQ3_MAX_STMTS 512
#define TC_SQ3_ERR_CAP   512

typedef struct {
    int used;
    sqlite3 *db;
    char last_err[TC_SQ3_ERR_CAP];
} tc_sq3_db_slot_t;

typedef struct {
    int used;
    int32_t db_handle;
    sqlite3_stmt *stmt;
} tc_sq3_stmt_slot_t;

static tc_sq3_mutex_t g_mu = TC_SQ3_MUTEX_INIT;
static tc_sq3_db_slot_t g_dbs[TC_SQ3_MAX_DBS];
static tc_sq3_stmt_slot_t g_stmts[TC_SQ3_MAX_STMTS];
static char g_global_err[TC_SQ3_ERR_CAP];

static void copy_str_trunc(char *dst, size_t cap, const char *src) {
    if (!dst || cap == 0) return;
    if (!src) {
        dst[0] = '\0';
        return;
    }
    size_t len = strlen(src);
    if (len >= cap) len = cap - 1;
    memcpy(dst, src, len);
    dst[len] = '\0';
}

static char *dup_bytes_cstr(const uint8_t *ptr, int32_t len) {
    if (len < 0) len = 0;
    char *buf = (char *)malloc((size_t)len + 1);
    if (!buf) return NULL;
    if (len > 0 && ptr != NULL) {
        memcpy(buf, ptr, (size_t)len);
    }
    buf[len] = '\0';
    return buf;
}

static sqlite3 *get_db_locked(int32_t db_handle, tc_sq3_db_slot_t **out_slot) {
    if (db_handle < 1 || db_handle > TC_SQ3_MAX_DBS) return NULL;
    tc_sq3_db_slot_t *s = &g_dbs[db_handle - 1];
    if (!s->used || !s->db) return NULL;
    if (out_slot) *out_slot = s;
    return s->db;
}

static sqlite3_stmt *get_stmt_locked(int32_t stmt_handle, int32_t *out_db_handle) {
    if (stmt_handle < 1 || stmt_handle > TC_SQ3_MAX_STMTS) return NULL;
    tc_sq3_stmt_slot_t *s = &g_stmts[stmt_handle - 1];
    if (!s->used || !s->stmt) return NULL;
    if (out_db_handle) *out_db_handle = s->db_handle;
    return s->stmt;
}

static void set_db_err_locked(tc_sq3_db_slot_t *slot, sqlite3 *db, const char *fallback) {
    const char *msg = fallback;
    if (db != NULL) {
        const char *m = sqlite3_errmsg(db);
        if (m && m[0] != '\0') msg = m;
    }
    if (slot) {
        copy_str_trunc(slot->last_err, sizeof(slot->last_err), msg);
    }
    copy_str_trunc(g_global_err, sizeof(g_global_err), msg);
}

static int32_t copy_out_bytes(const char *src, int32_t src_len, uint8_t *dst, int32_t cap) {
    if (src_len < 0) src_len = 0;
    if (dst != NULL && cap > 0 && src != NULL && src_len > 0) {
        int32_t n = src_len < cap ? src_len : cap;
        memcpy(dst, src, (size_t)n);
    }
    return src_len;
}

int32_t tc_sq3_open(const uint8_t *path_ptr, int32_t path_len) {
    char *path = dup_bytes_cstr(path_ptr, path_len);
    if (!path) {
        tc_sq3_lock(&g_mu);
        copy_str_trunc(g_global_err, sizeof(g_global_err), "out of memory");
        tc_sq3_unlock(&g_mu);
        return -1;
    }

    tc_sq3_lock(&g_mu);
    int slot_idx = -1;
    for (int i = 0; i < TC_SQ3_MAX_DBS; i++) {
        if (!g_dbs[i].used) {
            slot_idx = i;
            break;
        }
    }
    if (slot_idx < 0) {
        copy_str_trunc(g_global_err, sizeof(g_global_err), "sqlite3 db handle table full");
        tc_sq3_unlock(&g_mu);
        free(path);
        return -1;
    }
    g_dbs[slot_idx].used = 1;
    g_dbs[slot_idx].db = NULL;
    g_dbs[slot_idx].last_err[0] = '\0';
    tc_sq3_unlock(&g_mu);

    sqlite3 *db = NULL;
    int flags = SQLITE_OPEN_READWRITE | SQLITE_OPEN_CREATE | SQLITE_OPEN_URI;
    int rc = sqlite3_open_v2(path, &db, flags, NULL);
    free(path);

    if (rc != SQLITE_OK || db == NULL) {
        tc_sq3_lock(&g_mu);
        set_db_err_locked(&g_dbs[slot_idx], db, "sqlite3_open_v2 failed");
        g_dbs[slot_idx].used = 0;
        g_dbs[slot_idx].db = NULL;
        tc_sq3_unlock(&g_mu);
        if (db != NULL) sqlite3_close_v2(db);
        return -1;
    }

    char *errmsg = NULL;
    rc = sqlite3_exec(
        db,
        "PRAGMA busy_timeout=5000;"
        "PRAGMA journal_mode=WAL;"
        "PRAGMA synchronous=NORMAL;"
        "PRAGMA auto_vacuum=INCREMENTAL;",
        NULL,
        NULL,
        &errmsg
    );
    if (errmsg != NULL) {
        sqlite3_free(errmsg);
    }
    if (rc != SQLITE_OK) {
        tc_sq3_lock(&g_mu);
        set_db_err_locked(&g_dbs[slot_idx], db, "configure sqlite pragmas failed");
        g_dbs[slot_idx].used = 0;
        g_dbs[slot_idx].db = NULL;
        tc_sq3_unlock(&g_mu);
        sqlite3_close_v2(db);
        return -1;
    }

    tc_sq3_lock(&g_mu);
    g_dbs[slot_idx].db = db;
    g_dbs[slot_idx].last_err[0] = '\0';
    tc_sq3_unlock(&g_mu);
    return (int32_t)(slot_idx + 1);
}

int32_t tc_sq3_close(int32_t db_handle) {
    tc_sq3_lock(&g_mu);
    tc_sq3_db_slot_t *slot = NULL;
    sqlite3 *db = get_db_locked(db_handle, &slot);
    if (!db) {
        tc_sq3_unlock(&g_mu);
        return SQLITE_MISUSE;
    }
    for (int i = 0; i < TC_SQ3_MAX_STMTS; i++) {
        if (g_stmts[i].used && g_stmts[i].db_handle == db_handle) {
            if (g_stmts[i].stmt != NULL) {
                sqlite3_finalize(g_stmts[i].stmt);
            }
            g_stmts[i].stmt = NULL;
            g_stmts[i].db_handle = 0;
            g_stmts[i].used = 0;
        }
    }
    slot->db = NULL;
    slot->used = 0;
    slot->last_err[0] = '\0';
    tc_sq3_unlock(&g_mu);

    return sqlite3_close_v2(db);
}

int32_t tc_sq3_exec(int32_t db_handle, const uint8_t *sql_ptr, int32_t sql_len) {
    char *sql = dup_bytes_cstr(sql_ptr, sql_len);
    if (!sql) return SQLITE_NOMEM;

    tc_sq3_lock(&g_mu);
    tc_sq3_db_slot_t *slot = NULL;
    sqlite3 *db = get_db_locked(db_handle, &slot);
    if (!db) {
        tc_sq3_unlock(&g_mu);
        free(sql);
        return SQLITE_MISUSE;
    }
    char *errmsg = NULL;
    int rc = sqlite3_exec(db, sql, NULL, NULL, &errmsg);
    if (rc != SQLITE_OK) {
        if (errmsg != NULL) {
            copy_str_trunc(slot->last_err, sizeof(slot->last_err), errmsg);
            copy_str_trunc(g_global_err, sizeof(g_global_err), errmsg);
            sqlite3_free(errmsg);
        } else {
            set_db_err_locked(slot, db, "sqlite3_exec failed");
        }
    } else {
        if (errmsg != NULL) sqlite3_free(errmsg);
        slot->last_err[0] = '\0';
    }
    tc_sq3_unlock(&g_mu);
    free(sql);
    return rc;
}

int32_t tc_sq3_prepare(int32_t db_handle, const uint8_t *sql_ptr, int32_t sql_len) {
    if (sql_len <= 0 || sql_ptr == NULL) return -1;

    tc_sq3_lock(&g_mu);
    tc_sq3_db_slot_t *slot = NULL;
    sqlite3 *db = get_db_locked(db_handle, &slot);
    if (!db) {
        copy_str_trunc(g_global_err, sizeof(g_global_err), "invalid db handle");
        tc_sq3_unlock(&g_mu);
        return -1;
    }
    int stmt_idx = -1;
    for (int i = 0; i < TC_SQ3_MAX_STMTS; i++) {
        if (!g_stmts[i].used) {
            stmt_idx = i;
            break;
        }
    }
    if (stmt_idx < 0) {
        set_db_err_locked(slot, NULL, "sqlite3 stmt handle table full");
        tc_sq3_unlock(&g_mu);
        return -1;
    }

    sqlite3_stmt *stmt = NULL;
    int rc = sqlite3_prepare_v2(db, (const char *)sql_ptr, sql_len, &stmt, NULL);
    if (rc != SQLITE_OK || stmt == NULL) {
        set_db_err_locked(slot, db, "sqlite3_prepare_v2 failed");
        if (stmt != NULL) sqlite3_finalize(stmt);
        tc_sq3_unlock(&g_mu);
        return -1;
    }
    slot->last_err[0] = '\0';
    g_stmts[stmt_idx].used = 1;
    g_stmts[stmt_idx].db_handle = db_handle;
    g_stmts[stmt_idx].stmt = stmt;
    tc_sq3_unlock(&g_mu);
    return (int32_t)(stmt_idx + 1);
}

int32_t tc_sq3_bind_text(int32_t stmt_handle, int32_t idx, const uint8_t *ptr, int32_t len) {
    tc_sq3_lock(&g_mu);
    int32_t db_h = 0;
    sqlite3_stmt *stmt = get_stmt_locked(stmt_handle, &db_h);
    if (!stmt) {
        tc_sq3_unlock(&g_mu);
        return SQLITE_MISUSE;
    }
    const char *text_ptr = (ptr != NULL && len > 0) ? (const char *)ptr : "";
    int text_len = len > 0 ? len : 0;
    int rc = sqlite3_bind_text(stmt, idx, text_ptr, text_len, SQLITE_TRANSIENT);
    if (rc != SQLITE_OK) {
        tc_sq3_db_slot_t *slot = NULL;
        sqlite3 *db = get_db_locked(db_h, &slot);
        set_db_err_locked(slot, db, "sqlite3_bind_text failed");
    }
    tc_sq3_unlock(&g_mu);
    return rc;
}

int32_t tc_sq3_bind_int64(int32_t stmt_handle, int32_t idx, int64_t val) {
    tc_sq3_lock(&g_mu);
    int32_t db_h = 0;
    sqlite3_stmt *stmt = get_stmt_locked(stmt_handle, &db_h);
    if (!stmt) {
        tc_sq3_unlock(&g_mu);
        return SQLITE_MISUSE;
    }
    int rc = sqlite3_bind_int64(stmt, idx, (sqlite3_int64)val);
    if (rc != SQLITE_OK) {
        tc_sq3_db_slot_t *slot = NULL;
        sqlite3 *db = get_db_locked(db_h, &slot);
        set_db_err_locked(slot, db, "sqlite3_bind_int64 failed");
    }
    tc_sq3_unlock(&g_mu);
    return rc;
}

int32_t tc_sq3_bind_double(int32_t stmt_handle, int32_t idx, double val) {
    tc_sq3_lock(&g_mu);
    int32_t db_h = 0;
    sqlite3_stmt *stmt = get_stmt_locked(stmt_handle, &db_h);
    if (!stmt) {
        tc_sq3_unlock(&g_mu);
        return SQLITE_MISUSE;
    }
    int rc = sqlite3_bind_double(stmt, idx, val);
    if (rc != SQLITE_OK) {
        tc_sq3_db_slot_t *slot = NULL;
        sqlite3 *db = get_db_locked(db_h, &slot);
        set_db_err_locked(slot, db, "sqlite3_bind_double failed");
    }
    tc_sq3_unlock(&g_mu);
    return rc;
}

int32_t tc_sq3_bind_null(int32_t stmt_handle, int32_t idx) {
    tc_sq3_lock(&g_mu);
    int32_t db_h = 0;
    sqlite3_stmt *stmt = get_stmt_locked(stmt_handle, &db_h);
    if (!stmt) {
        tc_sq3_unlock(&g_mu);
        return SQLITE_MISUSE;
    }
    int rc = sqlite3_bind_null(stmt, idx);
    if (rc != SQLITE_OK) {
        tc_sq3_db_slot_t *slot = NULL;
        sqlite3 *db = get_db_locked(db_h, &slot);
        set_db_err_locked(slot, db, "sqlite3_bind_null failed");
    }
    tc_sq3_unlock(&g_mu);
    return rc;
}

int32_t tc_sq3_step(int32_t stmt_handle) {
    tc_sq3_lock(&g_mu);
    int32_t db_h = 0;
    sqlite3_stmt *stmt = get_stmt_locked(stmt_handle, &db_h);
    if (!stmt) {
        tc_sq3_unlock(&g_mu);
        return SQLITE_MISUSE;
    }
    int rc = sqlite3_step(stmt);
    if (rc != SQLITE_ROW && rc != SQLITE_DONE) {
        tc_sq3_db_slot_t *slot = NULL;
        sqlite3 *db = get_db_locked(db_h, &slot);
        set_db_err_locked(slot, db, "sqlite3_step failed");
    }
    tc_sq3_unlock(&g_mu);
    return rc;
}

int32_t tc_sq3_col_count(int32_t stmt_handle) {
    tc_sq3_lock(&g_mu);
    sqlite3_stmt *stmt = get_stmt_locked(stmt_handle, NULL);
    int n = stmt ? sqlite3_column_count(stmt) : 0;
    tc_sq3_unlock(&g_mu);
    return (int32_t)n;
}

int32_t tc_sq3_col_type(int32_t stmt_handle, int32_t col) {
    tc_sq3_lock(&g_mu);
    sqlite3_stmt *stmt = get_stmt_locked(stmt_handle, NULL);
    int t = stmt ? sqlite3_column_type(stmt, col) : SQLITE_NULL;
    tc_sq3_unlock(&g_mu);
    return (int32_t)t;
}

int64_t tc_sq3_col_int64(int32_t stmt_handle, int32_t col) {
    tc_sq3_lock(&g_mu);
    sqlite3_stmt *stmt = get_stmt_locked(stmt_handle, NULL);
    int64_t v = stmt ? (int64_t)sqlite3_column_int64(stmt, col) : 0;
    tc_sq3_unlock(&g_mu);
    return v;
}

double tc_sq3_col_double(int32_t stmt_handle, int32_t col) {
    tc_sq3_lock(&g_mu);
    sqlite3_stmt *stmt = get_stmt_locked(stmt_handle, NULL);
    double v = stmt ? sqlite3_column_double(stmt, col) : 0.0;
    tc_sq3_unlock(&g_mu);
    return v;
}

int32_t tc_sq3_col_text(int32_t stmt_handle, int32_t col, uint8_t *dst, int32_t cap) {
    tc_sq3_lock(&g_mu);
    sqlite3_stmt *stmt = get_stmt_locked(stmt_handle, NULL);
    if (!stmt) {
        tc_sq3_unlock(&g_mu);
        return 0;
    }
    const unsigned char *txt = sqlite3_column_text(stmt, col);
    int len = sqlite3_column_bytes(stmt, col);
    int32_t ret = copy_out_bytes((const char *)txt, (int32_t)len, dst, cap);
    tc_sq3_unlock(&g_mu);
    return ret;
}

int32_t tc_sq3_finalize(int32_t stmt_handle) {
    tc_sq3_lock(&g_mu);
    if (stmt_handle < 1 || stmt_handle > TC_SQ3_MAX_STMTS) {
        tc_sq3_unlock(&g_mu);
        return SQLITE_MISUSE;
    }
    tc_sq3_stmt_slot_t *s = &g_stmts[stmt_handle - 1];
    if (!s->used) {
        tc_sq3_unlock(&g_mu);
        return SQLITE_OK;
    }
    sqlite3_stmt *stmt = s->stmt;
    s->stmt = NULL;
    s->db_handle = 0;
    s->used = 0;
    tc_sq3_unlock(&g_mu);
    return stmt ? sqlite3_finalize(stmt) : SQLITE_OK;
}

int64_t tc_sq3_changes(int32_t db_handle) {
    tc_sq3_lock(&g_mu);
    sqlite3 *db = get_db_locked(db_handle, NULL);
    int64_t n = db ? (int64_t)sqlite3_changes64(db) : 0;
    tc_sq3_unlock(&g_mu);
    return n;
}

int64_t tc_sq3_last_insert_rowid(int32_t db_handle) {
    tc_sq3_lock(&g_mu);
    sqlite3 *db = get_db_locked(db_handle, NULL);
    int64_t n = db ? (int64_t)sqlite3_last_insert_rowid(db) : 0;
    tc_sq3_unlock(&g_mu);
    return n;
}

int32_t tc_sq3_errmsg(int32_t db_handle, uint8_t *dst, int32_t cap) {
    tc_sq3_lock(&g_mu);
    const char *msg = g_global_err;
    if (db_handle >= 1 && db_handle <= TC_SQ3_MAX_DBS && g_dbs[db_handle - 1].used) {
        if (g_dbs[db_handle - 1].last_err[0] != '\0') {
            msg = g_dbs[db_handle - 1].last_err;
        } else if (g_dbs[db_handle - 1].db != NULL) {
            msg = sqlite3_errmsg(g_dbs[db_handle - 1].db);
        }
    }
    int32_t len = msg ? (int32_t)strlen(msg) : 0;
    int32_t ret = copy_out_bytes(msg, len, dst, cap);
    tc_sq3_unlock(&g_mu);
    return ret;
}

int32_t tc_sq3_backup_to(int32_t db_handle, const uint8_t *dst_path_ptr, int32_t dst_path_len) {
    char *dst_path = dup_bytes_cstr(dst_path_ptr, dst_path_len);
    if (!dst_path) return SQLITE_NOMEM;

    tc_sq3_lock(&g_mu);
    tc_sq3_db_slot_t *slot = NULL;
    sqlite3 *src_db = get_db_locked(db_handle, &slot);
    if (!src_db) {
        copy_str_trunc(g_global_err, sizeof(g_global_err), "invalid db handle");
        tc_sq3_unlock(&g_mu);
        free(dst_path);
        return SQLITE_MISUSE;
    }

    sqlite3 *dst_db = NULL;
    int rc = sqlite3_open_v2(
        dst_path,
        &dst_db,
        SQLITE_OPEN_READWRITE | SQLITE_OPEN_CREATE | SQLITE_OPEN_URI,
        NULL
    );
    free(dst_path);

    if (rc != SQLITE_OK || dst_db == NULL) {
        set_db_err_locked(slot, dst_db, "open backup destination failed");
        tc_sq3_unlock(&g_mu);
        if (dst_db != NULL) sqlite3_close_v2(dst_db);
        return rc != SQLITE_OK ? rc : SQLITE_CANTOPEN;
    }

    sqlite3_backup *bk = sqlite3_backup_init(dst_db, "main", src_db, "main");
    if (bk == NULL) {
        rc = sqlite3_errcode(dst_db);
        set_db_err_locked(slot, dst_db, "sqlite3_backup_init failed");
        tc_sq3_unlock(&g_mu);
        sqlite3_close_v2(dst_db);
        return rc != SQLITE_OK ? rc : SQLITE_ERROR;
    }

    do {
        rc = sqlite3_backup_step(bk, 128);
        if (rc == SQLITE_OK || rc == SQLITE_BUSY || rc == SQLITE_LOCKED) {
            sqlite3_sleep(10);
        }
    } while (rc == SQLITE_OK || rc == SQLITE_BUSY || rc == SQLITE_LOCKED);

    int finish_rc = sqlite3_backup_finish(bk);
    if (rc == SQLITE_DONE) rc = finish_rc;
    if (rc != SQLITE_OK) {
        set_db_err_locked(slot, dst_db, "sqlite3_backup failed");
    } else {
        slot->last_err[0] = '\0';
    }
    tc_sq3_unlock(&g_mu);
    sqlite3_close_v2(dst_db);
    return rc;
}

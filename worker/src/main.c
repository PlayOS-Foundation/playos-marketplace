/*
 * main.c — playos-store-worker (Sprint 24)
 *
 * One request per process, spawned by the trusted libplayos store client in
 * the shell. Commands:
 *   refresh-catalog <store_id>
 *   install <store_id> <app_id>
 *   update <app_id>
 *   uninstall <app_id>
 *
 * Options: --data-dir DIR (default /data), --allow-http (LAN/dev stores).
 * Events are line-delimited JSON on the fd in PLAYOS_STORE_EVENT_FD; a
 * terminal `complete` or `error` event is always emitted before exit.
 *
 * SPDX-License-Identifier: MIT
 */
#include "http.h"
#include "icon.h"
#include "playos-runtime/verify.h"

#include <curl/curl.h>
#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/statvfs.h>
#include <sys/types.h>
#include <time.h>
#include <unistd.h>

#define WK_MAX_STORES_FILE   (256u * 1024u)
#define WK_MAX_PACKAGE_BYTES (4ULL * 1024ULL * 1024ULL * 1024ULL)
#define WK_FREE_MARGIN       (64ULL * 1024ULL * 1024ULL)
#define WK_LOG_MAX           (256u * 1024u)
#define WK_PLATFORM_API      1
#define WK_PATH_MAX          1024
#define WK_MAX_ICONS         256u
#define WK_MAX_ICON_BYTES    (2u * 1024u * 1024u)
#define WK_ICON_BUDGET_MS    30000LL
#define WK_ICON_CONNECT_TIMEOUT 5L
#define WK_ICON_TIMEOUT      15L

#if defined(__aarch64__)
#define WK_ARCH "aarch64"
#else
#define WK_ARCH "x86_64"
#endif

struct worker_ctx {
    const char *data_dir;
    int         allow_http;
    int         event_fd;
};

struct store_source {
    char          store_id[PLAYOS_VERIFY_ID_MAX];
    char          name[PLAYOS_VERIFY_NAME_MAX];
    char          catalog_url[PLAYOS_VERIFY_URL_MAX];
    unsigned char public_key[32];
};

/* ── small helpers ─────────────────────────────────────────────────── */

static int wk_join(char *out, size_t out_sz, const char *a, const char *b)
{
    int n = snprintf(out, out_sz, "%s/%s", a, b);
    return (n > 0 && (size_t)n < out_sz) ? 0 : -1;
}

static int wk_mkdir_p(const char *path, mode_t mode)
{
    char tmp[WK_PATH_MAX];
    size_t len, i;

    if (!path || strlen(path) >= sizeof(tmp))
        return -1;
    snprintf(tmp, sizeof(tmp), "%s", path);
    len = strlen(tmp);
    while (len > 1 && tmp[len - 1] == '/')
        tmp[--len] = '\0';
    for (i = 1; i <= len; i++) {
        if (i == len || tmp[i] == '/') {
            char save = tmp[i];
            tmp[i] = '\0';
            if (mkdir(tmp, mode) != 0 && errno != EEXIST)
                return -1;
            tmp[i] = save;
        }
    }
    return 0;
}

static int wk_write_full(int fd, const void *buf, size_t len)
{
    size_t done = 0;
    while (done < len) {
        ssize_t w = write(fd, (const char *)buf + done, len - done);
        if (w < 0) {
            if (errno == EINTR)
                continue;
            return -1;
        }
        done += (size_t)w;
    }
    return 0;
}

static int wk_write_atomic(const char *path, const void *data, size_t len,
                           mode_t mode)
{
    char tmp[WK_PATH_MAX];
    int fd, n;
    size_t done = 0;

    n = snprintf(tmp, sizeof(tmp), "%s.tmp.%d", path, (int)getpid());
    if (n < 0 || (size_t)n >= sizeof(tmp))
        return -1;
    fd = open(tmp, O_WRONLY | O_CREAT | O_TRUNC | O_CLOEXEC, mode);
    if (fd < 0)
        return -1;
    while (done < len) {
        ssize_t w = write(fd, (const char *)data + done, len - done);
        if (w < 0) {
            if (errno == EINTR)
                continue;
            close(fd);
            unlink(tmp);
            return -1;
        }
        done += (size_t)w;
    }
    if (fchmod(fd, mode) != 0 || fsync(fd) != 0) {
        close(fd);
        unlink(tmp);
        return -1;
    }
    if (close(fd) != 0) {
        unlink(tmp);
        return -1;
    }
    if (rename(tmp, path) != 0) {
        unlink(tmp);
        return -1;
    }
    return 0;
}

/* Read up to max bytes. Returns 0 ok, -2 missing, -1 error/too large. */
static int wk_read_file(const char *path, size_t max, char **out,
                        size_t *out_len)
{
    int fd;
    struct stat st;
    char *buf;
    size_t done = 0;

    *out = NULL;
    if (out_len)
        *out_len = 0;
    fd = open(path, O_RDONLY | O_CLOEXEC);
    if (fd < 0)
        return errno == ENOENT ? -2 : -1;
    if (fstat(fd, &st) != 0 || st.st_size < 0 ||
        (size_t)st.st_size > max) {
        close(fd);
        return -1;
    }
    buf = malloc((size_t)st.st_size + 1);
    if (!buf) {
        close(fd);
        return -1;
    }
    while (done < (size_t)st.st_size) {
        ssize_t r = read(fd, buf + done, (size_t)st.st_size - done);
        if (r < 0) {
            if (errno == EINTR)
                continue;
            free(buf);
            close(fd);
            return -1;
        }
        if (r == 0)
            break;
        done += (size_t)r;
    }
    close(fd);
    if (done != (size_t)st.st_size) {
        free(buf);
        return -1;
    }
    buf[done] = '\0';
    *out = buf;
    if (out_len)
        *out_len = done;
    return 0;
}

static int wk_rm_rf(const char *path)
{
    struct stat st;
    if (lstat(path, &st) != 0)
        return errno == ENOENT ? 0 : -1;
    if (!S_ISDIR(st.st_mode)) {
        if (unlink(path) != 0 && errno != ENOENT)
            return -1;
        return 0;
    }
    {
        DIR *d = opendir(path);
        struct dirent *de;
        if (!d)
            return -1;
        while ((de = readdir(d)) != NULL) {
            char child[WK_PATH_MAX];
            if (strcmp(de->d_name, ".") == 0 || strcmp(de->d_name, "..") == 0)
                continue;
            if (wk_join(child, sizeof(child), path, de->d_name) != 0) {
                closedir(d);
                return -1;
            }
            if (wk_rm_rf(child) != 0) {
                closedir(d);
                return -1;
            }
        }
        closedir(d);
    }
    if (rmdir(path) != 0 && errno != ENOENT)
        return -1;
    return 0;
}

static int wk_path_exists(const char *path)
{
    struct stat st;
    return lstat(path, &st) == 0;
}

static int wk_free_space(const char *data_dir, uint64_t *avail)
{
    struct statvfs sv;
    if (statvfs(data_dir, &sv) != 0)
        return -1;
    *avail = (uint64_t)sv.f_bavail * (uint64_t)sv.f_frsize;
    return 0;
}

static void wk_now_utc(char out[32])
{
    time_t t = time(NULL);
    struct tm tm;
    if (gmtime_r(&t, &tm) == NULL) {
        snprintf(out, 32, "1970-01-01T00:00:00Z");
        return;
    }
    strftime(out, 32, "%Y-%m-%dT%H:%M:%SZ", &tm);
}

/* ── logging ───────────────────────────────────────────────────────── */

static void wk_log(struct worker_ctx *ctx, const char *fmt, ...)
{
    char path[WK_PATH_MAX];
    char line[1024];
    char ts[32];
    int n;
    int fd;
    va_list ap;
    struct stat st;

    if (!ctx || !ctx->data_dir)
        return;
    if (wk_join(path, sizeof(path), ctx->data_dir, "log") != 0 ||
        wk_mkdir_p(path, 0755) != 0 ||
        wk_join(path, sizeof(path), ctx->data_dir, "log/store-worker.log") != 0)
        return;
    if (stat(path, &st) == 0 && (uint64_t)st.st_size > WK_LOG_MAX) {
        char oldpath[WK_PATH_MAX + 8];
        snprintf(oldpath, sizeof(oldpath), "%s.1", path);
        rename(path, oldpath);
    }
    wk_now_utc(ts);
    n = snprintf(line, sizeof(line), "%s playos-store-worker[%d] ", ts,
                 (int)getpid());
    if (n < 0 || (size_t)n >= sizeof(line))
        return;
    va_start(ap, fmt);
    vsnprintf(line + n, sizeof(line) - (size_t)n, fmt, ap);
    va_end(ap);
    {
        size_t l = strlen(line);
        if (l + 1 < sizeof(line)) {
            line[l++] = '\n';
            line[l] = '\0';
        }
    }
    fd = open(path, O_WRONLY | O_CREAT | O_APPEND | O_CLOEXEC, 0600);
    if (fd >= 0) {
        wk_write_full(fd, line, strlen(line));
        close(fd);
    }
}

/* ── event emission ────────────────────────────────────────────────── */

static void json_escape(char *out, size_t out_sz, const char *in)
{
    size_t o = 0;
    const unsigned char *p = (const unsigned char *)(in ? in : "");
    while (*p && o + 7 < out_sz) {
        unsigned char c = *p++;
        switch (c) {
        case '"': out[o++] = '\\'; out[o++] = '"'; break;
        case '\\': out[o++] = '\\'; out[o++] = '\\'; break;
        case '\n': out[o++] = '\\'; out[o++] = 'n'; break;
        case '\r': out[o++] = '\\'; out[o++] = 'r'; break;
        case '\t': out[o++] = '\\'; out[o++] = 't'; break;
        default:
            if (c < 0x20) {
                o += (size_t)snprintf(out + o, out_sz - o, "\\u%04x", c);
            } else {
                out[o++] = (char)c;
            }
            break;
        }
    }
    out[o] = '\0';
}

static int wk_emit(struct worker_ctx *ctx, const char *event,
                   const char *store_id, const char *app_id, int percent,
                   const char *error, const char *message)
{
    char line[3072];
    char e_store[128], e_app[160], e_err[96], e_msg[768];
    int n;

    if (!ctx || ctx->event_fd < 0)
        return 0;
    if (percent < 0)
        percent = 0;
    if (percent > 100)
        percent = 100;
    json_escape(e_store, sizeof(e_store), store_id);
    json_escape(e_app, sizeof(e_app), app_id);
    json_escape(e_err, sizeof(e_err), error);
    json_escape(e_msg, sizeof(e_msg), message);
    n = snprintf(line, sizeof(line),
                 "{\"event\":\"%s\",\"store_id\":\"%s\",\"app_id\":\"%s\","
                 "\"percent\":%d,\"error\":\"%s\",\"message\":\"%s\"}\n",
                 event, e_store, e_app, percent, e_err, e_msg);
    if (n < 0 || (size_t)n >= sizeof(line))
        return -1;
    if (wk_write_full(ctx->event_fd, line, (size_t)n) != 0)
        return -1;
    return 0;
}

static int wk_fail(struct worker_ctx *ctx, const char *store_id,
                   const char *app_id, const char *error,
                   const char *message)
{
    wk_emit(ctx, "error", store_id, app_id, 0, error, message);
    wk_log(ctx, "result=error store=%s app=%s code=%s detail=%s",
           store_id ? store_id : "", app_id ? app_id : "",
           error ? error : "", message ? message : "");
    return 1;
}

static int wk_success(struct worker_ctx *ctx, const char *store_id,
                      const char *app_id)
{
    wk_emit(ctx, "complete", store_id, app_id, 100, "", "");
    wk_log(ctx, "result=complete store=%s app=%s", store_id ? store_id : "",
           app_id ? app_id : "");
    return 0;
}

/* ── entitlements ──────────────────────────────────────────────────── */

static int wk_key_load(struct worker_ctx *ctx, unsigned char key[32],
                       int create)
{
    char path[WK_PATH_MAX];
    char *buf = NULL;
    size_t len = 0;
    int rc;

    if (wk_join(path, sizeof(path), ctx->data_dir,
                "system/store-entitlement.key") != 0)
        return -1;
    rc = wk_read_file(path, 64, &buf, &len);
    if (rc == 0) {
        if (len != 32) {
            free(buf);
            return -1;
        }
        memcpy(key, buf, 32);
        free(buf);
        return 0;
    }
    if (rc != -2 || !create)
        return -1;
    {
        char dir[WK_PATH_MAX];
        int fd;
        size_t got = 0;
        if (wk_join(dir, sizeof(dir), ctx->data_dir, "system") != 0 ||
            wk_mkdir_p(dir, 0755) != 0)
            return -1;
        fd = open("/dev/urandom", O_RDONLY | O_CLOEXEC);
        if (fd < 0)
            return -1;
        while (got < 32) {
            ssize_t r = read(fd, key + got, 32 - got);
            if (r < 0) {
                if (errno == EINTR)
                    continue;
                close(fd);
                return -1;
            }
            if (r == 0) {
                close(fd);
                return -1;
            }
            got += (size_t)r;
        }
        close(fd);
    }
    if (wk_write_atomic(path, key, 32, 0600) != 0)
        return -1;
    return 0;
}

static int wk_write_entitlement(struct worker_ctx *ctx, const char *app_id,
                                const char *store_id, const char *sha256,
                                const unsigned char key[32])
{
    char dir[WK_PATH_MAX], path[WK_PATH_MAX], rec[512], ts[32];
    size_t n;

    if (wk_join(dir, sizeof(dir), ctx->data_dir, "entitlements") != 0 ||
        wk_mkdir_p(dir, 0700) != 0)
        return -1;
    chmod(dir, 0700);
    {
        size_t dl = strlen(dir), al = strlen(app_id);
        if (dl + 1 + al + 5 + 1 > sizeof(path))
            return -1;
        memcpy(path, dir, dl);
        path[dl] = '/';
        memcpy(path + dl + 1, app_id, al);
        memcpy(path + dl + 1 + al, ".json", 6);
    }
    wk_now_utc(ts);
    if (playos_verify_entitlement_build(app_id, store_id, sha256, ts, key,
                                        rec, sizeof(rec)) != 0)
        return -1;
    n = strlen(rec);
    return wk_write_atomic(path, rec, n, 0600);
}

/* ── stores.json / catalog ─────────────────────────────────────────── */

static int wk_parse_store_obj(const struct playos_verify_json *o,
                              struct store_source *out)
{
    const char *id, *name, *url, *pub;
    if (!o || o->type != PLAYOS_VERIFY_JSON_OBJECT)
        return -1;
    {
        const struct playos_verify_json *v;
        v = playos_verify_json_get(o, "store_id");
        id = (v && v->type == PLAYOS_VERIFY_JSON_STRING) ? v->string : NULL;
        v = playos_verify_json_get(o, "name");
        name = (v && v->type == PLAYOS_VERIFY_JSON_STRING) ? v->string : NULL;
        v = playos_verify_json_get(o, "catalog_url");
        url = (v && v->type == PLAYOS_VERIFY_JSON_STRING) ? v->string : NULL;
        v = playos_verify_json_get(o, "public_key");
        pub = (v && v->type == PLAYOS_VERIFY_JSON_STRING) ? v->string : NULL;
    }
    if (!id || !playos_verify_safe_id(id) || !name || !name[0] || !url ||
        !pub)
        return -1;
    if (strncmp(url, "https://", 8) != 0 && strncmp(url, "http://", 7) != 0)
        return -1;
    memset(out, 0, sizeof(*out));
    snprintf(out->store_id, sizeof(out->store_id), "%s", id);
    snprintf(out->name, sizeof(out->name), "%s", name);
    snprintf(out->catalog_url, sizeof(out->catalog_url), "%s", url);
    if (playos_verify_pubkey_parse(pub, out->public_key) != 0)
        return -1;
    return 0;
}

/* Returns 0 found, 1 not found, -1 invalid stores.json/missing. */
static int wk_lookup_store(struct worker_ctx *ctx, const char *store_id,
                           struct store_source *out)
{
    char path[WK_PATH_MAX];
    char *raw = NULL;
    size_t len = 0;
    struct playos_verify_json *dom = NULL;
    char jerr[128];
    size_t i;
    int found = 1;

    if (wk_join(path, sizeof(path), ctx->data_dir, "config/stores.json") != 0)
        return -1;
    if (wk_read_file(path, WK_MAX_STORES_FILE, &raw, &len) != 0)
        return -1;
    if (playos_verify_json_parse(raw, len, &dom, jerr, sizeof(jerr)) != 0 ||
        !dom || dom->type != PLAYOS_VERIFY_JSON_ARRAY) {
        playos_verify_json_free(dom);
        free(raw);
        return -1;
    }
    for (i = 0; i < dom->item_count; i++) {
        const struct playos_verify_json *o = dom->items[i];
        const struct playos_verify_json *idv = playos_verify_json_get(o, "store_id");
        const char *id = (idv && idv->type == PLAYOS_VERIFY_JSON_STRING)
                             ? idv->string : NULL;
        if (!id || strcmp(id, store_id) != 0)
            continue;
        if (wk_parse_store_obj(o, out) != 0) {
            found = -1;
            break;
        }
        found = 0;
        break;
    }
    playos_verify_json_free(dom);
    free(raw);
    return found;
}

static int wk_fetch_catalog(struct worker_ctx *ctx,
                            const struct store_source *store,
                            struct playos_verify_catalog *cat,
                            char *err_code, size_t err_code_sz,
                            char *detail, size_t detail_sz)
{
    char *raw = NULL;
    size_t len = 0;
    char derr[256];
    char verr[128];
    char base[WK_PATH_MAX], dir[WK_PATH_MAX], path[WK_PATH_MAX];
    int rc;

    err_code[0] = '\0';
    if (detail && detail_sz)
        detail[0] = '\0';
    if (wk_http_get_memory(store->catalog_url, ctx->allow_http,
                           PLAYOS_VERIFY_CATALOG_MAX, &raw, &len,
                           derr, sizeof(derr)) != 0) {
        snprintf(err_code, err_code_sz, "catalog_fetch_failed");
        snprintf(detail, detail_sz, "catalog fetch failed: %.200s", derr);
        return -1;
    }
    verr[0] = '\0';
    rc = playos_verify_catalog(raw, len, store->public_key, store->store_id,
                               cat, verr, sizeof(verr), detail, detail_sz);
    free(raw);
    if (rc != 0) {
        snprintf(err_code, err_code_sz, "catalog_signature_invalid");
        if (detail && !detail[0])
            snprintf(detail, detail_sz, "catalog verification failed: %s", verr);
        return -1;
    }
    if (wk_join(base, sizeof(base), ctx->data_dir, "stores") != 0 ||
        wk_mkdir_p(base, 0700) != 0 ||
        wk_join(dir, sizeof(dir), base, store->store_id) != 0 ||
        wk_mkdir_p(dir, 0700) != 0) {
        snprintf(err_code, err_code_sz, "catalog_fetch_failed");
        snprintf(detail, detail_sz, "cannot create catalog cache directory");
        playos_verify_catalog_free(cat);
        return -1;
    }
    chmod(dir, 0700);
    if (wk_join(path, sizeof(path), dir, "catalog.json") != 0 ||
        wk_write_atomic(path, cat->canonical, cat->canonical_len, 0600) != 0) {
        snprintf(err_code, err_code_sz, "catalog_fetch_failed");
        snprintf(detail, detail_sz, "cannot write catalog cache");
        playos_verify_catalog_free(cat);
        return -1;
    }
    wk_emit(ctx, "catalog_ready", store->store_id, "", 100, "", "");
    wk_log(ctx, "catalog verified store=%s items=%zu", store->store_id,
           cat->item_count);
    return 0;
}

/* ── catalog icon cache (Sprint 121) ───────────────────────────────── */

static long long
wk_monotonic_ms(void)
{
    struct timespec ts;
    if (clock_gettime(CLOCK_MONOTONIC, &ts) != 0)
        return 0;
    return (long long)ts.tv_sec * 1000LL + (long long)(ts.tv_nsec / 1000000L);
}

static int
wk_icon_store_ok(const char *s)
{
    return s && playos_verify_safe_id(s) && strlen(s) <= 63;
}

static int
wk_icon_app_ok(const char *s)
{
    return s && playos_verify_safe_id(s) && strlen(s) <= 127;
}

static int
wk_icon_version_ok(const char *v)
{
    size_t n, i;
    if (!v)
        return 0;
    n = strlen(v);
    if (n == 0 || n > 31 || strstr(v, ".."))
        return 0;
    for (i = 0; i < n; i++) {
        unsigned char c = (unsigned char)v[i];
        int ok = (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') ||
                 (c >= '0' && c <= '9') ||
                 (i > 0 && (c == '.' || c == '_' || c == '+' || c == '-'));
        if (!ok)
            return 0;
    }
    return 1;
}

static int
wk_icon_root(struct worker_ctx *ctx, const char *store_id,
             char *out, size_t out_sz)
{
    char base[WK_PATH_MAX], store_dir[WK_PATH_MAX];
    if (!wk_icon_store_ok(store_id))
        return -1;
    if (wk_join(base, sizeof(base), ctx->data_dir, "stores") != 0 ||
        wk_join(store_dir, sizeof(store_dir), base, store_id) != 0 ||
        wk_join(out, out_sz, store_dir, "icons") != 0)
        return -1;
    return 0;
}

static int
wk_icon_in_catalog(const struct playos_verify_catalog *cat,
                   const char *app_id, const char *version)
{
    size_t i;
    if (!cat || !app_id || !version)
        return 0;
    for (i = 0; i < cat->item_count; i++) {
        const struct playos_verify_catalog_item *it = &cat->items[i];
        if (it->icon_url[0] &&
            strcmp(it->app_id, app_id) == 0 &&
            strcmp(it->version, version) == 0)
            return 1;
    }
    return 0;
}

static void
wk_icon_prune(struct worker_ctx *ctx, const char *store_id,
              const struct playos_verify_catalog *cat)
{
    char root[WK_PATH_MAX];
    DIR *d;
    struct dirent *de;

    if (!ctx || wk_icon_root(ctx, store_id, root, sizeof(root)) != 0)
        return;
    d = opendir(root);
    if (!d)
        return;
    while ((de = readdir(d)) != NULL) {
        char app_dir[WK_PATH_MAX];
        struct stat st;
        DIR *ad;
        struct dirent *fe;
        int kept = 0;

        if (strcmp(de->d_name, ".") == 0 || strcmp(de->d_name, "..") == 0)
            continue;
        if (!wk_icon_app_ok(de->d_name)) {
            if (wk_join(app_dir, sizeof(app_dir), root, de->d_name) == 0)
                wk_rm_rf(app_dir);
            continue;
        }
        if (wk_join(app_dir, sizeof(app_dir), root, de->d_name) != 0)
            continue;
        if (lstat(app_dir, &st) != 0)
            continue;
        if (!S_ISDIR(st.st_mode) || S_ISLNK(st.st_mode)) {
            unlink(app_dir);
            continue;
        }
        ad = opendir(app_dir);
        if (!ad)
            continue;
        while ((fe = readdir(ad)) != NULL) {
            char file[WK_PATH_MAX];
            char version[64];
            size_t nl;
            int keep = 0;

            if (strcmp(fe->d_name, ".") == 0 || strcmp(fe->d_name, "..") == 0)
                continue;
            if (wk_join(file, sizeof(file), app_dir, fe->d_name) != 0)
                continue;
            nl = strlen(fe->d_name);
            if (nl > 4 && strcmp(fe->d_name + nl - 4, ".png") == 0 &&
                nl - 4 < sizeof(version)) {
                memcpy(version, fe->d_name, nl - 4);
                version[nl - 4] = '\0';
                if (wk_icon_version_ok(version) &&
                    wk_icon_in_catalog(cat, de->d_name, version))
                    keep = 1;
            }
            if (keep) {
                kept++;
            } else {
                if (lstat(file, &st) == 0 && S_ISDIR(st.st_mode) &&
                    !S_ISLNK(st.st_mode))
                    wk_rm_rf(file);
                else
                    unlink(file);
            }
        }
        closedir(ad);
        if (!kept)
            rmdir(app_dir);
    }
    closedir(d);
}

static void
wk_cache_icons(struct worker_ctx *ctx, const struct store_source *store,
               const struct playos_verify_catalog *cat)
{
    long long deadline;
    size_t i;
    int cached = 0, failed = 0, skipped = 0;

    if (!ctx || !store || !cat)
        return;
    if (!wk_icon_store_ok(store->store_id)) {
        wk_log(ctx, "icons store= skipped=invalid-store");
        return;
    }
    deadline = wk_monotonic_ms() + WK_ICON_BUDGET_MS;
    for (i = 0; i < cat->item_count; i++) {
        const struct playos_verify_catalog_item *it = &cat->items[i];
        char *raw = NULL;
        size_t raw_len = 0;
        char derr[256];
        char root[WK_PATH_MAX], app_dir[WK_PATH_MAX], path[WK_PATH_MAX];
        unsigned w = 0, h = 0;

        if (!it->icon_url[0]) {
            skipped++;
            continue;
        }
        if (!wk_icon_app_ok(it->app_id) || !wk_icon_version_ok(it->version)) {
            skipped++;
            continue;
        }
        if ((unsigned)(cached + failed) >= WK_MAX_ICONS ||
            wk_monotonic_ms() >= deadline) {
            skipped++;
            continue;
        }
        derr[0] = '\0';
        if (wk_http_get_memory_ex(it->icon_url, ctx->allow_http,
                                  WK_MAX_ICON_BYTES,
                                  WK_ICON_CONNECT_TIMEOUT, WK_ICON_TIMEOUT,
                                  &raw, &raw_len, derr, sizeof(derr)) != 0) {
            failed++;
            free(raw);
            continue;
        }
        if (wk_icon_validate((const unsigned char *)raw, raw_len, &w, &h) != 0) {
            failed++;
            free(raw);
            continue;
        }
        if (wk_icon_root(ctx, store->store_id, root, sizeof(root)) != 0 ||
            wk_mkdir_p(root, 0700) != 0 || chmod(root, 0700) != 0 ||
            wk_join(app_dir, sizeof(app_dir), root, it->app_id) != 0 ||
            wk_mkdir_p(app_dir, 0700) != 0 || chmod(app_dir, 0700) != 0 ||
            wk_join(path, sizeof(path), app_dir, it->version) != 0 ||
            snprintf(path + strlen(path), sizeof(path) - strlen(path),
                     ".png") <= 0 ||
            wk_write_atomic(path, raw, raw_len, 0600) != 0) {
            failed++;
            free(raw);
            continue;
        }
        free(raw);
        cached++;
    }
    wk_icon_prune(ctx, store->store_id, cat);
    wk_log(ctx, "icons store=%s cached=%d failed=%d skipped=%d",
           store->store_id, cached, failed, skipped);
}

/* ── download progress ─────────────────────────────────────────────── */

struct progress_ctx {
    struct worker_ctx *ctx;
    const char        *store_id;
    const char        *app_id;
};

static void download_progress_cb(void *uc, uint64_t got, uint64_t total)
{
    struct progress_ctx *pc = uc;
    int pct = 0;
    (void)got;
    if (total > 0)
        pct = (got >= total) ? 100 : (int)((got * 100ULL) / total);
    wk_emit(pc->ctx, "download_progress", pc->store_id, pc->app_id, pct,
            "", "");
}

/* ── commands ──────────────────────────────────────────────────────── */

static const char *wk_map_pkg_error(const char *host)
{
    if (!host)
        return "install_failed";
    if (strcmp(host, "unsupported_format") == 0)
        return "package_unsupported_format";
    if (strcmp(host, "invalid_signature") == 0)
        return "package_signature_invalid";
    if (strcmp(host, "size_mismatch") == 0 ||
        strcmp(host, "hash_mismatch") == 0 ||
        strcmp(host, "bad_merkle") == 0)
        return "package_hash_mismatch";
    if (strcmp(host, "api_too_new") == 0)
        return "api_too_new";
    if (strcmp(host, "arch_mismatch") == 0)
        return "arch_mismatch";
    return "install_failed";
}

static int wk_cmd_refresh(struct worker_ctx *ctx, const char *store_id)
{
    struct store_source store;
    struct playos_verify_catalog cat;
    char err_code[64] = {0}, detail[256] = {0};
    int rc;

    if (!store_id || !playos_verify_safe_id(store_id)) {
        return wk_fail(ctx, store_id, "", "catalog_fetch_failed",
                       "invalid store id");
    }
    rc = wk_lookup_store(ctx, store_id, &store);
    if (rc != 0)
        return wk_fail(ctx, store_id, "", "catalog_fetch_failed",
                       rc == 1 ? "store not configured"
                               : "invalid stores.json");
    memset(&cat, 0, sizeof(cat));
    if (wk_fetch_catalog(ctx, &store, &cat, err_code, sizeof(err_code),
                         detail, sizeof(detail)) != 0)
        return wk_fail(ctx, store_id, "", err_code, detail);
    wk_cache_icons(ctx, &store, &cat);
    playos_verify_catalog_free(&cat);
    return wk_success(ctx, store_id, "");
}

static int wk_cmd_uninstall(struct worker_ctx *ctx, const char *app_id)
{
    char path[WK_PATH_MAX];

    if (!app_id || !playos_verify_safe_id(app_id))
        return wk_fail(ctx, "", app_id, "install_failed", "invalid app id");
    if (snprintf(path, sizeof(path), "%s/games/%s", ctx->data_dir, app_id) < 0)
        return wk_fail(ctx, "", app_id, "install_failed", "path error");
    if (wk_rm_rf(path) != 0)
        return wk_fail(ctx, "", app_id, "install_failed", "cannot remove game");
    snprintf(path, sizeof(path), "%s/games/%s.new", ctx->data_dir, app_id);
    wk_rm_rf(path);
    snprintf(path, sizeof(path), "%s/games/%s.old", ctx->data_dir, app_id);
    wk_rm_rf(path);
    snprintf(path, sizeof(path), "%s/entitlements/%s.json", ctx->data_dir,
             app_id);
    if (unlink(path) != 0 && errno != ENOENT)
        return wk_fail(ctx, "", app_id, "install_failed",
                       "cannot remove entitlement");
    wk_log(ctx, "uninstalled app=%s", app_id);
    return wk_success(ctx, "", app_id);
}

/* Compare dotted version strings; numeric components compare numerically. */
static int wk_version_cmp(const char *a, const char *b)
{
    while (*a || *b) {
        const char *ea = a, *eb = b;
        size_t la, lb;
        while (*ea && *ea != '.')
            ea++;
        while (*eb && *eb != '.')
            eb++;
        la = (size_t)(ea - a);
        lb = (size_t)(eb - b);
        {
            int da = 1, db = 1;
            size_t i;
            for (i = 0; i < la; i++)
                if (a[i] < '0' || a[i] > '9')
                    da = 0;
            for (i = 0; i < lb; i++)
                if (b[i] < '0' || b[i] > '9')
                    db = 0;
            if (da && db) {
                while (la > 1 && *a == '0') { a++; la--; }
                while (lb > 1 && *b == '0') { b++; lb--; }
                if (la != lb)
                    return la < lb ? -1 : 1;
                if (la && memcmp(a, b, la) != 0)
                    return memcmp(a, b, la) < 0 ? -1 : 1;
            } else {
                size_t min = la < lb ? la : lb;
                int c = min ? memcmp(a, b, min) : 0;
                if (c != 0)
                    return c < 0 ? -1 : 1;
                if (la != lb)
                    return la < lb ? -1 : 1;
            }
        }
        a = *ea ? ea + 1 : ea;
        b = *eb ? eb + 1 : eb;
    }
    return 0;
}


/* ── Sprint 132: delta update support ─────────────────────────────── */

static int wk_deltas_url(const char *catalog_url, char *out, size_t out_sz)
{
    static const char suffix[] = "/catalog.json";
    size_t len, slen;
    if (!catalog_url || !out || out_sz == 0)
        return -1;
    len = strlen(catalog_url);
    slen = strlen(suffix);
    if (len <= slen || strcmp(catalog_url + len - slen, suffix) != 0)
        return -1;
    if (snprintf(out, out_sz, "%.*s/deltas.json", (int)(len - slen),
                 catalog_url) >= (int)out_sz)
        return -1;
    return 0;
}

static int wk_read_installed_version(struct worker_ctx *ctx,
                                     const char *app_id,
                                     char *out, size_t out_sz)
{
    char path[WK_PATH_MAX];
    char *raw = NULL;
    size_t len = 0;
    struct playos_verify_json *dom = NULL;
    char jerr[128];
    const struct playos_verify_json *v;
    int rc = -1;

    if (out && out_sz)
        out[0] = '\0';
    if (snprintf(path, sizeof(path), "%s/games/%s/manifest.json",
                 ctx->data_dir, app_id) >= (int)sizeof(path))
        return -1;
    if (wk_read_file(path, PLAYOS_VERIFY_MANIFEST_MAX, &raw, &len) != 0)
        return -1;
    if (playos_verify_json_parse(raw, len, &dom, jerr, sizeof(jerr)) != 0)
        goto out;
    v = dom ? playos_verify_json_get(dom, "version") : NULL;
    if (!v || v->type != PLAYOS_VERIFY_JSON_STRING || !v->string[0] ||
        strlen(v->string) >= out_sz)
        goto out;
    snprintf(out, out_sz, "%s", v->string);
    rc = 0;
out:
    free(raw);
    playos_verify_json_free(dom);
    return rc;
}

/* Returns 1 when the delta update completed and was recorded, 0 to fall back
 * to the full .gpk update path. All failures are non-fatal for the caller. */
static int wk_try_delta_update(struct worker_ctx *ctx,
                               const struct store_source *store,
                               const struct playos_verify_catalog_item *item,
                               const char *store_id, const char *app_id,
                               const char *installed_version,
                               const char *installed_sha,
                               const unsigned char platform_key[32],
                               const unsigned char entkey[32],
                               char *detail, size_t detail_size)
{
    char durl[PLAYOS_VERIFY_URL_MAX];
    char *raw = NULL;
    size_t raw_len = 0;
    struct playos_verify_delta_index idx;
    const struct playos_verify_delta_index_item *match = NULL;
    struct playos_verify_delta dinfo;
    char derr[256], verr[64], vdetail[256];
    char delta_path[WK_PATH_MAX] = {0}, tmp[WK_PATH_MAX];
    char downloads[WK_PATH_MAX], games_root[WK_PATH_MAX];
    char game_dir[WK_PATH_MAX], new_dir[WK_PATH_MAX] = {0}, old_dir[WK_PATH_MAX];
    char filename[256];
    uint64_t avail = 0;
    struct progress_ctx pc;
    size_t i;
    int rc = 0;
    const char *fault;

    memset(&idx, 0, sizeof(idx));
    memset(&dinfo, 0, sizeof(dinfo));
    (void)detail;
    (void)detail_size;
    if (!installed_version || !installed_version[0] ||
        !installed_sha || !installed_sha[0])
        return 0;
    if (wk_deltas_url(store->catalog_url, durl, sizeof(durl)) != 0)
        return 0;
    if (wk_http_get_memory(durl, ctx->allow_http, PLAYOS_VERIFY_CATALOG_MAX,
                           &raw, &raw_len, derr, sizeof(derr)) != 0) {
        wk_log(ctx, "delta skip app=%s store=%s reason=index_unavailable",
               app_id, store_id);
        return 0;
    }
    if (playos_verify_deltas_index(raw, raw_len, store->public_key,
                                   store->store_id, &idx, verr, sizeof(verr),
                                   vdetail, sizeof(vdetail)) != 0) {
        wk_log(ctx, "delta skip app=%s store=%s reason=invalid_index (%s)",
               app_id, store_id, verr);
        free(raw);
        return 0;
    }
    free(raw);
    raw = NULL;
    for (i = 0; i < idx.item_count; i++) {
        const struct playos_verify_delta_index_item *it = &idx.items[i];
        if (strcmp(it->app_id, app_id) != 0)
            continue;
        if (strcmp(it->from_version, installed_version) != 0)
            continue;
        if (strcmp(it->from_sha256, installed_sha) != 0)
            continue;
        if (strcmp(it->to_version, item->version) != 0)
            continue;
        if (strcmp(it->to_sha256, item->sha256) != 0)
            continue;
        if (strcmp(it->format, "gpd-1") != 0)
            continue;
        match = it;
        break;
    }
    if (!match) {
        wk_log(ctx, "delta skip app=%s store=%s reason=no_matching_delta",
               app_id, store_id);
        goto out;
    }
    if (match->size >= item->size || match->size > WK_MAX_PACKAGE_BYTES) {
        wk_log(ctx, "delta skip app=%s store=%s reason=not_smaller",
               app_id, store_id);
        goto out;
    }
    if (wk_join(downloads, sizeof(downloads), ctx->data_dir, "downloads") != 0 ||
        wk_mkdir_p(downloads, 0755) != 0) {
        wk_log(ctx, "delta skip app=%s store=%s reason=downloads_dir",
               app_id, store_id);
        goto out;
    }
    if (snprintf(filename, sizeof(filename), "%s-%s-to-%s.gpd", app_id,
                 installed_version, item->version) >= (int)sizeof(filename))
        goto out;
    if (wk_join(delta_path, sizeof(delta_path), downloads, filename) != 0 ||
        snprintf(tmp, sizeof(tmp), "%s.tmp", delta_path) < 0)
        goto out;
    if (wk_free_space(ctx->data_dir, &avail) != 0 ||
        avail < WK_FREE_MARGIN || match->size > avail - WK_FREE_MARGIN) {
        wk_log(ctx, "delta skip app=%s store=%s reason=insufficient_space",
               app_id, store_id);
        goto out;
    }
    memset(&pc, 0, sizeof(pc));
    pc.ctx = ctx; pc.store_id = store_id; pc.app_id = app_id;
    derr[0] = '\0';
    if (wk_http_download(match->url, ctx->allow_http, tmp, match->size,
                         WK_MAX_PACKAGE_BYTES, download_progress_cb, &pc,
                         derr, sizeof(derr)) != 0) {
        wk_log(ctx, "delta skip app=%s store=%s reason=download_failed (%s)",
               app_id, store_id, derr);
        unlink(tmp);
        goto out;
    }
    if (rename(tmp, delta_path) != 0) {
        unlink(tmp);
        goto out;
    }
    verr[0] = vdetail[0] = '\0';
    if (playos_verify_delta(delta_path, platform_key, WK_PLATFORM_API,
                            WK_ARCH, &dinfo, verr, sizeof(verr),
                            vdetail, sizeof(vdetail)) != 0) {
        wk_log(ctx, "delta skip app=%s store=%s reason=verify_failed (%s)",
               app_id, store_id, verr);
        goto cleanup_delta;
    }
    if (strcmp(dinfo.app_id, app_id) != 0 ||
        strcmp(dinfo.from_version, installed_version) != 0 ||
        strcmp(dinfo.to_version, item->version) != 0 ||
        strcmp(dinfo.to_sha256, item->sha256) != 0 ||
        strcmp(dinfo.from_sha256, installed_sha) != 0) {
        wk_log(ctx, "delta skip app=%s store=%s reason=identity_mismatch",
               app_id, store_id);
        goto cleanup_delta;
    }
    if (wk_free_space(ctx->data_dir, &avail) != 0 ||
        avail < WK_FREE_MARGIN ||
        dinfo.payload_size > avail - WK_FREE_MARGIN ||
        match->size > avail - WK_FREE_MARGIN - dinfo.payload_size) {
        wk_log(ctx, "delta skip app=%s store=%s reason=insufficient_space",
               app_id, store_id);
        goto cleanup_delta;
    }
    fault = getenv("PLAYOS_STORE_FAULT_TEST");
    if (fault && strcmp(fault, "delta") == 0) {
        wk_log(ctx, "delta skip app=%s store=%s reason=simulated_delta_failure",
               app_id, store_id);
        goto cleanup_delta;
    }
    if (wk_join(games_root, sizeof(games_root), ctx->data_dir, "games") != 0 ||
        wk_mkdir_p(games_root, 0755) != 0)
        goto cleanup_delta;
    snprintf(game_dir, sizeof(game_dir), "%s/games/%s", ctx->data_dir, app_id);
    snprintf(new_dir, sizeof(new_dir), "%s/games/%s.new", ctx->data_dir, app_id);
    snprintf(old_dir, sizeof(old_dir), "%s/games/%s.old", ctx->data_dir, app_id);
    wk_rm_rf(new_dir);
    wk_emit(ctx, "install_progress", store_id, app_id, 50, "", "");
    verr[0] = vdetail[0] = '\0';
    if (playos_verify_delta_apply(delta_path, game_dir, new_dir, platform_key,
                                  WK_PLATFORM_API, WK_ARCH, app_id,
                                  installed_version, item->version,
                                  item->sha256, installed_sha, &dinfo,
                                  verr, sizeof(verr), vdetail,
                                  sizeof(vdetail)) != 0) {
        wk_log(ctx, "delta skip app=%s store=%s reason=apply_failed (%s)",
               app_id, store_id, verr);
        wk_rm_rf(new_dir);
        goto cleanup_delta;
    }
    {
        int old_moved = 0;
        if (wk_path_exists(game_dir)) {
            if (wk_rm_rf(old_dir) != 0 ||
                rename(game_dir, old_dir) != 0) {
                wk_rm_rf(new_dir);
                goto cleanup_delta;
            }
            old_moved = 1;
        }
        if (fault && strcmp(fault, "swap") == 0) {
            if (old_moved) {
                rename(old_dir, game_dir);
                wk_rm_rf(old_dir);
            }
            wk_rm_rf(new_dir);
            goto cleanup_delta;
        }
        if (rename(new_dir, game_dir) != 0) {
            if (old_moved) {
                rename(old_dir, game_dir);
                wk_rm_rf(old_dir);
            }
            wk_rm_rf(new_dir);
            goto cleanup_delta;
        }
        if (wk_write_entitlement(ctx, app_id, store_id, item->sha256,
                                 entkey) != 0) {
            wk_rm_rf(game_dir);
            if (old_moved) {
                rename(old_dir, game_dir);
                wk_rm_rf(old_dir);
            }
            goto cleanup_delta;
        }
    }
    unlink(delta_path);
    wk_emit(ctx, "install_progress", store_id, app_id, 100, "", "");
    wk_log(ctx, "update delta app=%s store=%s from=%s version=%s",
           app_id, store_id, installed_version, item->version);
    rc = 1;
    goto out;

cleanup_delta:
    if (delta_path[0])
        unlink(delta_path);
    if (new_dir[0])
        wk_rm_rf(new_dir);
out:
    playos_verify_delta_index_free(&idx);
    return rc;
}

static int wk_cmd_install_update(struct worker_ctx *ctx,
                                 const char *store_id_arg,
                                 const char *app_id, int is_update)
{
    struct store_source store;
    struct playos_verify_catalog cat;
    const struct playos_verify_catalog_item *item = NULL;
    struct playos_verify_gpk info;
    unsigned char platform_key[32];
    unsigned char entkey[32];
    char store_id[PLAYOS_VERIFY_ID_MAX] = {0};
    char err_code[64] = {0}, detail[256] = {0};
    char derr[256];
    char verr[64], vdetail[256];
    char tmp[WK_PATH_MAX], dir[WK_PATH_MAX];
    char pkg_path[WK_PATH_MAX], game_dir[WK_PATH_MAX];
    char new_dir[WK_PATH_MAX], old_dir[WK_PATH_MAX], ent_path[WK_PATH_MAX];
    char filename[256];
    char *ent_raw = NULL;
    size_t ent_len = 0;
    uint64_t avail = 0;
    size_t i;
    int rc;
    int old_moved = 0;
    int game_installed = 0;
    int installed_ver_ok = 0;
    char installed_ver[PLAYOS_VERIFY_VERSION_MAX] = {0};
    char ent_sha[PLAYOS_VERIFY_SHA256_MAX] = {0};
    const char *fault;

    memset(&cat, 0, sizeof(cat));
    if (!app_id || !playos_verify_safe_id(app_id))
        return wk_fail(ctx, store_id_arg, app_id, "install_failed",
                       "invalid app id");

    if (is_update) {
        struct playos_verify_json *dom = NULL;
        const struct playos_verify_json *v;
        char jerr[128];

        snprintf(ent_path, sizeof(ent_path), "%s/entitlements/%s.json",
                 ctx->data_dir, app_id);
        if (wk_read_file(ent_path, 4096, &ent_raw, &ent_len) != 0)
            return wk_fail(ctx, "", app_id, "not_entitled",
                           "entitlement record missing");
        if (playos_verify_json_parse(ent_raw, ent_len, &dom, jerr,
                                     sizeof(jerr)) != 0) {
            free(ent_raw);
            return wk_fail(ctx, "", app_id, "not_entitled",
                           "entitlement record corrupt");
        }
        v = dom ? playos_verify_json_get(dom, "store_id") : NULL;
        if (!v || v->type != PLAYOS_VERIFY_JSON_STRING ||
            !playos_verify_safe_id(v->string)) {
            playos_verify_json_free(dom);
            free(ent_raw);
            return wk_fail(ctx, "", app_id, "not_entitled",
                           "entitlement store_id invalid");
        }
        snprintf(store_id, sizeof(store_id), "%s", v->string);
        playos_verify_json_free(dom);
        if (wk_key_load(ctx, entkey, 0) != 0) {
            free(ent_raw);
            return wk_fail(ctx, store_id, app_id, "not_entitled",
                           "entitlement key unavailable");
        }
        if (playos_verify_entitlement_check(ent_raw, ent_len, app_id,
                                            store_id, entkey, ent_sha,
                                            sizeof(ent_sha),
                                            verr, sizeof(verr),
                                            vdetail, sizeof(vdetail)) != 0) {
            free(ent_raw);
            return wk_fail(ctx, store_id, app_id, "not_entitled",
                           "entitlement record invalid");
        }
        free(ent_raw);
        if (wk_read_installed_version(ctx, app_id, installed_ver,
                                      sizeof(installed_ver)) == 0)
            installed_ver_ok = 1;
    } else {
        if (!store_id_arg || !playos_verify_safe_id(store_id_arg))
            return wk_fail(ctx, store_id_arg, app_id, "install_failed",
                           "invalid store id");
        snprintf(store_id, sizeof(store_id), "%s", store_id_arg);
    }

    rc = wk_lookup_store(ctx, store_id, &store);
    if (rc != 0)
        return wk_fail(ctx, store_id, app_id, "install_failed",
                       rc == 1 ? "store not configured"
                               : "invalid stores.json");

    if (wk_fetch_catalog(ctx, &store, &cat, err_code, sizeof(err_code),
                         detail, sizeof(detail)) != 0)
        return wk_fail(ctx, store_id, app_id, err_code, detail);

    for (i = 0; i < cat.item_count; i++) {
        if (strcmp(cat.items[i].app_id, app_id) != 0)
            continue;
        if (!item || wk_version_cmp(cat.items[i].version, item->version) > 0)
            item = &cat.items[i];
    }
    if (!item) {
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "install_failed",
                       "item not found in catalog");
    }
    if (strcmp(item->type, "game") != 0) {
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "install_failed",
                       "unsupported catalog item type");
    }
    if (item->min_api > WK_PLATFORM_API) {
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "api_too_new",
                       "catalog item requires a newer PlayOS");
    }
    if (item->size == 0) {
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "install_failed",
                       "invalid package size");
    }
    if (item->size > WK_MAX_PACKAGE_BYTES) {
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "insufficient_space",
                       "package exceeds size limit");
    }
    if (playos_verify_pubkey_parse(PLAYOS_VERIFY_DEV_PUBKEY_HEX,
                                   platform_key) != 0) {
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "install_failed",
                       "platform key unavailable");
    }
    if (is_update && installed_ver_ok) {
        int dr = wk_try_delta_update(ctx, &store, item, store_id, app_id,
                                     installed_ver, ent_sha, platform_key,
                                     entkey, detail, sizeof(detail));
        if (dr == 1) {
            playos_verify_catalog_free(&cat);
            return wk_success(ctx, store_id, app_id);
        }
    }
    if (wk_free_space(ctx->data_dir, &avail) != 0 ||
        avail < WK_FREE_MARGIN || item->size > avail - WK_FREE_MARGIN) {
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "insufficient_space",
                       "not enough free space for download");
    }

    /* Staged filename: <app_id>-<version>.gpk (version checked for safety). */
    {
        const char *v = item->version;
        size_t k, vlen = strlen(v);
        int okv = (vlen > 0 && vlen <= 64);
        for (k = 0; okv && k < vlen; k++) {
            unsigned char c = (unsigned char)v[k];
            if (!((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
                  (c >= '0' && c <= '9') ||
                  (k > 0 && (c == '.' || c == '_' || c == '+' || c == '-'))))
                okv = 0;
        }
        if (!okv) {
            playos_verify_catalog_free(&cat);
            return wk_fail(ctx, store_id, app_id, "install_failed",
                           "unsafe catalog version");
        }
        snprintf(filename, sizeof(filename), "%s-%s.gpk", app_id, v);
    }
    if (wk_join(dir, sizeof(dir), ctx->data_dir, "downloads") != 0 ||
        wk_mkdir_p(dir, 0755) != 0) {
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "install_failed",
                       "cannot create downloads directory");
    }
    if (wk_join(pkg_path, sizeof(pkg_path), dir, filename) != 0 ||
        snprintf(tmp, sizeof(tmp), "%s.tmp", pkg_path) < 0) {
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "install_failed", "path error");
    }
    {
        struct progress_ctx pc;
        pc.ctx = ctx;
        pc.store_id = store_id;
        pc.app_id = app_id;
        derr[0] = '\0';
        if (wk_http_download(item->url, ctx->allow_http, tmp, item->size,
                             WK_MAX_PACKAGE_BYTES, download_progress_cb,
                             &pc, derr, sizeof(derr)) != 0) {
            playos_verify_catalog_free(&cat);
            unlink(tmp);
            return wk_fail(ctx, store_id, app_id, "catalog_fetch_failed",
                           derr);
        }
    }
    if (rename(tmp, pkg_path) != 0) {
        playos_verify_catalog_free(&cat);
        unlink(tmp);
        return wk_fail(ctx, store_id, app_id, "install_failed",
                       "cannot stage package");
    }

    memset(&info, 0, sizeof(info));
    verr[0] = vdetail[0] = '\0';
    if (playos_verify_gpk(pkg_path, platform_key, WK_PLATFORM_API, WK_ARCH,
                          &info, verr, sizeof(verr),
                          vdetail, sizeof(vdetail)) != 0) {
        const char *mapped = wk_map_pkg_error(verr);
        char msg[256];
        snprintf(msg, sizeof(msg), "%s", vdetail[0] ? vdetail : verr);
        unlink(pkg_path);
        playos_verify_gpk_free(&info);
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, mapped, msg);
    }
    if (strcmp(info.sha256, item->sha256) != 0 ||
        info.package_size != item->size ||
        strcmp(info.app_id, item->app_id) != 0 ||
        strcmp(info.version, item->version) != 0) {
        unlink(pkg_path);
        playos_verify_gpk_free(&info);
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "package_hash_mismatch",
                       "package does not match catalog item");
    }

    if (wk_free_space(ctx->data_dir, &avail) != 0 ||
        avail < WK_FREE_MARGIN ||
        info.payload_size > avail - WK_FREE_MARGIN ||
        item->size > avail - WK_FREE_MARGIN - info.payload_size) {
        unlink(pkg_path);
        playos_verify_gpk_free(&info);
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "insufficient_space",
                       "not enough free space for install");
    }

    wk_emit(ctx, "install_progress", store_id, app_id, 50, "", "");

    if (wk_join(dir, sizeof(dir), ctx->data_dir, "games") != 0 ||
        wk_mkdir_p(dir, 0755) != 0) {
        unlink(pkg_path);
        playos_verify_gpk_free(&info);
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "install_failed",
                       "cannot create games directory");
    }
    snprintf(game_dir, sizeof(game_dir), "%s/games/%s", ctx->data_dir, app_id);
    snprintf(new_dir, sizeof(new_dir), "%s/games/%s.new", ctx->data_dir, app_id);
    snprintf(old_dir, sizeof(old_dir), "%s/games/%s.old", ctx->data_dir, app_id);
    wk_rm_rf(new_dir);

    verr[0] = vdetail[0] = '\0';
    if (playos_verify_gpk_extract(pkg_path, new_dir, platform_key,
                                  WK_PLATFORM_API, WK_ARCH, NULL,
                                  verr, sizeof(verr),
                                  vdetail, sizeof(vdetail)) != 0) {
        const char *mapped = wk_map_pkg_error(verr);
        char msg[256];
        snprintf(msg, sizeof(msg), "%s", vdetail[0] ? vdetail : verr);
        wk_rm_rf(new_dir);
        unlink(pkg_path);
        playos_verify_gpk_free(&info);
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, mapped, msg);
    }

    fault = getenv("PLAYOS_STORE_FAULT_TEST");

    if (wk_path_exists(game_dir)) {
        if (wk_rm_rf(old_dir) != 0 ||
            rename(game_dir, old_dir) != 0) {
            wk_rm_rf(new_dir);
            wk_rm_rf(game_dir);
            unlink(pkg_path);
            playos_verify_gpk_free(&info);
            playos_verify_catalog_free(&cat);
            return wk_fail(ctx, store_id, app_id, "install_failed",
                           "cannot move previous version aside");
        }
        old_moved = 1;
    }
    if (fault && strcmp(fault, "swap") == 0) {
        if (old_moved) {
            rename(old_dir, game_dir);
            wk_rm_rf(old_dir);
        }
        wk_rm_rf(new_dir);
        unlink(pkg_path);
        playos_verify_gpk_free(&info);
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "install_failed",
                       "simulated swap failure");
    }
    if (rename(new_dir, game_dir) != 0) {
        if (old_moved) {
            rename(old_dir, game_dir);
            wk_rm_rf(old_dir);
        }
        wk_rm_rf(new_dir);
        unlink(pkg_path);
        playos_verify_gpk_free(&info);
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "install_failed",
                       "cannot activate new version");
    }
    game_installed = 1;

    if (wk_key_load(ctx, entkey, 1) != 0 ||
        wk_write_entitlement(ctx, app_id, store_id, info.sha256, entkey) != 0) {
        /* Roll back the game swap if the entitlement cannot be recorded. */
        if (game_installed) {
            wk_rm_rf(game_dir);
            if (old_moved) {
                rename(old_dir, game_dir);
                wk_rm_rf(old_dir);
            }
        }
        unlink(pkg_path);
        playos_verify_gpk_free(&info);
        playos_verify_catalog_free(&cat);
        return wk_fail(ctx, store_id, app_id, "install_failed",
                       "cannot write entitlement record");
    }
    unlink(pkg_path);
    wk_emit(ctx, "install_progress", store_id, app_id, 100, "", "");
    if (is_update)
        wk_log(ctx, "update full app=%s store=%s version=%s",
               app_id, store_id, info.version);
    else
        wk_log(ctx, "installed app=%s store=%s version=%s",
               app_id, store_id, info.version);
    playos_verify_gpk_free(&info);
    playos_verify_catalog_free(&cat);
    return wk_success(ctx, store_id, app_id);
}

/* ── entry point ───────────────────────────────────────────────────── */

static void usage(FILE *f)
{
    fprintf(f,
            "usage: playos-store-worker [--data-dir DIR] [--allow-http] "
            "<command> [args]\n"
            "commands:\n"
            "  refresh-catalog <store_id>\n"
            "  install <store_id> <app_id>\n"
            "  update <app_id>\n"
            "  uninstall <app_id>\n");
}

int main(int argc, char **argv)
{
    struct worker_ctx ctx;
    const char *data_dir = "/data";
    const char *cmd = NULL;
    int allow_http_flag = 0;
    int i = 1;
    int rc = 2;
    const char *fd_env;
    char marker[WK_PATH_MAX];

    memset(&ctx, 0, sizeof(ctx));
    while (i < argc && argv[i][0] == '-') {
        if (strcmp(argv[i], "--data-dir") == 0) {
            if (i + 1 >= argc) {
                usage(stderr);
                return 2;
            }
            data_dir = argv[++i];
        } else if (strcmp(argv[i], "--allow-http") == 0) {
            allow_http_flag = 1;
        } else if (strcmp(argv[i], "--help") == 0 ||
                   strcmp(argv[i], "-h") == 0) {
            usage(stdout);
            return 0;
        } else {
            usage(stderr);
            return 2;
        }
        i++;
    }
    cmd = (i < argc) ? argv[i++] : NULL;
    ctx.data_dir = data_dir;
    ctx.event_fd = -1;
    fd_env = getenv("PLAYOS_STORE_EVENT_FD");
    if (fd_env && fd_env[0]) {
        char *end = NULL;
        long v = strtol(fd_env, &end, 10);
        if (end && *end == '\0' && v >= 0 && v <= 1024)
            ctx.event_fd = (int)v;
    }
    if (allow_http_flag ||
        (snprintf(marker, sizeof(marker),
                  "%s/config/allow-http-store", data_dir) > 0 &&
         access(marker, F_OK) == 0))
        ctx.allow_http = 1;

    if (curl_global_init(CURL_GLOBAL_DEFAULT) != 0) {
        wk_fail(&ctx, "", "", "install_failed", "curl init failed");
        return 1;
    }
    if (!cmd) {
        wk_fail(&ctx, "", "", "usage", "missing command");
        rc = 2;
    } else if (strcmp(cmd, "refresh-catalog") == 0) {
        if (i != argc - 1) {
            wk_fail(&ctx, "", "", "usage",
                    "refresh-catalog requires <store_id>");
            rc = 2;
        } else {
            rc = wk_cmd_refresh(&ctx, argv[i]);
        }
    } else if (strcmp(cmd, "install") == 0) {
        if (i != argc - 2) {
            wk_fail(&ctx, "", "", "usage",
                    "install requires <store_id> <app_id>");
            rc = 2;
        } else {
            rc = wk_cmd_install_update(&ctx, argv[i], argv[i + 1], 0);
        }
    } else if (strcmp(cmd, "update") == 0) {
        if (i != argc - 1) {
            wk_fail(&ctx, "", "", "usage", "update requires <app_id>");
            rc = 2;
        } else {
            rc = wk_cmd_install_update(&ctx, NULL, argv[i], 1);
        }
    } else if (strcmp(cmd, "uninstall") == 0) {
        if (i != argc - 1) {
            wk_fail(&ctx, "", "", "usage", "uninstall requires <app_id>");
            rc = 2;
        } else {
            rc = wk_cmd_uninstall(&ctx, argv[i]);
        }
    } else {
        wk_fail(&ctx, "", "", "usage", "unknown command");
        rc = 2;
    }
    curl_global_cleanup();
    return rc;
}

/*
 * http.c — bounded libcurl transport for playos-store-worker (Sprint 24)
 *
 * SPDX-License-Identifier: MIT
 */
#include "http.h"

#include <curl/curl.h>
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

#define WK_CONNECT_TIMEOUT 10L
#define WK_CATALOG_TIMEOUT 30L
#define WK_DOWNLOAD_TIMEOUT 1800L
#define WK_LOW_SPEED_LIMIT 1024L
#define WK_LOW_SPEED_TIME 30L

static int url_allowed(const char *url, int allow_http, char *err,
                       size_t err_size)
{
    if (!url) {
        snprintf(err, err_size, "missing URL");
        return -1;
    }
    if (strncmp(url, "https://", 8) == 0)
        return 0;
    if (allow_http && strncmp(url, "http://", 7) == 0)
        return 0;
    snprintf(err, err_size, "%s",
             allow_http ? "unsupported URL scheme" : "HTTPS is required");
    return -1;
}

static void configure_curl(CURL *curl, const char *url,
                           long connect_timeout, long timeout)
{
    curl_easy_setopt(curl, CURLOPT_URL, url);
    curl_easy_setopt(curl, CURLOPT_FOLLOWLOCATION, 1L);
    curl_easy_setopt(curl, CURLOPT_MAXREDIRS, 3L);
#if LIBCURL_VERSION_NUM >= 0x075500
    curl_easy_setopt(curl, CURLOPT_PROTOCOLS_STR, "http,https");
    curl_easy_setopt(curl, CURLOPT_REDIR_PROTOCOLS_STR, "http,https");
#else
    curl_easy_setopt(curl, CURLOPT_PROTOCOLS, CURLPROTO_HTTP | CURLPROTO_HTTPS);
    curl_easy_setopt(curl, CURLOPT_REDIR_PROTOCOLS, CURLPROTO_HTTP | CURLPROTO_HTTPS);
#endif
    curl_easy_setopt(curl, CURLOPT_CONNECTTIMEOUT, connect_timeout);
    curl_easy_setopt(curl, CURLOPT_TIMEOUT, timeout);
    curl_easy_setopt(curl, CURLOPT_LOW_SPEED_LIMIT, WK_LOW_SPEED_LIMIT);
    curl_easy_setopt(curl, CURLOPT_LOW_SPEED_TIME, WK_LOW_SPEED_TIME);
    curl_easy_setopt(curl, CURLOPT_SSL_VERIFYPEER, 1L);
    curl_easy_setopt(curl, CURLOPT_SSL_VERIFYHOST, 2L);
    curl_easy_setopt(curl, CURLOPT_NOSIGNAL, 1L);
    curl_easy_setopt(curl, CURLOPT_FAILONERROR, 1L);
    curl_easy_setopt(curl, CURLOPT_USERAGENT, "playos-store-worker/1");
    curl_easy_setopt(curl, CURLOPT_NOPROGRESS, 1L);
}

struct mem_sink {
    char  *buf;
    size_t len;
    size_t max;
    int    overflow;
};

static size_t mem_write_cb(char *ptr, size_t size, size_t nmemb, void *uc)
{
    struct mem_sink *sink = uc;
    size_t n = size * nmemb;
    char *nb;

    if (sink->overflow)
        return 0;
    if (n > sink->max - sink->len) {
        sink->overflow = 1;
        return 0;
    }
    nb = realloc(sink->buf, sink->len + n + 1);
    if (!nb) {
        sink->overflow = 1;
        return 0;
    }
    sink->buf = nb;
    memcpy(sink->buf + sink->len, ptr, n);
    sink->len += n;
    sink->buf[sink->len] = '\0';
    return n;
}

int wk_http_get_memory_ex(const char *url, int allow_http, size_t max_bytes,
                          long connect_timeout, long timeout,
                          char **out, size_t *out_len,
                          char *err, size_t err_size)
{
    CURL *curl;
    CURLcode rc;
    struct mem_sink sink;
    char detail[CURL_ERROR_SIZE];

    if (!out || !out_len) {
        snprintf(err, err_size, "invalid arguments");
        return -1;
    }
    *out = NULL;
    *out_len = 0;
    if (url_allowed(url, allow_http, err, err_size) != 0)
        return -1;
    memset(&sink, 0, sizeof(sink));
    sink.max = max_bytes;
    sink.buf = calloc(1, 1);
    if (!sink.buf) {
        snprintf(err, err_size, "out of memory");
        return -1;
    }
    detail[0] = '\0';
    curl = curl_easy_init();
    if (!curl) {
        free(sink.buf);
        snprintf(err, err_size, "curl init failed");
        return -1;
    }
    configure_curl(curl, url, connect_timeout, timeout);
    curl_easy_setopt(curl, CURLOPT_WRITEFUNCTION, mem_write_cb);
    curl_easy_setopt(curl, CURLOPT_WRITEDATA, &sink);
    curl_easy_setopt(curl, CURLOPT_ERRORBUFFER, detail);
    rc = curl_easy_perform(curl);
    curl_easy_cleanup(curl);
    if (rc != CURLE_OK) {
        if (sink.overflow)
            snprintf(err, err_size, "response exceeds size limit");
        else
            snprintf(err, err_size, "%s",
                     detail[0] ? detail : curl_easy_strerror(rc));
        free(sink.buf);
        return -1;
    }
    *out = sink.buf;
    *out_len = sink.len;
    return 0;
}

int wk_http_get_memory(const char *url, int allow_http, size_t max_bytes,
                       char **out, size_t *out_len,
                       char *err, size_t err_size)
{
    return wk_http_get_memory_ex(url, allow_http, max_bytes,
                                 WK_CONNECT_TIMEOUT, WK_CATALOG_TIMEOUT,
                                 out, out_len, err, err_size);
}

struct file_sink {
    int            fd;
    uint64_t       got;
    uint64_t       max;
    int            failed;
    wk_progress_fn progress;
    void          *uc;
    int            last_pct;
    uint64_t       last_emit_bytes;
};

static int calc_pct(uint64_t got, uint64_t total)
{
    if (total == 0)
        return 0;
    if (got >= total)
        return 100;
    return (int)((got * 100ULL) / total);
}

static size_t file_write_cb(char *ptr, size_t size, size_t nmemb, void *uc)
{
    struct file_sink *sink = uc;
    size_t n = size * nmemb;
    size_t done = 0;

    if (sink->failed)
        return 0;
    if (n > sink->max - sink->got) {
        sink->failed = 1;
        return 0;
    }
    while (done < n) {
        ssize_t w = write(sink->fd, ptr + done, n - done);
        if (w < 0) {
            if (errno == EINTR)
                continue;
            sink->failed = 1;
            return 0;
        }
        done += (size_t)w;
    }
    sink->got += n;
    if (sink->progress) {
        int pct = calc_pct(sink->got, sink->max);
        if (pct != sink->last_pct &&
            (pct == 100 || sink->got - sink->last_emit_bytes >= 131072 ||
             pct - sink->last_pct >= 2)) {
            sink->last_pct = pct;
            sink->last_emit_bytes = sink->got;
            sink->progress(sink->uc, sink->got, sink->max);
        }
    }
    return n;
}

int wk_http_download(const char *url, int allow_http, const char *dest,
                     uint64_t expected_size, uint64_t max_bytes,
                     wk_progress_fn progress, void *uc,
                     char *err, size_t err_size)
{
    CURL *curl;
    CURLcode rc;
    struct file_sink sink;
    char detail[CURL_ERROR_SIZE];
    int fd;

    if (url_allowed(url, allow_http, err, err_size) != 0)
        return -1;
    if (expected_size > max_bytes) {
        snprintf(err, err_size, "package exceeds size limit");
        return -1;
    }
    fd = open(dest, O_WRONLY | O_CREAT | O_TRUNC | O_CLOEXEC, 0600);
    if (fd < 0) {
        snprintf(err, err_size, "cannot create download file: %s",
                 strerror(errno));
        return -1;
    }
    memset(&sink, 0, sizeof(sink));
    sink.fd = fd;
    sink.max = expected_size ? expected_size : max_bytes;
    sink.progress = progress;
    sink.uc = uc;
    sink.last_pct = -1;
    if (progress)
        progress(uc, 0, sink.max);
    detail[0] = '\0';
    curl = curl_easy_init();
    if (!curl) {
        close(fd);
        unlink(dest);
        snprintf(err, err_size, "curl init failed");
        return -1;
    }
    configure_curl(curl, url, WK_CONNECT_TIMEOUT, WK_DOWNLOAD_TIMEOUT);
    curl_easy_setopt(curl, CURLOPT_WRITEFUNCTION, file_write_cb);
    curl_easy_setopt(curl, CURLOPT_WRITEDATA, &sink);
    curl_easy_setopt(curl, CURLOPT_ERRORBUFFER, detail);
    rc = curl_easy_perform(curl);
    curl_easy_cleanup(curl);
    if (fsync(fd) != 0)
        sink.failed = 1;
    if (close(fd) != 0)
        sink.failed = 1;
    if (rc != CURLE_OK || sink.failed) {
        unlink(dest);
        if (sink.failed)
            snprintf(err, err_size, "%s",
                     sink.got > sink.max ? "package exceeds expected size"
                                         : "download write failed");
        else
            snprintf(err, err_size, "%s",
                     detail[0] ? detail : curl_easy_strerror(rc));
        return -1;
    }
    if (expected_size && sink.got != expected_size) {
        unlink(dest);
        snprintf(err, err_size, "size mismatch: expected %llu, got %llu",
                 (unsigned long long)expected_size,
                 (unsigned long long)sink.got);
        return -1;
    }
    return 0;
}

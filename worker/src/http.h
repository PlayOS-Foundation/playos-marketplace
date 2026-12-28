/*
 * http.h — bounded libcurl transport for playos-store-worker (Sprint 24)
 *
 * SPDX-License-Identifier: MIT
 */
#ifndef PLAYOS_STORE_WORKER_HTTP_H
#define PLAYOS_STORE_WORKER_HTTP_H

#include <stddef.h>
#include <stdint.h>

typedef void (*wk_progress_fn)(void *uc, uint64_t got, uint64_t total);

/* Fetch a URL into a malloc'd buffer bounded by max_bytes. Returns 0 on
 * success, -1 on failure (err receives a short detail). */
int wk_http_get_memory(const char *url, int allow_http, size_t max_bytes,
                       char **out, size_t *out_len,
                       char *err, size_t err_size);

/* Same as wk_http_get_memory with explicit connect/overall timeouts (seconds). */
int wk_http_get_memory_ex(const char *url, int allow_http, size_t max_bytes,
                          long connect_timeout, long timeout,
                          char **out, size_t *out_len,
                          char *err, size_t err_size);

/* Download a URL to dest (streaming, bounded). Returns 0 on success. */
int wk_http_download(const char *url, int allow_http, const char *dest,
                     uint64_t expected_size, uint64_t max_bytes,
                     wk_progress_fn progress, void *uc,
                     char *err, size_t err_size);

#endif

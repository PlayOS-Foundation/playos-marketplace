/*
 * icon.h — bounded PNG/JPEG header validation for the store worker.
 *
 * SPDX-License-Identifier: MIT
 */
#ifndef PLAYOS_STORE_WORKER_ICON_H
#define PLAYOS_STORE_WORKER_ICON_H

#include <stddef.h>

/* Returns 0 when data is a PNG or JPEG image with width/height in 16..1024. */
int wk_icon_validate(const unsigned char *data, size_t len,
                     unsigned *width, unsigned *height);

#endif /* PLAYOS_STORE_WORKER_ICON_H */

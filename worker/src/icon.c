/*
 * icon.c — bounded PNG/JPEG header validation for the store worker (S121).
 *
 * Only container headers are inspected; pixels are never decoded here.
 *
 * SPDX-License-Identifier: MIT
 */
#include "icon.h"

#include <stdint.h>
#include <string.h>

static unsigned
be16(const unsigned char *p)
{
    return ((unsigned)p[0] << 8) | p[1];
}

static uint32_t
be32(const unsigned char *p)
{
    return ((uint32_t)p[0] << 24) | ((uint32_t)p[1] << 16) |
           ((uint32_t)p[2] << 8) | p[3];
}

static int
dims_ok(unsigned w, unsigned h)
{
    return w >= 16u && w <= 1024u && h >= 16u && h <= 1024u;
}

static int
validate_png(const unsigned char *d, size_t len, unsigned *w, unsigned *h)
{
    static const unsigned char sig[8] = {
        0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'
    };
    unsigned width, height;

    if (len < 29 || memcmp(d, sig, sizeof(sig)) != 0)
        return -1;
    if (be32(d + 8) != 13 || memcmp(d + 12, "IHDR", 4) != 0)
        return -1;
    width = (unsigned)be32(d + 16);
    height = (unsigned)be32(d + 20);
    if (!dims_ok(width, height))
        return -1;
    if (w) *w = width;
    if (h) *h = height;
    return 0;
}

static int
is_sof(unsigned marker)
{
    switch (marker) {
    case 0xc0: case 0xc1: case 0xc2: case 0xc3:
    case 0xc5: case 0xc6: case 0xc7:
    case 0xc9: case 0xca: case 0xcb:
    case 0xcd: case 0xce: case 0xcf:
        return 1;
    default:
        return 0;
    }
}

static int
validate_jpeg(const unsigned char *d, size_t len, unsigned *w, unsigned *h)
{
    size_t pos = 2;

    if (len < 4 || d[0] != 0xff || d[1] != 0xd8)
        return -1;
    while (pos + 1 < len) {
        unsigned marker;
        unsigned seg;
        unsigned width, height;

        if (d[pos] != 0xff) {
            pos++;
            continue;
        }
        while (pos < len && d[pos] == 0xff)
            pos++;
        if (pos >= len)
            return -1;
        marker = d[pos++];
        if (marker == 0xd8 || marker == 0xd9 || marker == 0x01 ||
            (marker >= 0xd0 && marker <= 0xd7))
            continue;
        if (marker == 0xda)
            return -1;
        if (pos + 2 > len)
            return -1;
        seg = be16(d + pos);
        if (seg < 2 || pos + seg > len)
            return -1;
        if (is_sof(marker)) {
            if (seg < 7)
                return -1;
            height = be16(d + pos + 3);
            width = be16(d + pos + 5);
            if (!dims_ok(width, height))
                return -1;
            if (w) *w = width;
            if (h) *h = height;
            return 0;
        }
        pos += seg;
    }
    return -1;
}

int
wk_icon_validate(const unsigned char *data, size_t len,
                 unsigned *width, unsigned *height)
{
    if (!data || len < 4)
        return -1;
    if (len >= 8 && data[0] == 0x89 && data[1] == 'P')
        return validate_png(data, len, width, height);
    if (data[0] == 0xff && data[1] == 0xd8)
        return validate_jpeg(data, len, width, height);
    return -1;
}

/*
 * test_worker.c — host tests for playos-store-worker (Sprint 24)
 *
 * Spawns a tiny local HTTP server on 127.0.0.1:18724 and exercises the
 * worker binary end to end against fixture packages/catalogs.
 *
 * SPDX-License-Identifier: MIT
 */
#include <arpa/inet.h>
#include <errno.h>
#include <fcntl.h>
#include <netinet/in.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/types.h>
#include <sys/wait.h>
#include <unistd.h>

#include "icon.h"

#ifndef PLAYOS_WORKER_BIN
#define PLAYOS_WORKER_BIN "playos-store-worker"
#endif
#ifndef WORKER_FIXTURE_DIR
#define WORKER_FIXTURE_DIR "tests/fixtures"
#endif

#define TEST_PORT 18724

static int failures;

#define CHECK(cond, msg) do { \
    if (!(cond)) { \
        fprintf(stderr, "FAIL: %s (%s:%d)\n", msg, __FILE__, __LINE__); \
        failures++; \
    } \
} while (0)

static char g_base[256];
static char g_data[512];
static char g_www[512];
static pid_t g_server = -1;

/* ── helpers ───────────────────────────────────────────────────────── */

static int copy_file(const char *src, const char *dst, mode_t mode)
{
    FILE *in = fopen(src, "rb");
    FILE *out;
    char buf[4096];
    size_t n;

    if (!in)
        return -1;
    out = fopen(dst, "wb");
    if (!out) {
        fclose(in);
        return -1;
    }
    while ((n = fread(buf, 1, sizeof(buf), in)) > 0) {
        if (fwrite(buf, 1, n, out) != n) {
            fclose(in);
            fclose(out);
            return -1;
        }
    }
    fclose(in);
    fclose(out);
    chmod(dst, mode);
    return 0;
}

static void fixture_to(const char *name, const char *dst, mode_t mode)
{
    char src[1200];
    snprintf(src, sizeof(src), "%s/%s", WORKER_FIXTURE_DIR, name);
    if (copy_file(src, dst, mode) != 0)
        fprintf(stderr, "copy failed: %s -> %s\n", src, dst);
}

static int file_exists(const char *path)
{
    struct stat st;
    return lstat(path, &st) == 0;
}

static char *read_text(const char *path, char *buf, size_t sz)
{
    FILE *f = fopen(path, "rb");
    size_t n;
    if (!f)
        return NULL;
    n = fread(buf, 1, sz - 1, f);
    fclose(f);
    buf[n] = '\0';
    return buf;
}

static int dir_has_files(const char *path, const char *ext)
{
    /* Returns 1 if any regular file (optionally matching suffix) exists. */
    char cmd[2048], line[512];
    FILE *p;
    int found = 0;
    snprintf(cmd, sizeof(cmd), "ls -1 '%s' 2>/dev/null", path);
    p = popen(cmd, "r");
    if (!p)
        return 0;
    while (fgets(line, sizeof(line), p)) {
        size_t l = strlen(line);
        while (l && (line[l - 1] == '\n' || line[l - 1] == '\r'))
            line[--l] = '\0';
        if (!line[0])
            continue;
        if (!ext || (l >= strlen(ext) &&
                     strcmp(line + l - strlen(ext), ext) == 0))
            found = 1;
    }
    pclose(p);
    return found;
}

/* ── tiny HTTP server ──────────────────────────────────────────────── */

static void serve_request(int cfd)
{
    char req[2048];
    ssize_t n;
    char method[16], path[512];
    char full[1024];
    int fd;
    struct stat st;
    char hdr[256];
    char buf[4096];
    ssize_t r;

    n = read(cfd, req, sizeof(req) - 1);
    if (n <= 0)
        return;
    req[n] = '\0';
    if (sscanf(req, "%15s %511s", method, path) != 2) {
        const char *bad = "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n";
        (void)write(cfd, bad, strlen(bad));
        return;
    }
    if (strstr(path, "..")) {
        const char *bad = "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n";
        (void)write(cfd, bad, strlen(bad));
        return;
    }
    snprintf(full, sizeof(full), "%s%s", g_www, path);
    fd = open(full, O_RDONLY);
    if (fd < 0 || fstat(fd, &st) != 0) {
        const char *nf = "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n";
        if (fd >= 0)
            close(fd);
        (void)write(cfd, nf, strlen(nf));
        return;
    }
    snprintf(hdr, sizeof(hdr),
             "HTTP/1.1 200 OK\r\nContent-Type: application/octet-stream\r\n"
             "Content-Length: %lld\r\nConnection: close\r\n\r\n",
             (long long)st.st_size);
    (void)write(cfd, hdr, strlen(hdr));
    while ((r = read(fd, buf, sizeof(buf))) > 0)
        (void)write(cfd, buf, (size_t)r);
    close(fd);
}

static int start_server(void)
{
    int s, opt = 1;
    struct sockaddr_in addr;
    pid_t pid;

    s = socket(AF_INET, SOCK_STREAM, 0);
    if (s < 0)
        return -1;
    setsockopt(s, SOL_SOCKET, SO_REUSEADDR, &opt, sizeof(opt));
    memset(&addr, 0, sizeof(addr));
    addr.sin_family = AF_INET;
    addr.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
    addr.sin_port = htons(TEST_PORT);
    if (bind(s, (struct sockaddr *)&addr, sizeof(addr)) != 0 ||
        listen(s, 8) != 0) {
        close(s);
        return -1;
    }
    pid = fork();
    if (pid < 0) {
        close(s);
        return -1;
    }
    if (pid == 0) {
        for (;;) {
            int c = accept(s, NULL, NULL);
            if (c < 0) {
                if (errno == EINTR)
                    continue;
                _exit(0);
            }
            serve_request(c);
            close(c);
        }
    }
    close(s);
    g_server = pid;
    usleep(100000);
    return 0;
}

static void stop_server(void)
{
    if (g_server > 0) {
        kill(g_server, SIGTERM);
        waitpid(g_server, NULL, 0);
        g_server = -1;
    }
}

static void set_catalog(const char *fixture)
{
    char dst[600];
    snprintf(dst, sizeof(dst), "%s/catalog.json", g_www);
    fixture_to(fixture, dst, 0644);
}

static void set_delta_catalog(const char *fixture)
{
    char dir[600], dst[600];
    snprintf(dir, sizeof(dir), "%s/delta", g_www);
    mkdir(dir, 0755);
    snprintf(dst, sizeof(dst), "%s/delta/catalog.json", g_www);
    fixture_to(fixture, dst, 0644);
}

/* ── worker invocation ─────────────────────────────────────────────── */

static int run_worker(int allow_http, const char *fault,
                      char *const wargs[], char *events, size_t events_sz)
{
    int pfd[2];
    pid_t pid;
    int status = 0;
    size_t total = 0;
    char fdstr[32];
    ssize_t r;

    if (events && events_sz)
        events[0] = '\0';
    if (pipe(pfd) != 0)
        return -1;
    pid = fork();
    if (pid < 0) {
        close(pfd[0]);
        close(pfd[1]);
        return -1;
    }
    if (pid == 0) {
        char *argv[24];
        int argc = 0;
        int i;

        close(pfd[0]);
        snprintf(fdstr, sizeof(fdstr), "%d", pfd[1]);
        setenv("PLAYOS_STORE_EVENT_FD", fdstr, 1);
        if (fault)
            setenv("PLAYOS_STORE_FAULT_TEST", fault, 1);
        else
            unsetenv("PLAYOS_STORE_FAULT_TEST");
        argv[argc++] = (char *)PLAYOS_WORKER_BIN;
        argv[argc++] = (char *)"--data-dir";
        argv[argc++] = g_data;
        if (allow_http)
            argv[argc++] = (char *)"--allow-http";
        for (i = 0; wargs[i] && argc < 22; i++)
            argv[argc++] = wargs[i];
        argv[argc] = NULL;
        execv(PLAYOS_WORKER_BIN, argv);
        _exit(127);
    }
    close(pfd[1]);
    while ((r = read(pfd[0], (events && total + 1 < events_sz)
                                     ? events + total : NULL,
                     (events && total + 1 < events_sz)
                         ? events_sz - 1 - total : 0)) > 0) {
        if (!events)
            break;
        total += (size_t)r;
    }
    close(pfd[0]);
    waitpid(pid, &status, 0);
    if (events && events_sz) {
        events[total] = '\0';
    }
    return WIFEXITED(status) ? WEXITSTATUS(status) : -1;
}

static int has_event(const char *events, const char *name)
{
    char needle[128];
    snprintf(needle, sizeof(needle), "\"event\":\"%s\"", name);
    return strstr(events, needle) != NULL;
}

static int has_error(const char *events, const char *code)
{
    char needle[128];
    snprintf(needle, sizeof(needle), "\"error\":\"%s\"", code);
    return strstr(events, needle) != NULL;
}

static int terminal_ok(const char *events)
{
    const char *last_c = NULL, *last_e = NULL, *p;
    for (p = events; (p = strstr(p, "\"event\":\"")) != NULL; p++) {
        if (strncmp(p, "\"event\":\"complete\"", 18) == 0)
            last_c = p;
        if (strncmp(p, "\"event\":\"error\"", 15) == 0)
            last_e = p;
    }
    if (last_c && last_e)
        return last_c > last_e;
    return last_c != NULL;
}

static int last_event_is_error(const char *events, const char *code)
{
    const char *err = strrchr(events, '\n');
    (void)err;
    /* error terminal: has error event and no complete event */
    return has_error(events, code) && !has_event(events, "complete");
}

/* ── test steps ────────────────────────────────────────────────────── */

static void test_refresh(void)
{
    char *args[] = {"refresh-catalog", "worker-store", NULL};
    char ev[32768];
    char path[600];
    char buf[4096];
    struct stat st;
    int rc;

    set_catalog("catalog-v1.json");

    /* HTTPS is required unless the dev flag/marker is present. */
    rc = run_worker(0, NULL, args, ev, sizeof(ev));
    CHECK(rc != 0, "http refused without --allow-http");
    CHECK(last_event_is_error(ev, "catalog_fetch_failed"),
          "http refusal error catalog_fetch_failed");

    rc = run_worker(1, NULL, args, ev, sizeof(ev));
    CHECK(rc == 0, "refresh-catalog ok");
    CHECK(has_event(ev, "catalog_ready"), "catalog_ready event");
    CHECK(terminal_ok(ev) && has_event(ev, "complete"), "refresh terminal complete");

    snprintf(path, sizeof(path), "%s/stores/worker-store/catalog.json", g_data);
    CHECK(file_exists(path), "verified catalog cache written");
    snprintf(path, sizeof(path), "%s/stores", g_data);
    CHECK(stat(path, &st) == 0 && (st.st_mode & 0777) == 0700,
          "stores dir mode 0700");
    snprintf(path, sizeof(path), "%s/stores/worker-store/catalog.json", g_data);
    CHECK(stat(path, &st) == 0 && (st.st_mode & 0777) == 0600,
          "catalog cache mode 0600");
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "\"store_id\":\"worker-store\"") != NULL,
          "catalog cache content");

    /* Dev marker overrides the flag. */
    snprintf(path, sizeof(path), "%s/config/allow-http-store", g_data);
    {
        int fd = open(path, O_WRONLY | O_CREAT | O_TRUNC, 0644);
        if (fd >= 0) {
            (void)write(fd, "1\n", 2);
            close(fd);
        }
    }
    rc = run_worker(0, NULL, args, ev, sizeof(ev));
    CHECK(rc == 0 && has_event(ev, "complete"), "allow-http marker works");
    unlink(path);

    snprintf(path, sizeof(path), "%s/log/store-worker.log", g_data);
    CHECK(file_exists(path), "worker log written");
}

static void test_icons(void)
{
    char *args[] = {"refresh-catalog", "icon-store", NULL};
    char ev[32768];
    char path[800], buf[16384], cmd[1600];
    struct stat st;
    int rc;

    snprintf(cmd, sizeof(cmd), "mkdir -p '%s/stores/icon-store/icons/com.example.stale' "
             "'%s/stores/icon-store/icons/com.example.icon-png'", g_data, g_data);
    if (system(cmd) != 0)
        fprintf(stderr, "mkdir stale icon cache failed\n");
    snprintf(path, sizeof(path), "%s/stores/icon-store/icons/com.example.stale/9.9.9.png",
             g_data);
    {
        int fd = open(path, O_WRONLY | O_CREAT | O_TRUNC, 0600);
        if (fd >= 0) { (void)write(fd, "stale", 5); close(fd); }
    }
    snprintf(path, sizeof(path),
             "%s/stores/icon-store/icons/com.example.icon-png/0.9.0.png", g_data);
    {
        int fd = open(path, O_WRONLY | O_CREAT | O_TRUNC, 0600);
        if (fd >= 0) { (void)write(fd, "stale", 5); close(fd); }
    }

    set_catalog("catalog-icons.json");
    rc = run_worker(1, NULL, args, ev, sizeof(ev));
    CHECK(rc == 0, "icon refresh ok");
    CHECK(has_event(ev, "catalog_ready"), "icon refresh catalog_ready");
    CHECK(has_event(ev, "complete") && terminal_ok(ev),
          "icon refresh terminal complete");
    CHECK(!has_event(ev, "error"), "icon failures do not emit error");

    snprintf(path, sizeof(path),
             "%s/stores/icon-store/icons/com.example.icon-png/1.0.0.png", g_data);
    CHECK(stat(path, &st) == 0 && (st.st_mode & 0777) == 0600,
          "png icon cached 0600");
    snprintf(path, sizeof(path),
             "%s/stores/icon-store/icons/com.example.icon-jpg/1.0.0.png", g_data);
    CHECK(stat(path, &st) == 0 && (st.st_mode & 0777) == 0600,
          "jpeg icon cached 0600");
    snprintf(path, sizeof(path),
             "%s/stores/icon-store/icons/com.example.icon-png", g_data);
    CHECK(stat(path, &st) == 0 && (st.st_mode & 0777) == 0700,
          "icon app dir 0700");
    snprintf(path, sizeof(path),
             "%s/stores/icon-store/icons/com.example.icon-bad/1.0.0.png", g_data);
    CHECK(!file_exists(path), "malformed icon rejected");
    snprintf(path, sizeof(path),
             "%s/stores/icon-store/icons/com.example.icon-missing/1.0.0.png", g_data);
    CHECK(!file_exists(path), "404 icon skipped");
    snprintf(path, sizeof(path),
             "%s/stores/icon-store/icons/com.example.icon-big/1.0.0.png", g_data);
    CHECK(!file_exists(path), "oversized-dimension icon rejected");
    snprintf(path, sizeof(path),
             "%s/stores/icon-store/icons/com.example.stale", g_data);
    CHECK(!file_exists(path), "stale icon app pruned");
    snprintf(path, sizeof(path),
             "%s/stores/icon-store/icons/com.example.icon-png/0.9.0.png", g_data);
    CHECK(!file_exists(path), "stale icon version pruned");
    snprintf(path, sizeof(path), "%s/log/store-worker.log", g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "icons store=icon-store cached=2 failed=3 skipped=1") != NULL,
          "icon cache log summary");
}

static void test_install_update_rollback_uninstall(void)
{
    char *install_args[] = {"install", "worker-store",
                            "com.playos.s24-worker", NULL};
    char *update_args[] = {"update", "com.playos.s24-worker", NULL};
    char *uninstall_args[] = {"uninstall", "com.playos.s24-worker", NULL};
    char *large_args[] = {"install", "worker-store",
                          "com.playos.s24-large", NULL};
    char *tampered_args[] = {"install", "worker-store",
                             "com.playos.s24-tampered", NULL};
    char *badhash_args[] = {"install", "worker-store",
                            "com.playos.s24-badhash", NULL};
    char ev[32768];
    char path[600], buf[2048];
    struct stat st;
    int rc;
    int fd;

    set_catalog("catalog-v1.json");

    /* Install v1.0.0 */
    rc = run_worker(1, NULL, install_args, ev, sizeof(ev));
    CHECK(rc == 0, "install ok");
    CHECK(has_event(ev, "catalog_ready"), "install emits catalog_ready");
    CHECK(has_event(ev, "download_progress"), "install emits download_progress");
    CHECK(has_event(ev, "install_progress"), "install emits install_progress");
    CHECK(has_event(ev, "complete") && terminal_ok(ev), "install complete terminal");

    snprintf(path, sizeof(path), "%s/games/com.playos.s24-worker/manifest.json",
             g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "\"version\":\"1.0.0\"") != NULL,
          "installed manifest v1");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-worker/bin/game",
             g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL && strstr(buf, "v1") != NULL,
          "installed binary v1");
    CHECK(stat(path, &st) == 0 && (st.st_mode & 0777) == 0755,
          "installed executable 0755");
    snprintf(path, sizeof(path), "%s/downloads", g_data);
    CHECK(!dir_has_files(path, ".gpk") && !dir_has_files(path, ".tmp"),
          "no stale staged package");
    snprintf(path, sizeof(path), "%s/entitlements/com.playos.s24-worker.json",
             g_data);
    CHECK(file_exists(path), "entitlement written");
    CHECK(stat(path, &st) == 0 && (st.st_mode & 0777) == 0600,
          "entitlement record mode 0600");
    snprintf(path, sizeof(path), "%s/entitlements", g_data);
    CHECK(stat(path, &st) == 0 && (st.st_mode & 0777) == 0700,
          "entitlements dir mode 0700");
    snprintf(path, sizeof(path), "%s/entitlements/com.playos.s24-worker.json",
             g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "\"package_sha256\":\"feb5bcc67dafbc100c53bb24ead4ab6dbde5110303454c82a3e091bcfb2c3821\"") != NULL &&
              strstr(buf, "\"store_id\":\"worker-store\"") != NULL &&
              strstr(buf, "\"grant\":\"free\"") != NULL &&
              strstr(buf, "\"mac\":\"") != NULL,
          "entitlement record content");
    snprintf(path, sizeof(path), "%s/system/store-entitlement.key", g_data);
    CHECK(stat(path, &st) == 0 && st.st_size == 32 &&
              (st.st_mode & 0777) == 0600,
          "entitlement key 32 bytes 0600");

    /* Update to v1.1.0 */
    set_catalog("catalog-v2.json");
    rc = run_worker(1, NULL, update_args, ev, sizeof(ev));
    CHECK(rc == 0, "update ok");
    CHECK(has_event(ev, "complete") && terminal_ok(ev), "update complete terminal");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-worker/manifest.json",
             g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "\"version\":\"1.1.0\"") != NULL,
          "updated manifest v2");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-worker/bin/game",
             g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL && strstr(buf, "v2") != NULL,
          "updated binary v2");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-worker.old/manifest.json",
             g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "\"version\":\"1.0.0\"") != NULL,
          "previous version kept as .old");
    snprintf(path, sizeof(path), "%s/entitlements/com.playos.s24-worker.json",
             g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "\"package_sha256\":\"9dac7286326650dfec53ad77f8751f9490e8ac24c1b1e940d8deab16dff7fb4e\"") != NULL,
          "entitlement updated to v2 sha");

    /* Reset to v1, then test simulated swap failure rollback. */
    rc = run_worker(1, NULL, uninstall_args, ev, sizeof(ev));
    CHECK(rc == 0 && has_event(ev, "complete"), "uninstall for reset ok");
    set_catalog("catalog-v1.json");
    rc = run_worker(1, NULL, install_args, ev, sizeof(ev));
    CHECK(rc == 0, "reinstall v1 ok");
    set_catalog("catalog-v2.json");
    rc = run_worker(1, "swap", update_args, ev, sizeof(ev));
    CHECK(rc != 0, "simulated swap failure exits nonzero");
    CHECK(last_event_is_error(ev, "install_failed"), "swap failure install_failed");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-worker/manifest.json",
             g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "\"version\":\"1.0.0\"") != NULL,
          "rollback restored v1");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-worker.new", g_data);
    CHECK(!file_exists(path), "no .new after rollback");
    snprintf(path, sizeof(path), "%s/entitlements/com.playos.s24-worker.json",
             g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "\"package_sha256\":\"feb5bcc67dafbc100c53bb24ead4ab6dbde5110303454c82a3e091bcfb2c3821\"") != NULL,
          "entitlement unchanged after rollback");

    /* Saves survive uninstall. */
    snprintf(path, sizeof(path), "%s/profiles/u1/saves/com.playos.s24-worker",
             g_data);
    {
        char cmd[2048];
        snprintf(cmd, sizeof(cmd), "mkdir -p '%s'", path);
        if (system(cmd) != 0)
            fprintf(stderr, "mkdir saves failed\n");
    }
    snprintf(path, sizeof(path),
             "%s/profiles/u1/saves/com.playos.s24-worker/keep.sav", g_data);
    fd = open(path, O_WRONLY | O_CREAT | O_TRUNC, 0644);
    if (fd >= 0) {
        (void)write(fd, "save", 4);
        close(fd);
    }
    rc = run_worker(1, NULL, uninstall_args, ev, sizeof(ev));
    CHECK(rc == 0 && has_event(ev, "complete"), "uninstall ok");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-worker", g_data);
    CHECK(!file_exists(path), "game dir removed on uninstall");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-worker.old", g_data);
    CHECK(!file_exists(path), "old dir removed on uninstall");
    snprintf(path, sizeof(path), "%s/entitlements/com.playos.s24-worker.json",
             g_data);
    CHECK(!file_exists(path), "entitlement removed on uninstall");
    snprintf(path, sizeof(path),
             "%s/profiles/u1/saves/com.playos.s24-worker/keep.sav", g_data);
    CHECK(file_exists(path), "saves untouched on uninstall");

    /* Tampered package */
    set_catalog("catalog-v1.json");
    rc = run_worker(1, NULL, tampered_args, ev, sizeof(ev));
    CHECK(rc != 0, "tampered package rejected");
    CHECK(last_event_is_error(ev, "package_signature_invalid"),
          "tampered error package_signature_invalid");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-tampered", g_data);
    CHECK(!file_exists(path), "tampered package not installed");
    snprintf(path, sizeof(path), "%s/downloads", g_data);
    CHECK(!dir_has_files(path, ".gpk") && !dir_has_files(path, ".tmp"),
          "tampered download cleaned");
    snprintf(path, sizeof(path), "%s/entitlements/com.playos.s24-tampered.json",
             g_data);
    CHECK(!file_exists(path), "no entitlement for tampered package");

    /* Bad hash package (signed but per-file SHA mismatch) */
    rc = run_worker(1, NULL, badhash_args, ev, sizeof(ev));
    CHECK(rc != 0, "bad hash package rejected");
    CHECK(last_event_is_error(ev, "package_hash_mismatch"),
          "bad hash error package_hash_mismatch");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-badhash", g_data);
    CHECK(!file_exists(path), "bad hash package not installed");

    /* Insufficient space */
    rc = run_worker(1, NULL, large_args, ev, sizeof(ev));
    CHECK(rc != 0, "large package rejected");
    CHECK(last_event_is_error(ev, "insufficient_space"),
          "large package error insufficient_space");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-large", g_data);
    CHECK(!file_exists(path), "large package not installed");

    /* Update without entitlement */
    {
        char *upd_args[] = {"update", "com.playos.s24-fake", NULL};
        char gp[600];
        int f;
        snprintf(gp, sizeof(gp), "%s/games/com.playos.s24-fake", g_data);
        {
            char cmd[2048];
            snprintf(cmd, sizeof(cmd), "mkdir -p '%s'", gp);
            if (system(cmd) != 0)
                fprintf(stderr, "mkdir fake failed\n");
        }
        snprintf(gp, sizeof(gp), "%s/games/com.playos.s24-fake/manifest.json",
                 g_data);
        f = open(gp, O_WRONLY | O_CREAT | O_TRUNC, 0644);
        if (f >= 0) {
            (void)write(f, "{}", 2);
            close(f);
        }
        rc = run_worker(1, NULL, upd_args, ev, sizeof(ev));
        CHECK(rc != 0, "update without entitlement rejected");
        CHECK(last_event_is_error(ev, "not_entitled"),
              "update error not_entitled");
    }

    /* Unknown store */
    {
        char *bad_args[] = {"install", "no-such-store", "com.example.x", NULL};
        rc = run_worker(1, NULL, bad_args, ev, sizeof(ev));
        CHECK(rc != 0, "unknown store rejected");
        CHECK(last_event_is_error(ev, "install_failed"),
              "unknown store error install_failed");
    }
}

static void test_multi_version(void)
{
    char *install_args[] = {"install", "worker-store",
                            "com.playos.s24-worker", NULL};
    char *uninstall_args[] = {"uninstall", "com.playos.s24-worker", NULL};
    char ev[32768];
    char path[600], buf[2048];
    int rc;

    set_catalog("catalog-multi.json");
    rc = run_worker(1, NULL, install_args, ev, sizeof(ev));
    CHECK(rc == 0 && has_event(ev, "complete"),
          "multi-version catalog install ok");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-worker/manifest.json",
             g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "\"version\":\"1.1.0\"") != NULL,
          "multi-version catalog selects highest version");
    rc = run_worker(1, NULL, uninstall_args, ev, sizeof(ev));
    CHECK(rc == 0 && has_event(ev, "complete"), "multi-version uninstall ok");
}


static void test_delta_update(void)
{
    char *install_args[] = {"install", "delta-store", "com.playos.s24-delta", NULL};
    char *update_args[] = {"update", "com.playos.s24-delta", NULL};
    char *uninstall_args[] = {"uninstall", "com.playos.s24-delta", NULL};
    char ev[32768];
    char path[700], buf[32768];
    int rc;
    int fd;

    (void)run_worker(1, NULL, uninstall_args, ev, sizeof(ev));
    set_delta_catalog("delta-catalog-v1.json");
    rc = run_worker(1, NULL, install_args, ev, sizeof(ev));
    CHECK(rc == 0, "delta install v1 ok");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-delta/manifest.json", g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "\"version\":\"1.0.0\"") != NULL,
          "delta installed v1 manifest");

    set_delta_catalog("delta-catalog-v2.json");
    rc = run_worker(1, NULL, update_args, ev, sizeof(ev));
    CHECK(rc == 0, "delta update ok");
    CHECK(has_event(ev, "complete") && terminal_ok(ev), "delta update complete");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-delta/manifest.json", g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "\"version\":\"1.1.0\"") != NULL,
          "delta updated manifest v1.1.0");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-delta/bin/game", g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL && strstr(buf, "v2") != NULL,
          "delta updated binary v2");
    snprintf(path, sizeof(path), "%s/entitlements/com.playos.s24-delta.json", g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "\"package_sha256\":\"f859c86dbe13426c7dd3efe9ce598a4979b6239e6a875bf0357115195dcf705d\"") != NULL &&
              strstr(buf, "\"store_id\":\"delta-store\"") != NULL,
          "delta updated entitlement");
    snprintf(path, sizeof(path), "%s/log/store-worker.log", g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "update delta app=com.playos.s24-delta store=delta-store from=1.0.0 version=1.1.0") != NULL,
          "delta update log line");
    snprintf(path, sizeof(path), "%s/downloads", g_data);
    CHECK(!dir_has_files(path, ".gpd") && !dir_has_files(path, ".tmp"),
          "delta download cleaned");

    /* Base mismatch -> transparent full fallback. */
    (void)run_worker(1, NULL, uninstall_args, ev, sizeof(ev));
    set_delta_catalog("delta-catalog-v1.json");
    rc = run_worker(1, NULL, install_args, ev, sizeof(ev));
    CHECK(rc == 0, "delta fallback reinstall v1");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-delta/bin/game", g_data);
    fd = open(path, O_WRONLY | O_CREAT | O_TRUNC, 0644);
    if (fd >= 0) {
        (void)write(fd, "tampered", 8);
        close(fd);
    }
    set_delta_catalog("delta-catalog-v2.json");
    rc = run_worker(1, NULL, update_args, ev, sizeof(ev));
    CHECK(rc == 0, "base mismatch falls back to full");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-delta/manifest.json", g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "\"version\":\"1.1.0\"") != NULL,
          "fallback full updated manifest");
    snprintf(path, sizeof(path), "%s/log/store-worker.log", g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "update full app=com.playos.s24-delta store=delta-store") != NULL,
          "fallback full log line");

    /* Forced delta failure -> transparent full fallback. */
    (void)run_worker(1, NULL, uninstall_args, ev, sizeof(ev));
    set_delta_catalog("delta-catalog-v1.json");
    rc = run_worker(1, NULL, install_args, ev, sizeof(ev));
    CHECK(rc == 0, "forced-fallback reinstall v1");
    set_delta_catalog("delta-catalog-v2.json");
    rc = run_worker(1, "delta", update_args, ev, sizeof(ev));
    CHECK(rc == 0, "forced delta failure falls back to full");
    snprintf(path, sizeof(path), "%s/games/com.playos.s24-delta/manifest.json", g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "\"version\":\"1.1.0\"") != NULL,
          "forced-fallback updated manifest");
    snprintf(path, sizeof(path), "%s/log/store-worker.log", g_data);
    CHECK(read_text(path, buf, sizeof(buf)) != NULL &&
              strstr(buf, "simulated_delta_failure") != NULL &&
              strstr(buf, "update full app=com.playos.s24-delta store=delta-store") != NULL,
          "forced fallback log lines");
    (void)run_worker(1, NULL, uninstall_args, ev, sizeof(ev));
}

static void test_catalog_errors(void)
{
    char *args[] = {"refresh-catalog", "worker-store", NULL};
    char ev[32768];
    char path[600];
    int rc;

    set_catalog("catalog-badsig.json");
    rc = run_worker(1, NULL, args, ev, sizeof(ev));
    CHECK(rc != 0, "bad catalog signature rejected");
    CHECK(last_event_is_error(ev, "catalog_signature_invalid"),
          "catalog error catalog_signature_invalid");

    snprintf(path, sizeof(path), "%s/catalog.json", g_www);
    unlink(path);
    rc = run_worker(1, NULL, args, ev, sizeof(ev));
    CHECK(rc != 0, "offline catalog rejected");
    CHECK(last_event_is_error(ev, "catalog_fetch_failed"),
          "catalog fetch error catalog_fetch_failed");
}

int main(void)
{
    char buf[2048];

    snprintf(g_base, sizeof(g_base), "/tmp/playos-wk-test-XXXXXX");
    if (!mkdtemp(g_base)) {
        perror("mkdtemp");
        return 1;
    }
    snprintf(g_data, sizeof(g_data), "%s/data", g_base);
    snprintf(g_www, sizeof(g_www), "%s/www", g_base);
    snprintf(buf, sizeof(buf), "mkdir -p '%s/config' '%s/log' '%s'",
             g_data, g_data, g_www);
    if (system(buf) != 0) {
        fprintf(stderr, "setup mkdir failed\n");
        return 1;
    }
    snprintf(buf, sizeof(buf), "%s/config/stores.json", g_data);
    fixture_to("stores.json", buf, 0644);
    snprintf(buf, sizeof(buf), "%s/pkg-v1.gpk", g_www);
    fixture_to("pkg-v1.gpk", buf, 0644);
    snprintf(buf, sizeof(buf), "%s/pkg-v2.gpk", g_www);
    fixture_to("pkg-v2.gpk", buf, 0644);
    snprintf(buf, sizeof(buf), "%s/tampered.gpk", g_www);
    fixture_to("tampered.gpk", buf, 0644);
    snprintf(buf, sizeof(buf), "%s/badhash.gpk", g_www);
    fixture_to("badhash.gpk", buf, 0644);
    snprintf(buf, sizeof(buf), "%s/catalog-multi.json", g_www);
    fixture_to("catalog-multi.json", buf, 0644);
    snprintf(buf, sizeof(buf), "%s/icon-valid.png", g_www);
    fixture_to("icon-valid.png", buf, 0644);
    snprintf(buf, sizeof(buf), "%s/icon-valid.jpg", g_www);
    fixture_to("icon-valid.jpg", buf, 0644);
    snprintf(buf, sizeof(buf), "%s/icon-bad.png", g_www);
    fixture_to("icon-bad.png", buf, 0644);
    snprintf(buf, sizeof(buf), "%s/icon-big.png", g_www);
    fixture_to("icon-big.png", buf, 0644);
    snprintf(buf, sizeof(buf), "%s/delta-pkg-v1.gpk", g_www);
    fixture_to("delta-pkg-v1.gpk", buf, 0644);
    snprintf(buf, sizeof(buf), "%s/delta-pkg-v2.gpk", g_www);
    fixture_to("delta-pkg-v2.gpk", buf, 0644);
    snprintf(buf, sizeof(buf), "%s/delta-pkg.gpd", g_www);
    fixture_to("delta-pkg.gpd", buf, 0644);
    snprintf(buf, sizeof(buf), "mkdir -p '%s/delta'", g_www);
    if (system(buf) != 0) {
        fprintf(stderr, "setup delta dir failed\n");
        return 1;
    }
    snprintf(buf, sizeof(buf), "%s/delta/deltas.json", g_www);
    fixture_to("delta-deltas.json", buf, 0644);

    if (start_server() != 0) {
        fprintf(stderr, "cannot start test HTTP server on port %d\n",
                TEST_PORT);
        return 1;
    }

    test_refresh();
    test_icons();
    test_install_update_rollback_uninstall();
    test_delta_update();
    test_catalog_errors();
    test_multi_version();

    stop_server();
    snprintf(buf, sizeof(buf), "rm -rf '%s'", g_base);
    (void)system(buf);
    if (failures) {
        fprintf(stderr, "test_worker: %d failure(s)\n", failures);
        return 1;
    }
    printf("test_worker: OK\n");
    return 0;
}

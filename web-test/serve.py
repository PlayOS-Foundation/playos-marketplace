#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-only
"""Fixture server for the PlayOS Store portal browser/Lighthouse suites (Sprint 146).

Stdlib only. Serves ../web with same-origin fixture API endpoints so the
catalog, unsigned metadata and app detail render populated without a database
or marketplaced instance:

  /                              -> ../web/index.html
  /app.html, /app/<id>           -> ../web/app.html
  /assets/*                      -> ../web/assets/*
  /api/v1/marketplace/store      -> fixture store identity
  /api/v1/marketplace/catalog.json -> fixtures/catalog.json (ETag "cat-v1")
  /api/v1/marketplace/meta.json  -> fixtures/meta.json
  /api/v1/marketplace/featured.json -> fixtures/featured.json
  /api/v1/marketplace/apps/<id>  -> fixtures/app-detail.json (app00) or a minimal view
  /auth/session                  -> signed-in fixture session

Usage: python3 serve.py [port]   (default 8142; PORT env override)
"""
import json
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import urlsplit

HERE = Path(__file__).resolve().parent
WEB = (HERE / ".." / "web").resolve()
FIXTURES = HERE / "fixtures"

CONTENT_TYPES = {
    ".html": "text/html; charset=utf-8",
    ".css": "text/css; charset=utf-8",
    ".js": "text/javascript; charset=utf-8",
    ".json": "application/json",
    ".svg": "image/svg+xml",
    ".png": "image/png",
    ".woff2": "font/woff2",
    ".ttf": "font/ttf",
    ".txt": "text/plain; charset=utf-8",
}


def load_fixtures():
    catalog = json.loads((FIXTURES / "catalog.json").read_text())
    meta = json.loads((FIXTURES / "meta.json").read_text())
    detail = json.loads((FIXTURES / "app-detail.json").read_text())
    featured = json.loads((FIXTURES / "featured.json").read_text())
    return catalog, meta, detail, featured


class Handler(BaseHTTPRequestHandler):
    server_version = "PlayOSPortalFixture/1.0"

    def log_message(self, fmt, *args):
        if "--verbose" in sys.argv:
            super().log_message(fmt, *args)

    def send_bytes(self, status, body, content_type, headers=None):
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("X-Content-Type-Options", "nosniff")
        for k, v in (headers or {}).items():
            self.send_header(k, v)
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def send_json(self, status, doc, headers=None):
        self.send_bytes(status, json.dumps(doc).encode("utf-8"), "application/json", headers)

    def do_HEAD(self):
        self.do_GET()

    def do_GET(self):
        path = urlsplit(self.path).path
        port = self.server.server_address[1]
        base = "http://127.0.0.1:%d" % port
        catalog, meta, detail, featured = load_fixtures()

        if path == "/api/v1/marketplace/store":
            self.send_json(200, {
                "ok": True, "store_id": "official", "name": "Test Store",
                "public_key": "AAAA", "public_key_fingerprint": "fp123",
                "catalog_url": base + "/api/v1/marketplace/catalog.json",
                "api_base": base + "/api/v1/marketplace", "status": "ok",
            })
            return
        if path == "/api/v1/marketplace/catalog.json":
            body = json.dumps(catalog).encode("utf-8")
            etag = '"cat-v1"'
            if self.headers.get("If-None-Match") == etag:
                self.send_bytes(304, b"", "application/json", {"ETag": etag, "Cache-Control": "no-cache"})
                return
            self.send_bytes(200, body, "application/json", {"ETag": etag, "Cache-Control": "no-cache"})
            return
        if path == "/api/v1/marketplace/meta.json":
            self.send_bytes(200, json.dumps(meta).encode("utf-8"), "application/json", {"Cache-Control": "no-cache"})
            return
        if path == "/api/v1/marketplace/featured.json":
            self.send_bytes(200, json.dumps(featured).encode("utf-8"), "application/json", {"Cache-Control": "no-cache"})
            return
        if path.startswith("/api/v1/marketplace/apps/"):
            app_id = path[len("/api/v1/marketplace/apps/"):].strip("/")
            if app_id == detail["app_id"]:
                self.send_bytes(200, json.dumps(detail).encode("utf-8"), "application/json", {"Cache-Control": "no-cache"})
                return
            entry = meta.get("apps", {}).get(app_id)
            if not entry:
                self.send_json(404, {"ok": False, "error": {"code": "not_found", "message": "app not found"}})
                return
            self.send_bytes(200, json.dumps({
                "ok": True, "app_id": app_id,
                "metadata": {
                    "publisher": entry.get("publisher", ""),
                    "categories": entry.get("categories", []),
                    "updated_at": entry.get("updated_at", ""),
                },
                "versions": [],
            }).encode("utf-8"), "application/json", {"Cache-Control": "no-cache"})
            return
        if path == "/auth/session":
            self.send_json(200, {
                "enabled": True, "authenticated": True, "sub": "s",
                "email": "player@example.test", "username": "player",
                "roles": ["player", "publisher"],
            }, {
                "Access-Control-Allow-Origin": base,
                "Access-Control-Allow-Credentials": "true",
            })
            return

        if path in ("/", "/index.html"):
            rel = "index.html"
        elif path == "/app.html" or path.startswith("/app/"):
            rel = "app.html"
        else:
            rel = path.lstrip("/")
        target = (WEB / rel).resolve()
        if not str(target).startswith(str(WEB)) or not target.is_file():
            self.send_json(404, {"ok": False, "error": {"code": "not_found", "message": "not found"}})
            return
        ctype = CONTENT_TYPES.get(target.suffix.lower(), "application/octet-stream")
        cache = "no-cache" if target.suffix == ".html" else "public, max-age=86400"
        self.send_bytes(200, target.read_bytes(), ctype, {"Cache-Control": cache})


def main():
    port = 8142
    if len(sys.argv) > 1 and sys.argv[1].isdigit():
        port = int(sys.argv[1])
    elif (HERE / "port").exists():
        port = int((HERE / "port").read_text().strip())
    server = ThreadingHTTPServer(("127.0.0.1", port), Handler)
    print("serving portal fixtures on http://127.0.0.1:%d/" % port, flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()
    return 0


if __name__ == "__main__":
    sys.exit(main())

// SPDX-License-Identifier: AGPL-3.0-only
/* PlayOS Store service worker (Sprint 149).
 *
 * Conservative, versioned offline support for the player portal:
 *  - navigations: network-first, cached shell fallback
 *  - /assets/*: cache-first (URLs carry the ?v= version)
 *  - allowlisted data GETs: stale-while-revalidate
 *  - everything else (mutations, auth, admin API, previews, redirects) passes through
 *
 * The worker never calls skipWaiting(); a new version activates on the next full
 * navigation once old clients are gone, and activate deletes old caches.
 */
"use strict";

var VERSION = "playos-store-v11";
var CACHE_PREFIX = "playos-portal-";
var CACHE_NAME = CACHE_PREFIX + VERSION;

/* Versioned shell assets — keep in sync with web/index.html / app.html pins. */
var SHELL_ASSETS = [
  "/",
  "/assets/tokens.css?v=1",
  "/assets/portal.css?v=10",
  "/assets/config.js?v=3",
  "/assets/i18n.js?v=1",
  "/i18n/en.json",
  "/i18n/de.json",
  "/assets/portal.js?v=11"
];

var DATA_PATHS = [
  "/api/v1/marketplace/catalog.json",
  "/api/v1/marketplace/meta.json",
  "/api/v1/marketplace/featured.json",
  "/api/v1/marketplace/store"
];

function isDataRequest(url) {
  if (DATA_PATHS.indexOf(url.pathname) !== -1) return true;
  return url.pathname.indexOf("/api/v1/marketplace/apps/") === 0 && url.pathname.indexOf("/meta") === -1;
}

function shouldHandle(req, url) {
  if (req.method !== "GET") return false;
  if (url.origin !== self.location.origin) return false;
  if (new URLSearchParams(url.search).get("catalog")) return false;
  if (url.pathname === "/sw.js") return false;
  if (url.pathname.indexOf("/api/v1/marketplace/admin/") === 0) return false;
  if (url.pathname === "/auth/session" || url.pathname.indexOf("/auth/") === 0) return false;
  if (url.pathname.slice(-7) === "/og.png") return false;
  return true;
}

function networkFirstNavigate(req) {
  return fetch(req).then(function (res) {
    if (res && res.status === 200 && res.type === "basic") {
      var copy = res.clone();
      caches.open(CACHE_NAME).then(function (cache) { cache.put(req, copy); }).catch(function () {});
    }
    return res;
  }).catch(function () {
    return caches.match(req).then(function (cached) {
      if (cached) return cached;
      return caches.match("/").then(function (shell) {
        if (shell) return shell;
        return new Response("Offline — the PlayOS Store is not available right now.", {
          status: 503,
          headers: { "Content-Type": "text/plain; charset=utf-8" }
        });
      });
    });
  });
}

function cacheFirst(req) {
  return caches.match(req).then(function (cached) {
    if (cached) return cached;
    return fetch(req).then(function (res) {
      if (res && res.status === 200 && res.type === "basic") {
        var copy = res.clone();
        caches.open(CACHE_NAME).then(function (cache) { cache.put(req, copy); }).catch(function () {});
      }
      return res;
    });
  });
}

function staleWhileRevalidate(req) {
  return caches.open(CACHE_NAME).then(function (cache) {
    return cache.match(req).then(function (cached) {
      var network = fetch(req).then(function (res) {
        if (res && res.status === 200 && res.type === "basic") {
          cache.put(req, res.clone()).catch(function () {});
        }
        return res;
      });
      if (cached) {
        network.catch(function () {});
        return cached;
      }
      return network;
    });
  });
}

self.addEventListener("install", function (event) {
  event.waitUntil(caches.open(CACHE_NAME).then(function (cache) {
    return Promise.all(SHELL_ASSETS.map(function (asset) {
      return cache.add(new Request(asset, { cache: "reload" })).catch(function () {});
    }));
  }));
});

self.addEventListener("activate", function (event) {
  event.waitUntil(caches.keys().then(function (keys) {
    return Promise.all(keys.filter(function (key) {
      return key.indexOf(CACHE_PREFIX) === 0 && key !== CACHE_NAME;
    }).map(function (key) { return caches.delete(key); }));
  }).then(function () {
    return self.clients.claim();
  }));
});

self.addEventListener("fetch", function (event) {
  var req = event.request;
  var url;
  try { url = new URL(req.url); } catch (err) { return; }
  if (!shouldHandle(req, url)) return;
  if (req.mode === "navigate") {
    event.respondWith(networkFirstNavigate(req));
    return;
  }
  if (url.pathname.indexOf("/assets/") === 0 || url.pathname.indexOf("/i18n/") === 0) {
    event.respondWith(cacheFirst(req));
    return;
  }
  if (isDataRequest(url)) {
    event.respondWith(staleWhileRevalidate(req));
  }
});

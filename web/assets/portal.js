// SPDX-License-Identifier: AGPL-3.0-only
/* PlayOS Store player portal — catalog browse, app detail and PlayOSUniverse
 * sign-in state (Sprint 133, extended by Sprint 142 and Sprint 146).
 *
 * Static, dependency-free. URL query state (?q=&type=&category=&sort=),
 * localStorage catalog cache with ETag revalidation, sessionStorage hand-off
 * between the grid and the detail page, canonical /app/<app_id> URLs, a
 * session-aware account menu with a Publisher link, store identity from
 * /store, and (Sprint 146) rich app detail from the Sprint 145 metadata
 * endpoints, category chips, a Recently updated sort, related rows and View
 * Transitions. All catalog strings render with textContent and URLs are
 * validated against explicit allowlists. */
(function () {
  "use strict";

  function t(key, vars, fallback) {
    var api = typeof window !== "undefined" ? window.PlayOSI18n : null;
    if (api && typeof api.t === "function") return api.t(key, vars, fallback);
    return fallback !== undefined && fallback !== null ? fallback : key;
  }

  var APP_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/;
  var ALLOWED_STORE_HOSTS = ["store.playos.dev"];
  var SAFE_IMAGE_HOSTS = ["store.playos.dev"];
  var CATEGORY_RE = /^[a-z0-9][a-z0-9-]{0,23}$/;

  // Sprint 158: canonical PlayOS category vocabulary (slug -> label, kind/genre),
  // mirrored in playos-foundation/site/assets/publisher.js. Labels resolve through
  // the S150 locale files (category.<slug>) with the English table as fallback.
  var CANONICAL_CATEGORIES = [
    { slug: "game", label: "Game", group: "kind" },
    { slug: "demo", label: "Demo", group: "kind" },
    { slug: "sdk-sample", label: "SDK Sample", group: "kind" },
    { slug: "sample", label: "Sample", group: "kind" },
    { slug: "tool", label: "Tool", group: "kind" },
    { slug: "theme", label: "Theme", group: "kind" },
    { slug: "audio", label: "Audio", group: "kind" },
    { slug: "graphics", label: "Graphics", group: "kind" },
    { slug: "asset-pack", label: "Asset Pack", group: "kind" },
    { slug: "action", label: "Action", group: "genre" },
    { slug: "adventure", label: "Adventure", group: "genre" },
    { slug: "arcade", label: "Arcade", group: "genre" },
    { slug: "puzzle", label: "Puzzle", group: "genre" },
    { slug: "racing", label: "Racing", group: "genre" },
    { slug: "rpg", label: "RPG", group: "genre" },
    { slug: "shooter", label: "Shooter", group: "genre" },
    { slug: "simulation", label: "Simulation", group: "genre" },
    { slug: "sports", label: "Sports", group: "genre" },
    { slug: "strategy", label: "Strategy", group: "genre" }
  ];
  var CATEGORY_LABEL_MAP = (function () {
    var map = Object.create(null);
    for (var i = 0; i < CANONICAL_CATEGORIES.length; i++) {
      map[CANONICAL_CATEGORIES[i].slug] = CANONICAL_CATEGORIES[i].label;
    }
    return map;
  })();

  function categoryLabel(slug) {
    var value = typeof slug === "string" ? slug.trim() : "";
    if (!value) return "";
    var canonical = CATEGORY_LABEL_MAP[value];
    if (canonical) return t("category." + value, null, canonical);
    var pretty = value.replace(/-/g, " ");
    return t("category." + value, null, pretty.charAt(0).toUpperCase() + pretty.slice(1));
  }
  var PAGE_SIZE = 24;
  var SORTS = ["name", "size", "updated"];
  var CACHE_PREFIX = "playos.catalog.v1:";
  var HANDOFF_KEY = "playos.catalog.handoff";
  var BACK_KEY = "playos.catalog.back";
  var STORE_INFO_KEY = "playos.storeinfo.v1";
  var STORE_INFO_TTL_MS = 5 * 60 * 1000;

  /* ---------- pure helpers ---------- */

  function versionCompare(a, b) {
    a = String(a || "");
    b = String(b || "");
    var ia = 0, ib = 0;
    while (ia < a.length || ib < b.length) {
      var ea = a.indexOf(".", ia);
      if (ea === -1) ea = a.length;
      var eb = b.indexOf(".", ib);
      if (eb === -1) eb = b.length;
      var sa = a.slice(ia, ea);
      var sb = b.slice(ib, eb);
      var numA = sa.length > 0 && /^[0-9]+$/.test(sa);
      var numB = sb.length > 0 && /^[0-9]+$/.test(sb);
      if (numA && numB) {
        var na = sa.replace(/^0+(?=.)/, "");
        var nb = sb.replace(/^0+(?=.)/, "");
        if (na.length !== nb.length) return na.length < nb.length ? -1 : 1;
        if (na !== nb) return na < nb ? -1 : 1;
      } else {
        var min = Math.min(sa.length, sb.length);
        if (min > 0) {
          var ca = sa.slice(0, min);
          var cb = sb.slice(0, min);
          if (ca !== cb) return ca < cb ? -1 : 1;
        }
        if (sa.length !== sb.length) return sa.length < sb.length ? -1 : 1;
      }
      ia = ea < a.length ? ea + 1 : ea;
      ib = eb < b.length ? eb + 1 : eb;
    }
    return 0;
  }

  function isPublisherRole(roles) {
    if (!Array.isArray(roles)) return false;
    return roles.indexOf("publisher") !== -1 || roles.indexOf("admin") !== -1;
  }

  /* Sprint 176: Early Bird accounts (role "earlybird" without admin/publisher)
   * are parked on the PlayOSUniverse welcome page and never see the store. */
  function isEarlybirdSession(session) {
    if (!session || !session.authenticated) return false;
    if (session.early_bird === true) return true;
    var roles = Array.isArray(session.roles) ? session.roles : [];
    return roles.indexOf("earlybird") !== -1 &&
      roles.indexOf("admin") === -1 && roles.indexOf("publisher") === -1;
  }

  function formatSize(bytes) {
    var n = Number(bytes);
    if (!isFinite(n) || n <= 0) return "";
    if (n < 1024) return n + " B";
    if (n < 1024 * 1024) return (n / 1024).toFixed(n < 10240 ? 1 : 0) + " KB";
    return (n / (1024 * 1024)).toFixed(2) + " MB";
  }

  function initialFor(name) {
    var s = String(name || "?").trim();
    return s ? s.charAt(0).toUpperCase() : "?";
  }

  // Screenshot URLs are untrusted publisher metadata: https-only, no credentials,
  // and restricted to the store's own host or this page's origin (matching the
  // portal CSP img-src allowlist: 'self' + https://store.playos.dev).
  function safeScreenshotUrl(raw, pageHost) {
    if (!raw || typeof raw !== "string") return null;
    try {
      var u = new URL(raw);
      if (u.protocol !== "https:") return null;
      if (u.username || u.password) return null;
      var host = String(pageHost || "");
      if ((host && u.host === host) || SAFE_IMAGE_HOSTS.indexOf(u.hostname) !== -1) return u.href;
      return null;
    } catch (err) {
      return null;
    }
  }

  function safeLinkUrl(raw) {
    if (!raw || typeof raw !== "string") return null;
    try {
      var u = new URL(raw);
      if (u.protocol !== "https:") return null;
      if (u.username || u.password) return null;
      return u.href;
    } catch (err) {
      return null;
    }
  }

  function parseMetaDoc(doc) {
    if (!doc || typeof doc !== "object" || !doc.apps || typeof doc.apps !== "object") return null;
    var out = Object.create(null);
    var keys = Object.keys(doc.apps);
    for (var i = 0; i < keys.length; i++) {
      var id = keys[i];
      if (!APP_ID_RE.test(id)) continue;
      var raw = doc.apps[id];
      if (!raw || typeof raw !== "object") continue;
      var cats = [];
      if (Array.isArray(raw.categories)) {
        for (var j = 0; j < raw.categories.length; j++) {
          var c = raw.categories[j];
          if (typeof c === "string" && CATEGORY_RE.test(c)) cats.push(c);
        }
      }
      out[id] = {
        name: typeof raw.name === "string" ? raw.name : "",
        type: typeof raw.type === "string" ? raw.type : "",
        description: typeof raw.description === "string" ? raw.description : "",
        publisher: typeof raw.publisher === "string" ? raw.publisher : "",
        categories: cats,
        updated_at: typeof raw.updated_at === "string" ? raw.updated_at : "",
        icon_url: safeStoreUrl(raw.icon_url, true) || ""
      };
    }
    return out;
  }

  var ACCENT_RE = /^#[0-9a-fA-F]{6}$/;
  var STORE_LOGO_PATH_RE = /^\/[A-Za-z0-9][A-Za-z0-9._\/-]*$/;
  var DESCRIPTION_MAX = 300;

  function storeAccent(raw) {
    return typeof raw === "string" && ACCENT_RE.test(raw) ? raw : "";
  }

  function storeDescription(raw) {
    if (typeof raw !== "string") return "";
    var s = raw.trim();
    if (!s || s.length > DESCRIPTION_MAX) return "";
    if (/[\u0000-\u001f\u007f]/.test(s)) return "";
    return s;
  }

  function storeHomepage(raw) {
    return safeLinkUrl(raw) || "";
  }

  function storeLogoUrl(raw, pageHost) {
    if (typeof raw !== "string" || !raw) return null;
    if (raw.charAt(0) === "/" && raw.charAt(1) !== "/" && raw.indexOf("..") === -1 && STORE_LOGO_PATH_RE.test(raw)) {
      return raw;
    }
    return safeScreenshotUrl(raw, pageHost);
  }

  function parseStoreInfo(data, pageHost) {
    var d = (data && typeof data === "object") ? data : {};
    return {
      store_id: typeof d.store_id === "string" && d.store_id ? d.store_id : "official",
      name: typeof d.name === "string" && d.name ? d.name : "PlayOS Store",
      fingerprint: typeof d.public_key_fingerprint === "string" ? d.public_key_fingerprint : "",
      description: storeDescription(d.description),
      homepage: storeHomepage(d.homepage),
      accent: storeAccent(d.accent),
      logo_url: storeLogoUrl(d.logo_url, pageHost) || ""
    };
  }

  // Admin-curated featured list from /api/v1/marketplace/featured.json.
  function parseFeaturedDoc(doc) {
    if (!doc || typeof doc !== "object" || !Array.isArray(doc.items)) return [];
    var out = [];
    var seen = Object.create(null);
    for (var i = 0; i < doc.items.length && out.length < 20; i++) {
      var raw = doc.items[i];
      if (!raw || typeof raw !== "object") continue;
      var id = typeof raw.app_id === "string" ? raw.app_id : "";
      if (!APP_ID_RE.test(id) || seen[id]) continue;
      seen[id] = true;
      var blurb = typeof raw.blurb === "string" ? raw.blurb.trim().slice(0, 200) : "";
      out.push({ app_id: id, blurb: blurb });
    }
    return out;
  }

  // "New" shelf: catalog entries ordered by meta updated_at desc (tie-break app id).
  function shelfNewItems(items, metaIndex, limit) {
    if (!Array.isArray(items) || !metaIndex) return [];
    var withMeta = [];
    for (var i = 0; i < items.length; i++) {
      var m = metaIndex[items[i].app_id];
      if (!m || !m.updated_at) continue;
      var ts = Date.parse(m.updated_at);
      if (!isFinite(ts)) continue;
      withMeta.push({ item: items[i], t: ts });
    }
    withMeta.sort(function (a, b) {
      if (b.t !== a.t) return b.t - a.t;
      return a.item.app_id < b.item.app_id ? -1 : (a.item.app_id > b.item.app_id ? 1 : 0);
    });
    return withMeta.slice(0, limit || 6).map(function (entry) { return entry.item; });
  }

  function parseAppDetail(doc) {
    if (!doc || typeof doc !== "object") return null;
    var meta = (doc.metadata && typeof doc.metadata === "object") ? doc.metadata : {};
    var details = {
      publisher: typeof meta.publisher === "string" ? meta.publisher : "",
      categories: [],
      long_description: typeof meta.long_description === "string" ? meta.long_description : "",
      homepage: typeof meta.homepage === "string" ? meta.homepage : "",
      license: typeof meta.license === "string" ? meta.license : "",
      screenshots: [],
      updated_at: typeof meta.updated_at === "string" ? meta.updated_at : "",
      versions: []
    };
    if (Array.isArray(meta.categories)) {
      for (var i = 0; i < meta.categories.length; i++) {
        if (typeof meta.categories[i] === "string" && CATEGORY_RE.test(meta.categories[i])) {
          details.categories.push(meta.categories[i]);
        }
      }
    }
    if (Array.isArray(meta.screenshots)) {
      for (var j = 0; j < meta.screenshots.length; j++) {
        if (typeof meta.screenshots[j] === "string") details.screenshots.push(meta.screenshots[j]);
      }
    }
    if (Array.isArray(doc.versions)) {
      for (var k = 0; k < doc.versions.length; k++) {
        var v = doc.versions[k];
        if (!v || typeof v !== "object" || typeof v.version !== "string") continue;
        var channels = [];
        if (Array.isArray(v.channels)) {
          for (var m = 0; m < v.channels.length; m++) {
            if (typeof v.channels[m] === "string") channels.push(v.channels[m]);
          }
        }
        details.versions.push({
          version: v.version,
          type: typeof v.type === "string" ? v.type : "",
          size: Number(v.size) || 0,
          sha256: typeof v.sha256 === "string" ? v.sha256 : "",
          min_api: v.min_api,
          published_at: typeof v.published_at === "string" ? v.published_at : "",
          release_notes: typeof v.release_notes === "string" ? v.release_notes : "",
          channels: channels,
          architecture: typeof v.architecture === "string" ? v.architecture : "",
          url: safeStoreUrl(v.url, true) || "",
          icon_url: safeStoreUrl(v.icon_url, true) || ""
        });
      }
    }
    return details;
  }

  function fnv1a(text) {
    var hash = 0x811c9dc5;
    for (var i = 0; i < text.length; i++) {
      hash ^= text.charCodeAt(i);
      hash = (hash + ((hash << 1) + (hash << 4) + (hash << 7) + (hash << 8) + (hash << 24))) >>> 0;
    }
    return ("00000000" + hash.toString(16)).slice(-8);
  }

  function normalizeItem(raw) {
    if (!raw || typeof raw !== "object") return null;
    var id = typeof raw.app_id === "string" ? raw.app_id : "";
    if (!APP_ID_RE.test(id)) return null;
    var size = typeof raw.size === "number" ? raw.size : Number(raw.size);
    if (!isFinite(size) || size <= 0) size = 0;
    return {
      app_id: id,
      name: typeof raw.name === "string" && raw.name ? raw.name : id,
      version: typeof raw.version === "string" ? raw.version : "",
      description: typeof raw.description === "string" ? raw.description : "",
      type: typeof raw.type === "string" && raw.type ? raw.type : "game",
      size: size,
      min_api: raw.min_api,
      sha256: typeof raw.sha256 === "string" ? raw.sha256 : "",
      iconUrl: safeStoreUrl(raw.icon_url, true),
      packageUrl: safeStoreUrl(raw.url, true)
    };
  }

  function collapseLatest(rawItems) {
    var byApp = Object.create(null);
    var skipped = 0;
    var list = Array.isArray(rawItems) ? rawItems : [];
    for (var i = 0; i < list.length; i++) {
      var item = normalizeItem(list[i]);
      if (!item) { skipped += 1; continue; }
      var prev = byApp[item.app_id];
      if (!prev || versionCompare(item.version, prev.version) > 0) {
        byApp[item.app_id] = item;
      }
    }
    var out = [];
    for (var key in byApp) {
      if (Object.prototype.hasOwnProperty.call(byApp, key)) out.push(byApp[key]);
    }
    return { items: out, skipped: skipped };
  }

  function nameCompare(a, b) {
    var c = a.name.localeCompare(b.name, undefined, { sensitivity: "base" });
    if (c !== 0) return c;
    return a.app_id.localeCompare(b.app_id);
  }

  function sortItems(items, sort, meta) {
    var copy = items.slice();
    if (sort === "size") {
      copy.sort(function (a, b) {
        var as = Number(a.size) || 0;
        var bs = Number(b.size) || 0;
        if (as !== bs) return as - bs;
        return nameCompare(a, b);
      });
    } else if (sort === "updated" && meta) {
      copy.sort(function (a, b) {
        var ma = meta[a.app_id] || {};
        var mb = meta[b.app_id] || {};
        var ta = Date.parse(ma.updated_at || "") || 0;
        var tb = Date.parse(mb.updated_at || "") || 0;
        if (tb !== ta) return tb - ta;
        return nameCompare(a, b);
      });
    } else {
      copy.sort(nameCompare);
    }
    return copy;
  }

  function sanitizePublisher(raw) {
    if (typeof raw !== "string") return "";
    var value = raw.trim();
    if (!value || value.length > 80 || /[\u0000-\u001f\u007f]/.test(value)) return "";
    return value;
  }

  function availablePublishers(items, meta) {
    if (!Array.isArray(items) || !meta) return [];
    var seen = Object.create(null);
    var out = [];
    for (var i = 0; i < items.length; i++) {
      var m = meta[items[i].app_id];
      if (!m || typeof m.publisher !== "string") continue;
      var name = sanitizePublisher(m.publisher);
      if (!name || seen[name]) continue;
      seen[name] = true;
      out.push(name);
    }
    out.sort(function (a, b) { return a.localeCompare(b, undefined, { sensitivity: "base" }); });
    return out;
  }

  function computeVisible(items, state, meta) {
    var query = String((state && state.q) || "").trim().toLowerCase();
    var type = (state && state.type) || "";
    var category = (state && state.category) || "";
    var publisher = sanitizePublisher((state && state.publisher) || "");
    var visible = [];
    for (var i = 0; i < items.length; i++) {
      var item = items[i];
      if (type && item.type !== type) continue;
      if (category) {
        var m = meta && meta[item.app_id];
        if (!m || !m.categories || m.categories.indexOf(category) === -1) continue;
      }
      if (publisher) {
        var pm = meta && meta[item.app_id];
        if (!pm || sanitizePublisher(pm.publisher) !== publisher) continue;
      }
      if (query) {
        var haystack = (item.name + " " + item.app_id + " " + item.description).toLowerCase();
        if (haystack.indexOf(query) === -1) continue;
      }
      visible.push(item);
    }
    return sortItems(visible, state && state.sort, meta);
  }

  function readURLState(search) {
    var params = new URLSearchParams(search || "");
    var sort = params.get("sort");
    if (SORTS.indexOf(sort) === -1) sort = "name";
    var category = params.get("category") || "";
    if (!CATEGORY_RE.test(category)) category = "";
    return {
      q: (params.get("q") || "").trim(),
      type: params.get("type") || "",
      category: category,
      publisher: sanitizePublisher(params.get("publisher") || ""),
      sort: sort
    };
  }

  function buildURL(pathname, search, state) {
    var params = new URLSearchParams(search || "");
    if (state.q) params.set("q", state.q); else params.delete("q");
    if (state.type) params.set("type", state.type); else params.delete("type");
    if (state.category) params.set("category", state.category); else params.delete("category");
    if (state.publisher) params.set("publisher", state.publisher); else params.delete("publisher");
    if (state.sort && state.sort !== "name") params.set("sort", state.sort); else params.delete("sort");
    var qs = params.toString();
    return (pathname || "/") + (qs ? "?" + qs : "");
  }

  function cacheKey(url) {
    return CACHE_PREFIX + url;
  }

  function parseCache(raw) {
    if (!raw || typeof raw !== "string") return null;
    try {
      var data = JSON.parse(raw);
      if (!data || typeof data !== "object" || !Array.isArray(data.items)) return null;
      return {
        etag: typeof data.etag === "string" ? data.etag : "",
        bodyHash: typeof data.bodyHash === "string" ? data.bodyHash : "",
        generatedAt: typeof data.generatedAt === "string" ? data.generatedAt : "",
        items: data.items,
        savedAt: Number(data.savedAt) || 0
      };
    } catch (err) {
      return null;
    }
  }

  /* ---------- browser context ---------- */

  function authOrigin() {
    var raw = String(window.PLAYOS_AUTH_ORIGIN || "https://auth.playos.dev");
    return raw.replace(/\/+$/, "");
  }

  function previewCatalog() {
    var params = new URLSearchParams(window.location.search);
    return params.get("catalog") || "";
  }

  function isPreview() {
    return !!previewCatalog();
  }

  function catalogUrl() {
    var override = previewCatalog();
    if (override) return override;
    return String(window.PLAYOS_CATALOG_URL || "/api/v1/marketplace/catalog.json");
  }

  function appHref(id) {
    var override = previewCatalog();
    if (override) {
      return "app.html?id=" + encodeURIComponent(id) + "&catalog=" + encodeURIComponent(override);
    }
    return "/app/" + encodeURIComponent(id);
  }

  function pageUrl(setting, fallbackPath) {
    var raw = String(window[setting] || "");
    var base = raw || (authOrigin() + fallbackPath);
    var here = window.location.href.split("#")[0];
    var sep = base.indexOf("?") === -1 ? "?" : "&";
    return base + sep + "next=" + encodeURIComponent(here);
  }

  function signinUrl() { return pageUrl("PLAYOS_SIGNIN_URL", "/auth/login"); }
  function signupUrl() { return pageUrl("PLAYOS_SIGNUP_URL", "/auth/register"); }

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  // Programmatic scroll restoration must be instant even though the theme sets
  // `scroll-behavior: smooth` (CSSOM View `instant` overrides it).
  function scrollToInstant(y) {
    try {
      window.scrollTo({ top: y, left: 0, behavior: "instant" });
    } catch (err) {
      window.scrollTo(0, y);
    }
  }

  function safeStoreUrl(raw, allowStoreHost) {
    if (!raw || typeof raw !== "string") return null;
    try {
      var origin = "https://store.playos.dev";
      var host = "store.playos.dev";
      if (typeof window !== "undefined" && window.location) {
        if (window.location.origin) origin = window.location.origin;
        if (window.location.host) host = window.location.host;
      }
      var u = new URL(raw, origin);
      if (u.protocol !== "https:" && u.protocol !== "http:") return null;
      if (u.username || u.password) return null;
      if (u.host === host) return u.href;
      if (allowStoreHost && ALLOWED_STORE_HOSTS.indexOf(u.host) !== -1) return u.href;
      return null;
    } catch (err) {
      return null;
    }
  }

  function localStore() {
    try { return window.localStorage; } catch (err) { return null; }
  }

  function sessionStore() {
    try { return window.sessionStorage; } catch (err) { return null; }
  }

  function storageGet(store, key) {
    try { return store ? store.getItem(key) : null; } catch (err) { return null; }
  }

  function storageSet(store, key, value) {
    try { if (store) store.setItem(key, value); } catch (err) { /* storage unavailable */ }
  }

  function readCache(url) {
    return parseCache(storageGet(localStore(), cacheKey(url)));
  }

  function writeCache(url, entry) {
    storageSet(localStore(), cacheKey(url), JSON.stringify({
      etag: entry.etag || "",
      bodyHash: entry.bodyHash || "",
      generatedAt: entry.generatedAt || "",
      items: entry.items,
      savedAt: Date.now()
    }));
  }

  function fetchCatalog(conditionalEtag) {
    var headers = { "Accept": "application/json" };
    if (conditionalEtag) headers["If-None-Match"] = conditionalEtag;
    return fetch(catalogUrl(), {
      method: "GET",
      headers: headers,
      cache: "no-store"
    }).then(function (response) {
      if (response.status === 304) {
        return { notModified: true };
      }
      if (!response.ok) throw new Error("Store returned " + response.status);
      return response.text().then(function (text) {
        var catalog;
        try {
          catalog = JSON.parse(text);
        } catch (err) {
          throw new Error("Unexpected catalog response");
        }
        if (!catalog || !Array.isArray(catalog.items)) {
          throw new Error("Unexpected catalog response");
        }
        var etag = "";
        try { etag = response.headers.get("ETag") || ""; } catch (err) { etag = ""; }
        return {
          notModified: false,
          etag: etag,
          bodyHash: fnv1a(text),
          generatedAt: typeof catalog.generated_at === "string" ? catalog.generated_at : "",
          rawItems: catalog.items
        };
      });
    });
  }

  /* ---------- unsigned metadata + transitions (Sprint 146) ---------- */

  function metaUrl() {
    return "/api/v1/marketplace/meta.json";
  }

  function appApiUrl(id) {
    return "/api/v1/marketplace/apps/" + encodeURIComponent(id);
  }

  function fetchMetaIndex() {
    if (typeof fetch !== "function") return Promise.resolve(null);
    return fetch(metaUrl(), {
      method: "GET",
      headers: { "Accept": "application/json" },
      cache: "no-store"
    }).then(function (res) {
      if (!res.ok) throw new Error("meta " + res.status);
      return res.json();
    }).then(function (doc) {
      return parseMetaDoc(doc);
    }).catch(function () {
      return null;
    });
  }

  function fetchAppDetail(appId) {
    if (typeof fetch !== "function") return Promise.resolve(null);
    return fetch(appApiUrl(appId), {
      method: "GET",
      headers: { "Accept": "application/json" },
      cache: "no-store"
    }).then(function (res) {
      if (!res.ok) throw new Error("app " + res.status);
      return res.json();
    }).then(function (doc) {
      return parseAppDetail(doc);
    }).catch(function () {
      return null;
    });
  }

  function prefersReducedMotion() {
    return !!(window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches);
  }

  function supportsViewTransitions() {
    return typeof document !== "undefined" && typeof document.startViewTransition === "function";
  }

  function withViewTransition(fn) {
    if (!supportsViewTransitions() || prefersReducedMotion()) {
      fn();
      return;
    }
    try {
      document.startViewTransition(fn);
    } catch (err) {
      fn();
    }
  }

  function catalogHref(params) {
    var qs = new URLSearchParams();
    var p = params || {};
    for (var k in p) {
      if (Object.prototype.hasOwnProperty.call(p, k) && p[k]) qs.set(k, p[k]);
    }
    var catalog = previewCatalog();
    if (catalog) qs.set("catalog", catalog);
    var q = qs.toString();
    return "/" + (q ? "?" + q : "");
  }

  /* ---------- store identity ---------- */

  var storeInfo = null;

  function loadStoreInfo() {
    var cached = storageGet(sessionStore(), STORE_INFO_KEY);
    if (cached) {
      try {
        var parsed = JSON.parse(cached);
        if (parsed && parsed.info && Date.now() - (Number(parsed.at) || 0) < STORE_INFO_TTL_MS) {
          return Promise.resolve(parsed.info);
        }
      } catch (err) { /* ignore bad cache */ }
    }
    return fetch("/api/v1/marketplace/store", {
      method: "GET",
      headers: { "Accept": "application/json" },
      cache: "no-store"
    }).then(function (res) {
      if (!res.ok) throw new Error("store info " + res.status);
      return res.json();
    }).then(function (data) {
      var info = parseStoreInfo(data, window.location.host);
      storageSet(sessionStore(), STORE_INFO_KEY, JSON.stringify({ at: Date.now(), info: info }));
      return info;
    }).catch(function () {
      return { store_id: "official", name: "PlayOS Store", fingerprint: "" };
    });
  }

  function storeBadgeText() {
    if (!storeInfo) return "PlayOS Store";
    return storeInfo.name + (storeInfo.store_id === "official" ? " · official" : "");
  }

  function applyStoreInfo(info) {
    storeInfo = info || parseStoreInfo({}, window.location.host);
    if (typeof storeInfo.description !== "string") {
      storeInfo = parseStoreInfo(storeInfo, window.location.host);
    }
    Array.prototype.forEach.call(document.querySelectorAll("[data-store-name]"), function (node) {
      node.textContent = storeInfo.name;
    });
    var footer = document.getElementById("store-name-footer");
    if (footer) footer.textContent = storeInfo.name;
    var verifyName = document.getElementById("store-verify-name");
    if (verifyName) verifyName.textContent = storeInfo.name;
    var fingerprint = document.getElementById("store-key-fingerprint");
    if (fingerprint) fingerprint.textContent = storeInfo.fingerprint || "not published";
    var badge = document.getElementById("store-badge");
    if (badge) badge.textContent = storeBadgeText();
    var source = document.getElementById("detail-source");
    if (source) source.textContent = storeInfo.name;
    // Sprint 149: presentation fields (validated; CSP-safe).
    if (storeInfo.accent && document.documentElement && document.documentElement.style &&
        document.documentElement.style.setProperty) {
      document.documentElement.style.setProperty("--accent", storeInfo.accent);
    }
    var descNodes = document.querySelectorAll("[data-store-description]");
    Array.prototype.forEach.call(descNodes, function (node) {
      if (storeInfo.description) {
        node.textContent = storeInfo.description;
        node.hidden = false;
      } else {
        node.textContent = "";
        node.hidden = true;
      }
    });
    var homepage = document.getElementById("store-homepage");
    if (homepage) {
      if (storeInfo.homepage) {
        homepage.href = storeInfo.homepage;
        homepage.hidden = false;
      } else {
        homepage.removeAttribute("href");
        homepage.hidden = true;
      }
    }
    var logo = document.getElementById("store-logo");
    if (logo) {
      if (storeInfo.logo_url) {
        logo.src = storeInfo.logo_url;
        logo.alt = (storeInfo.name || "PlayOS Store") + " logo";
        logo.hidden = false;
      } else {
        logo.removeAttribute("src");
        logo.alt = "";
        logo.hidden = true;
      }
    }
  }

  function setCatalogGenerated(value) {
    var text = value ? String(value) : "—";
    Array.prototype.forEach.call(document.querySelectorAll("[data-catalog-generated]"), function (node) {
      node.textContent = text;
    });
  }

  function setOffline(flag) {
    var banner = document.getElementById("offline-banner");
    if (banner) banner.hidden = !flag;
  }

  function setNotice(message) {
    var notice = document.getElementById("catalog-notice");
    if (!notice) return;
    notice.hidden = !message;
    notice.textContent = message || "";
  }

  /* ---------- shared states ---------- */

  function showState(container, title, text, actions) {
    container.textContent = "";
    var box = el("div", "state");
    box.appendChild(el("h2", "", title));
    if (text) box.appendChild(el("p", "", text));
    if (actions && actions.length) {
      var row = el("div", "state-actions");
      for (var i = 0; i < actions.length; i++) row.appendChild(actions[i]);
      box.appendChild(row);
    }
    container.appendChild(box);
  }

  function retryButton(onClick, label) {
    var b = el("button", "btn btn-primary", label || "Try again");
    b.type = "button";
    b.addEventListener("click", onClick);
    return b;
  }

  function renderSkeletons(container, count) {
    container.textContent = "";
    var grid = el("div", "catalog-grid");
    for (var i = 0; i < count; i++) {
      var card = el("div", "app-card skeleton-card");
      var head = el("div", "app-card-head");
      head.appendChild(el("div", "app-icon skeleton-icon"));
      var lines = el("div", "app-title");
      lines.appendChild(el("div", "skeleton-line"));
      lines.appendChild(el("div", "skeleton-line short"));
      head.appendChild(lines);
      card.appendChild(head);
      card.appendChild(el("div", "skeleton-line"));
      card.appendChild(el("div", "skeleton-line short"));
      grid.appendChild(card);
    }
    container.appendChild(grid);
  }

  function iconNode(name, iconUrl, className) {
    var wrap = el("div", className);
    if (iconUrl) {
      var img = document.createElement("img");
      img.src = iconUrl;
      img.alt = "";
      img.loading = "lazy";
      img.decoding = "async";
      img.addEventListener("error", function () {
        wrap.textContent = initialFor(name);
      });
      wrap.appendChild(img);
    } else {
      wrap.textContent = initialFor(name);
    }
    return wrap;
  }

  /* ---------- PlayOSUniverse session + account menu ---------- */

  function rewriteAuthLinks() {
    var loginLinks = document.querySelectorAll("[data-auth-login]");
    for (var i = 0; i < loginLinks.length; i++) loginLinks[i].href = signinUrl();
    var registerLinks = document.querySelectorAll("[data-auth-register]");
    for (var j = 0; j < registerLinks.length; j++) registerLinks[j].href = signupUrl();
  }

  function renderAuthArea(session) {
    var area = document.getElementById("auth-area");
    if (!area) return;
    area.textContent = "";
    if (session && session.authenticated) {
      var username = String(session.username || session.email || "Account");
      var roles = Array.isArray(session.roles) ? session.roles : [];
      var wrap = el("div", "auth-menu");
      var button = el("button", "auth-menu-button");
      button.type = "button";
      button.setAttribute("aria-haspopup", "menu");
      button.setAttribute("aria-expanded", "false");
      button.setAttribute("aria-label", "Account menu for " + username);
      var avatar = el("span", "auth-avatar");
      avatar.setAttribute("aria-hidden", "true");
      avatar.setAttribute("data-initial", initialFor(username));
      button.appendChild(avatar);
      button.appendChild(el("span", "auth-menu-name", username));
      var caret = el("span", "auth-menu-caret");
      caret.setAttribute("aria-hidden", "true");
      button.appendChild(caret);

      var menu = el("div", "auth-menu-list");
      menu.setAttribute("role", "menu");
      menu.hidden = true;
      if (isPublisherRole(roles)) {
        var publisher = el("a", "", t("page.developers.publisher-console", null, "Publisher console"));
        publisher.href = authOrigin() + "/publisher";
        publisher.setAttribute("role", "menuitem");
        menu.appendChild(publisher);
      }
      var logout = el("a", "", t("js.portal.log-out", null, "Log out"));
      logout.href = authOrigin() + "/auth/logout";
      logout.setAttribute("role", "menuitem");
      menu.appendChild(logout);

      function setOpen(open) {
        menu.hidden = !open;
        button.setAttribute("aria-expanded", open ? "true" : "false");
        if (open) {
          var first = menu.querySelector("a");
          if (first) first.focus();
        }
      }

      button.addEventListener("click", function (ev) {
        ev.stopPropagation();
        setOpen(menu.hidden);
      });
      wrap.addEventListener("keydown", function (ev) {
        if (ev.key === "Escape" && !menu.hidden) {
          setOpen(false);
          button.focus();
        }
      });
      document.addEventListener("click", function (ev) {
        if (menu.hidden) return;
        if (!wrap.contains(ev.target)) setOpen(false);
      });

      wrap.appendChild(button);
      wrap.appendChild(menu);
      area.appendChild(wrap);
      return;
    }
    var signin = document.createElement("a");
    signin.href = signinUrl();
    signin.textContent = t("page.index.sign-in", null, "Sign in");
    area.appendChild(signin);
    var signup = document.createElement("a");
    signup.className = "nav-cta";
    signup.href = signupUrl();
    signup.textContent = t("page.index.sign-up", null, "Sign up");
    area.appendChild(signup);
  }

  function loadSession() {
    rewriteAuthLinks();
    var controller = typeof AbortController !== "undefined" ? new AbortController() : null;
    var timer = controller ? window.setTimeout(function () { controller.abort(); }, 5000) : null;
    return fetch(authOrigin() + "/auth/session", {
      method: "GET",
      credentials: "include",
      headers: { "Accept": "application/json" },
      mode: "cors",
      signal: controller ? controller.signal : undefined
    }).then(function (response) {
      if (!response.ok) throw new Error("session unavailable");
      return response.json();
    }).then(function (data) {
      if (isEarlybirdSession(data)) {
        window.location.replace(authOrigin() + "/welcome");
        return { session: data, ok: true };
      }
      renderAuthArea(data);
      return { session: data, ok: true };
    }).catch(function () {
      renderAuthArea(null);
      return { session: null, ok: false };
    }).then(function (result) {
      if (timer) window.clearTimeout(timer);
      return result;
    });
  }

  /* ---------- Catalog page ---------- */

  var catalogStarted = false;

  function showCatalog() {
    var front = document.getElementById("store-front");
    var catalog = document.getElementById("catalog");
    if (front) front.hidden = true;
    if (catalog) catalog.hidden = false;
    if (!catalogStarted) {
      catalogStarted = true;
      initCatalogPage();
    }
  }

  function showStoreFront(signInHref, signUpHref) {
    var front = document.getElementById("store-front");
    var catalog = document.getElementById("catalog");
    if (catalog) catalog.hidden = true;
    if (!front) { showCatalog(); return; }
    var si = document.getElementById("front-signin");
    var su = document.getElementById("front-signup");
    if (si) si.href = signInHref;
    if (su) su.href = signUpHref;
    var guest = document.getElementById("browse-guest");
    if (guest) {
      guest.addEventListener("click", function (ev) {
        ev.preventDefault();
        showCatalog();
      });
    }
    front.hidden = false;
  }

  function saveHandoff(items) {
    var slim = [];
    for (var i = 0; i < items.length; i++) {
      var it = items[i];
      slim.push({
        app_id: it.app_id, name: it.name, version: it.version, description: it.description,
        type: it.type, size: it.size, min_api: it.min_api, sha256: it.sha256,
        iconUrl: it.iconUrl, packageUrl: it.packageUrl
      });
    }
    storageSet(sessionStore(), HANDOFF_KEY, JSON.stringify({ savedAt: Date.now(), items: slim }));
  }

  function readHandoff() {
    var raw = storageGet(sessionStore(), HANDOFF_KEY);
    if (!raw) return null;
    try {
      var data = JSON.parse(raw);
      if (!data || !Array.isArray(data.items)) return null;
      var items = [];
      for (var i = 0; i < data.items.length; i++) {
        var it = data.items[i];
        if (!it || typeof it !== "object" || typeof it.app_id !== "string" || !APP_ID_RE.test(it.app_id)) continue;
        items.push(it);
      }
      return { items: items };
    } catch (err) {
      return null;
    }
  }

  function findItem(items, appId) {
    for (var i = 0; i < items.length; i++) {
      if (items[i].app_id === appId) return items[i];
    }
    return null;
  }

  function initCatalogPage() {
    var gridHost = document.getElementById("catalog-list");
    var search = document.getElementById("search-input");
    var typeFilter = document.getElementById("type-filter");
    var publisherFilter = document.getElementById("publisher-filter");
    var sortSelect = document.getElementById("sort-select");
    var count = document.getElementById("result-count");
    var loadMore = document.getElementById("load-more");
    var chipsHost = document.getElementById("category-chips");
    if (!gridHost) return;

    try {
      if ("scrollRestoration" in window.history) window.history.scrollRestoration = "manual";
    } catch (err) { /* ignore */ }

    var state = readURLState(window.location.search);
    var allItems = [];
    var visibleCount = PAGE_SIZE;
    var loaded = false;
    var typesFilled = false;
    var firstRenderPending = true;
    var metaIndex = null;
    var chipsKey = "";
    var publishersKey = "";
    var metaPromise = null;
    var shelvesHost = document.getElementById("shelves");
    var featuredEntries = [];
    var featuredPromise = null;

    function availableCategories() {
      if (!metaIndex) return [];
      var seen = {};
      var out = [];
      for (var i = 0; i < allItems.length; i++) {
        var m = metaIndex[allItems[i].app_id];
        if (!m || !m.categories) continue;
        for (var j = 0; j < m.categories.length; j++) {
          var c = m.categories[j];
          if (!seen[c]) { seen[c] = true; out.push(c); }
        }
      }
      out.sort();
      return out;
    }

    function addChip(label, value) {
      var btn = el("button", "chip", label);
      btn.type = "button";
      btn.setAttribute("data-category", value);
      btn.setAttribute("aria-pressed", "false");
      btn.addEventListener("click", function () {
        state.category = value;
        visibleCount = PAGE_SIZE;
        pushURL();
        renderWithTransition();
      });
      chipsHost.appendChild(btn);
    }

    function syncChips() {
      if (!chipsHost) return;
      var cats = availableCategories();
      var key = cats.join("|");
      if (key !== chipsKey) {
        chipsKey = key;
        chipsHost.textContent = "";
        if (!cats.length) {
          chipsHost.hidden = true;
        } else {
          chipsHost.hidden = false;
          addChip(t("js.portal.all-categories", null, "All categories"), "");
          for (var i = 0; i < cats.length; i++) addChip(categoryLabel(cats[i]), cats[i]);
        }
      }
      var buttons = chipsHost.querySelectorAll(".chip");
      for (var b = 0; b < buttons.length; b++) {
        var active = String(state.category || "") === String(buttons[b].getAttribute("data-category") || "");
        buttons[b].className = active ? "chip active" : "chip";
        buttons[b].setAttribute("aria-pressed", active ? "true" : "false");
      }
    }

    function syncPublishers() {
      if (!publisherFilter) return;
      var publishers = availablePublishers(allItems, metaIndex);
      var key = publishers.join("\u001f");
      if (key !== publishersKey) {
        publishersKey = key;
        publisherFilter.textContent = "";
        var all = document.createElement("option");
        all.value = "";
        all.textContent = t("js.portal.all-publishers", null, "All publishers");
        publisherFilter.appendChild(all);
        for (var i = 0; i < publishers.length; i++) {
          var opt = document.createElement("option");
          opt.value = publishers[i];
          opt.textContent = publishers[i];
          publisherFilter.appendChild(opt);
        }
        publisherFilter.disabled = publishers.length < 2;
      }
      var found = false;
      for (var j = 0; j < publisherFilter.options.length; j++) {
        if (publisherFilter.options[j].value === state.publisher) found = true;
      }
      publisherFilter.value = found ? state.publisher : "";
    }

    function applyPublisherAvailability() {
      if (!publisherFilter || !loaded || !metaIndex) return;
      var publishers = availablePublishers(allItems, metaIndex);
      if (state.publisher && publishers.indexOf(state.publisher) === -1) {
        state.publisher = "";
        replaceURL();
      }
    }

    function syncControls() {
      if (search) search.value = state.q;
      if (sortSelect) {
        var updatedOpt = sortSelect.querySelector('option[value="updated"]');
        if (updatedOpt) updatedOpt.disabled = !metaIndex;
        var wantSort = state.sort;
        if (wantSort === "updated" && !metaIndex) wantSort = "name";
        sortSelect.value = wantSort;
      }
      if (typeFilter && (typesFilled || state.type === "")) {
        var found = false;
        for (var i = 0; i < typeFilter.options.length; i++) {
          if (typeFilter.options[i].value === state.type) found = true;
        }
        typeFilter.value = found ? state.type : "";
      }
      syncPublishers();
      syncChips();
    }

    function applyMetaAvailability() {
      var cats = availableCategories();
      if (state.category && cats.indexOf(state.category) === -1) {
        state.category = "";
        replaceURL();
      }
      if (state.sort === "updated" && !metaIndex) {
        state.sort = "name";
        replaceURL();
      }
      applyPublisherAvailability();
      syncControls();
      if (loaded) render();
    }

    function loadMeta() {
      return fetchMetaIndex().then(function (meta) {
        metaIndex = meta;
        applyMetaAvailability();
        return meta;
      });
    }

    function currentURL() {
      return buildURL(window.location.pathname, window.location.search, state);
    }

    function pushURL() {
      try {
        window.history.pushState({ scrollY: window.scrollY || 0 }, "", currentURL());
      } catch (err) { /* ignore */ }
    }

    function replaceURL() {
      try {
        window.history.replaceState({ scrollY: window.scrollY || 0 }, "", currentURL());
      } catch (err) { /* ignore */ }
    }

    function saveScrollState() {
      try {
        var st = window.history.state;
        var next = {};
        if (st && typeof st === "object") {
          for (var k in st) {
            if (Object.prototype.hasOwnProperty.call(st, k)) next[k] = st[k];
          }
        }
        next.scrollY = window.scrollY || 0;
        window.history.replaceState(next, "", window.location.href);
      } catch (err) { /* ignore */ }
    }

    function restoreScrollOnce() {
      if (!firstRenderPending) return;
      firstRenderPending = false;
      var st = window.history.state;
      var y = st && typeof st.scrollY === "number" ? st.scrollY : 0;
      if (y > 0) {
        window.requestAnimationFrame(function () { scrollToInstant(y); });
      }
    }

    function rememberBeforeLeaving() {
      saveScrollState();
      saveHandoff(allItems);
      storageSet(sessionStore(), BACK_KEY, window.location.pathname + window.location.search);
    }

    function clearFilters() {
      state = { q: "", type: "", category: "", publisher: "", sort: "name" };
      visibleCount = PAGE_SIZE;
      syncControls();
      replaceURL();
      render();
    }

    function updateCount(total) {
      if (!count) return;
      var filtered = !!(state.q || state.type || state.category || state.publisher);
      count.textContent = filtered
        ? total + " of " + allItems.length + " apps"
        : allItems.length + (allItems.length === 1 ? " app" : " apps");
    }

    function catalogCard(item) {
      var link = document.createElement("a");
      link.className = "app-card";
      link.href = appHref(item.app_id);
      link.addEventListener("click", function (ev) {
        rememberBeforeLeaving();
        if (ev.metaKey || ev.ctrlKey || ev.shiftKey || ev.altKey || ev.button > 0) return;
        if (!isPreview() && !prefersReducedMotion() && supportsViewTransitions()) {
          var icon = link.querySelector(".app-icon");
          if (icon) icon.style.viewTransitionName = "app-icon";
        }
      });
      var head = el("div", "app-card-head");
      head.appendChild(iconNode(item.name, item.iconUrl, "app-icon"));
      var title = el("div", "app-title");
      title.appendChild(el("h3", "app-name", item.name));
      var meta = el("div", "app-meta");
      if (item.version) meta.appendChild(el("span", "pill", "v" + item.version));
      var size = formatSize(item.size);
      if (size) meta.appendChild(el("span", "", size));
      if (item.type && item.type !== "game") meta.appendChild(el("span", "", item.type));
      title.appendChild(meta);
      head.appendChild(title);
      link.appendChild(head);
      if (item.description) link.appendChild(el("p", "app-desc", item.description));
      var foot = el("div", "app-card-foot");
      foot.appendChild(el("span", "", t("js.portal.view-details", null, "View details")));
      foot.appendChild(el("span", "arrow", "→"));
      link.appendChild(foot);
      return link;
    }

    function renderWithTransition() {
      withViewTransition(render);
    }

    function catalogIndex() {
      var map = Object.create(null);
      for (var i = 0; i < allItems.length; i++) map[allItems[i].app_id] = allItems[i];
      return map;
    }

    function fetchFeatured() {
      return fetch("/api/v1/marketplace/featured.json", { headers: { Accept: "application/json" } })
        .then(function (res) {
          if (!res.ok) throw new Error("featured " + res.status);
          return res.json();
        })
        .then(function (doc) {
          featuredEntries = parseFeaturedDoc(doc);
          return featuredEntries;
        })
        .catch(function () {
          featuredEntries = [];
          return featuredEntries;
        });
    }

    function renderShelves() {
      if (!shelvesHost) return;
      var filtered = !!(state.q || state.type || state.category || state.publisher);
      if (!loaded || filtered) {
        shelvesHost.hidden = true;
        shelvesHost.textContent = "";
        return;
      }
      var byId = catalogIndex();
      var featured = [];
      for (var i = 0; i < featuredEntries.length; i++) {
        var item = byId[featuredEntries[i].app_id];
        if (item) featured.push({ item: item, blurb: featuredEntries[i].blurb });
      }
      var fresh = shelfNewItems(allItems, metaIndex, 6);
      shelvesHost.textContent = "";
      if (!featured.length && !fresh.length) {
        shelvesHost.hidden = true;
        return;
      }
      function shelf(id, title, nodes) {
        var sec = el("section", "shelf");
        sec.id = id;
        var head = el("div", "shelf-head");
        head.appendChild(el("h2", "shelf-title", title));
        var browse = el("a", "shelf-browse", t("js.portal.browse-all", null, "Browse all"));
        browse.href = "#catalog-list";
        head.appendChild(browse);
        sec.appendChild(head);
        var row = el("div", "shelf-row");
        for (var k = 0; k < nodes.length; k++) row.appendChild(nodes[k]);
        sec.appendChild(row);
        return sec;
      }
      if (featured.length) {
        var fNodes = [];
        for (var f = 0; f < featured.length; f++) {
          var wrap = el("div", "shelf-item");
          wrap.appendChild(catalogCard(featured[f].item));
          if (featured[f].blurb) wrap.appendChild(el("p", "shelf-blurb", featured[f].blurb));
          fNodes.push(wrap);
        }
        shelvesHost.appendChild(shelf("shelf-featured", "Featured", fNodes));
      }
      if (fresh.length) {
        var nNodes = [];
        for (var n = 0; n < fresh.length; n++) nNodes.push(catalogCard(fresh[n]));
        shelvesHost.appendChild(shelf("shelf-new", "New", nNodes));
      }
      shelvesHost.hidden = false;
    }

    function render() {
      if (!loaded) return;
      renderShelves();
      syncChips();
      var visible = computeVisible(allItems, state, metaIndex);
      if (visibleCount < PAGE_SIZE) visibleCount = PAGE_SIZE;
      var shown = visible.slice(0, visibleCount);
      updateCount(visible.length);
      gridHost.textContent = "";
      if (allItems.length === 0) {
        showState(gridHost, t("js.publisher.no-apps-yet", null, "No apps yet"), t("js.portal.the-store-catalog-is-empty-right", null, "The store catalog is empty right now. Check back soon."));
        if (loadMore) loadMore.hidden = true;
        return;
      }
      if (visible.length === 0) {
        var clearBtn = el("button", "btn btn-primary", t("js.portal.clear-filters", null, "Clear filters"));
        clearBtn.type = "button";
        clearBtn.addEventListener("click", clearFilters);
        showState(gridHost, t("js.portal.no-matches", null, "No matches"), t("js.portal.no-apps-match-your-search-try-a", null, "No apps match your search. Try a different name or clear the filters."), [clearBtn]);
        if (loadMore) loadMore.hidden = true;
        return;
      }
      var grid = el("div", "catalog-grid");
      for (var i = 0; i < shown.length; i++) grid.appendChild(catalogCard(shown[i]));
      gridHost.appendChild(grid);
      if (loadMore) {
        var remaining = visible.length - shown.length;
        loadMore.hidden = remaining <= 0;
        loadMore.textContent = remaining > 0 ? "Load more (" + remaining + " left)" : "Load more";
      }
    }

    function fillTypes(items) {
      if (!typeFilter) return;
      var types = [];
      for (var i = 0; i < items.length; i++) {
        if (types.indexOf(items[i].type) === -1) types.push(items[i].type);
      }
      typeFilter.textContent = "";
      var all = document.createElement("option");
      all.value = "";
      all.textContent = t("js.portal.all-types", null, "All types");
      typeFilter.appendChild(all);
      types.sort();
      for (var j = 0; j < types.length; j++) {
        var opt = document.createElement("option");
        opt.value = types[j];
        opt.textContent = types[j].charAt(0).toUpperCase() + types[j].slice(1);
        typeFilter.appendChild(opt);
      }
      typeFilter.disabled = types.length < 2;
      typesFilled = true;
      var found = false;
      for (var k = 0; k < typeFilter.options.length; k++) {
        if (typeFilter.options[k].value === state.type) found = true;
      }
      if (!found) state.type = "";
      typeFilter.value = state.type;
    }

    function applyCatalog(rawItems, generatedAt, skipped) {
      var collapsed = collapseLatest(rawItems);
      allItems = sortItems(collapsed.items, "name");
      loaded = true;
      fillTypes(allItems);
      applyPublisherAvailability();
      syncControls();
      var badCount = (skipped || 0) + collapsed.skipped;
      if (badCount > 0) {
        setNotice(badCount + " catalog " + (badCount === 1 ? "entry" : "entries") + " could not be shown.");
      } else {
        setNotice("");
      }
      setCatalogGenerated(generatedAt);
      render();
      restoreScrollOnce();
    }

    function cacheAndApply(url, res) {
      writeCache(url, {
        etag: res.etag, bodyHash: res.bodyHash, generatedAt: res.generatedAt, items: res.rawItems
      });
      setOffline(false);
      applyCatalog(res.rawItems, res.generatedAt, 0);
    }

    function revalidate(url, cached) {
      fetchCatalog(cached.etag).then(function (res) {
        if (res.notModified) {
          setOffline(false);
          return;
        }
        setOffline(false);
        if (res.bodyHash === cached.bodyHash) {
          if (res.generatedAt) setCatalogGenerated(res.generatedAt);
          return;
        }
        cacheAndApply(url, res);
      }).catch(function () {
        setOffline(true);
      });
    }

    function load() {
      var url = catalogUrl();
      var cached = readCache(url);
      if (cached) {
        applyCatalog(cached.items, cached.generatedAt, 0);
        revalidate(url, cached);
        return;
      }
      renderSkeletons(gridHost, 6);
      if (count) count.textContent = "";
      // Wait for the metadata index before painting the grid so the category
      // chip row does not shift the layout after first render (CLS).
      Promise.all([fetchCatalog(""), metaPromise || Promise.resolve(null), featuredPromise || Promise.resolve(null)]).then(function (results) {
        var res = results[0];
        if (res.notModified) return;
        cacheAndApply(url, res);
      }).catch(function () {
        if (count) count.textContent = "";
        showState(gridHost, t("js.portal.store-unavailable", null, "Store unavailable"), t("js.portal.the-playos-store-catalog-could-n", null, "The PlayOS Store catalog could not be loaded. Check your connection and try again."),
          [retryButton(load)]);
      });
    }

    if (search) {
      search.addEventListener("input", function () {
        state.q = String(search.value || "").trim();
        visibleCount = PAGE_SIZE;
        replaceURL();
        render();
      });
    }
    if (typeFilter) {
      typeFilter.addEventListener("change", function () {
        state.type = typeFilter.value;
        visibleCount = PAGE_SIZE;
        pushURL();
        renderWithTransition();
      });
    }
    if (publisherFilter) {
      publisherFilter.addEventListener("change", function () {
        state.publisher = sanitizePublisher(publisherFilter.value);
        visibleCount = PAGE_SIZE;
        pushURL();
        renderWithTransition();
      });
    }
    if (sortSelect) {
      sortSelect.addEventListener("change", function () {
        var v = sortSelect.value;
        if (v === "updated" && !metaIndex) v = "name";
        state.sort = SORTS.indexOf(v) !== -1 ? v : "name";
        visibleCount = PAGE_SIZE;
        pushURL();
        renderWithTransition();
      });
    }
    if (loadMore) {
      loadMore.addEventListener("click", function () {
        visibleCount += PAGE_SIZE;
        render();
      });
    }
    window.addEventListener("popstate", function (ev) {
      state = readURLState(window.location.search);
      visibleCount = PAGE_SIZE;
      syncControls();
      if (loaded) render();
      var y = ev.state && typeof ev.state.scrollY === "number" ? ev.state.scrollY : 0;
      window.requestAnimationFrame(function () { scrollToInstant(y); });
    });
    window.addEventListener("pagehide", function () {
      if (loaded) saveScrollState();
    });

    syncControls();
    metaPromise = loadMeta();
    featuredPromise = fetchFeatured();
    load();
    featuredPromise.then(function () {
      if (loaded) render();
    });
  }

  /* ---------- App detail page ---------- */

  function currentAppId() {
    var params = new URLSearchParams(window.location.search);
    var id = params.get("id");
    if (id) return id;
    var match = window.location.pathname.match(/^\/app\/([^/]+)\/?$/);
    if (match) {
      try { return decodeURIComponent(match[1]); } catch (err) { return ""; }
    }
    return "";
  }

  function setBackLink() {
    var back = document.getElementById("back-link");
    if (!back) return;
    var saved = storageGet(sessionStore(), BACK_KEY);
    if (saved && saved.charAt(0) === "/" && saved.slice(0, 2) !== "//") back.href = saved;
  }

  function showNotFound(host) {
    document.title = t("js.portal.app-not-found-playos-store", null, "App not found — PlayOS Store");
    var back = document.createElement("a");
    back.className = "btn btn-ghost";
    back.href = "/";
    back.textContent = t("js.portal.back-to-the-store", null, "Back to the store");
    showState(host, t("js.portal.app-not-found", null, "App not found"), t("js.portal.this-app-is-not-in-the-playos-st", null, "This app is not in the PlayOS Store catalog. It may have been unpublished or the link may be wrong."),
      [back]);
  }

  function infoCell(label, value, mono, id) {
    var cell = el("div", "info-cell");
    cell.appendChild(el("span", "label", label));
    var val = el("span", "value" + (mono ? " mono" : ""), value);
    if (id) val.id = id;
    cell.appendChild(val);
    return cell;
  }

  function infoLinkCell(label, url, display) {
    var cell = el("div", "info-cell");
    cell.appendChild(el("span", "label", label));
    var href = safeLinkUrl(url);
    if (href) {
      var a = el("a", "value", display || url);
      a.href = href;
      a.target = "_blank";
      a.rel = "noopener noreferrer";
      cell.appendChild(a);
    } else {
      cell.appendChild(el("span", "value", display || url || ""));
    }
    return cell;
  }

  function formatDate(iso) {
    if (!iso || typeof iso !== "string") return "";
    return iso.slice(0, 10);
  }

  function findVersion(versions, want) {
    if (!Array.isArray(versions)) return null;
    for (var i = 0; i < versions.length; i++) {
      if (versions[i].version === want) return versions[i];
    }
    return null;
  }

  function copyText(text) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      return navigator.clipboard.writeText(text);
    }
    return new Promise(function (resolve, reject) {
      var area = document.createElement("textarea");
      area.value = text;
      area.setAttribute("readonly", "");
      area.style.position = "fixed";
      area.style.opacity = "0";
      document.body.appendChild(area);
      area.select();
      try {
        document.execCommand("copy") ? resolve() : reject(new Error("copy failed"));
      } catch (err) {
        reject(err);
      }
      document.body.removeChild(area);
    });
  }

  function copyButton(text, label) {
    var btn = el("button", "copy-btn", label || "Copy");
    btn.type = "button";
    btn.addEventListener("click", function () {
      if (!text) return;
      copyText(text).then(function () {
        btn.textContent = t("js.site.copied", null, "Copied");
        window.setTimeout(function () { btn.textContent = label || "Copy"; }, 1600);
      }).catch(function () {
        btn.textContent = t("js.site.copy-failed", null, "Copy failed");
        window.setTimeout(function () { btn.textContent = label || "Copy"; }, 1600);
      });
    });
    return btn;
  }

  /* -- screenshot lightbox (keyboard accessible, focus trap, Escape) -- */

  var lightbox = null;

  function buildLightbox() {
    if (lightbox) return lightbox;
    var box = el("div", "lightbox");
    box.id = "shot-lightbox";
    box.setAttribute("role", "dialog");
    box.setAttribute("aria-modal", "true");
    box.setAttribute("aria-label", t("js.portal.screenshot-viewer", null, "Screenshot viewer"));
    box.hidden = true;
    var inner = el("div", "lightbox-inner");
    var close = el("button", "lightbox-close", "\u00d7");
    close.type = "button";
    close.setAttribute("aria-label", t("js.portal.close-screenshot-viewer", null, "Close screenshot viewer"));
    var img = document.createElement("img");
    img.className = "lightbox-img";
    img.alt = "";
    var cap = el("p", "lightbox-caption");
    var controls = el("div", "lightbox-controls");
    var prev = el("button", "lightbox-prev", "\u2039");
    prev.type = "button";
    prev.setAttribute("aria-label", t("page.index.previous-screenshot", null, "Previous screenshot"));
    var next = el("button", "lightbox-next", "\u203a");
    next.type = "button";
    next.setAttribute("aria-label", t("page.index.next-screenshot", null, "Next screenshot"));
    controls.appendChild(prev);
    controls.appendChild(next);
    inner.appendChild(close);
    inner.appendChild(img);
    inner.appendChild(controls);
    inner.appendChild(cap);
    box.appendChild(inner);
    document.body.appendChild(box);

    var state = { shots: [], index: 0, trigger: null };

    function show(i) {
      if (!state.shots.length) return;
      state.index = ((i % state.shots.length) + state.shots.length) % state.shots.length;
      var shot = state.shots[state.index];
      img.src = shot.src;
      img.alt = shot.alt;
      cap.textContent = shot.alt || "";
    }
    function closeBox() {
      box.hidden = true;
      img.src = "";
      var trig = state.trigger;
      state.trigger = null;
      if (trig && typeof trig.focus === "function") {
        try { trig.focus(); } catch (err) { /* ignore */ }
      }
    }
    close.addEventListener("click", closeBox);
    prev.addEventListener("click", function () { show(state.index - 1); });
    next.addEventListener("click", function () { show(state.index + 1); });
    box.addEventListener("click", function (ev) { if (ev.target === box) closeBox(); });
    box.addEventListener("keydown", function (ev) {
      if (ev.key === "Escape") { ev.preventDefault(); closeBox(); return; }
      if (ev.key === "ArrowLeft") { ev.preventDefault(); show(state.index - 1); return; }
      if (ev.key === "ArrowRight") { ev.preventDefault(); show(state.index + 1); return; }
      if (ev.key === "Tab") {
        var f = [close, prev, next];
        var idx = f.indexOf(document.activeElement);
        ev.preventDefault();
        if (ev.shiftKey) idx = idx <= 0 ? f.length - 1 : idx - 1;
        else idx = idx === -1 || idx >= f.length - 1 ? 0 : idx + 1;
        f[idx].focus();
      }
    });
    lightbox = {
      open: function (shots, index, trigger) {
        state.shots = shots;
        state.trigger = trigger || null;
        box.hidden = false;
        show(index);
        close.focus();
      }
    };
    return lightbox;
  }

  function openLightbox(shots, index, trigger) {
    buildLightbox().open(shots, index, trigger);
  }

  /* -- rich detail builders -- */

  function detailSection(title, className) {
    var sec = el("section", "detail-section" + (className ? " " + className : ""));
    sec.appendChild(el("h2", "detail-section-title", title));
    return sec;
  }

  function breadcrumbNode(item) {
    var nav = el("nav", "breadcrumb");
    nav.setAttribute("aria-label", t("js.portal.breadcrumb", null, "Breadcrumb"));
    var store = el("a", "", t("page.index.store", null, "Store"));
    store.href = catalogHref({});
    nav.appendChild(store);
    var sep1 = el("span", "", "/");
    sep1.setAttribute("aria-hidden", "true");
    nav.appendChild(sep1);
    var typ = item.type || "game";
    var typeLabel = typ.charAt(0).toUpperCase() + typ.slice(1);
    var typeLink = el("a", "", typeLabel);
    typeLink.href = catalogHref({ type: typ });
    nav.appendChild(typeLink);
    var sep2 = el("span", "", "/");
    sep2.setAttribute("aria-hidden", "true");
    nav.appendChild(sep2);
    var cur = el("span", "", item.name);
    cur.setAttribute("aria-current", "page");
    nav.appendChild(cur);
    return nav;
  }

  function renderScreenshots(metadata, item) {
    if (!metadata || !Array.isArray(metadata.screenshots)) return null;
    var host = (typeof window !== "undefined" && window.location) ? window.location.host : "";
    var shots = [];
    for (var i = 0; i < metadata.screenshots.length && shots.length < 8; i++) {
      var src = safeScreenshotUrl(metadata.screenshots[i], host);
      if (src) shots.push({ src: src, alt: item.name + " screenshot " + (shots.length + 1) });
    }
    if (!shots.length) return null;
    for (var a = 0; a < shots.length; a++) {
      shots[a].alt = item.name + " screenshot " + (a + 1) + " of " + shots.length;
    }
    var sec = detailSection("Screenshots", "screenshots");
    var grid = el("div", "shot-grid");
    for (var j = 0; j < shots.length; j++) {
      (function (n) {
        var btn = document.createElement("button");
        btn.type = "button";
        btn.className = "shot";
        btn.setAttribute("aria-label", "Open screenshot " + (n + 1) + " of " + shots.length);
        var img = document.createElement("img");
        img.src = shots[n].src;
        img.alt = shots[n].alt;
        img.loading = "lazy";
        img.decoding = "async";
        img.referrerPolicy = "no-referrer";
        btn.appendChild(img);
        btn.addEventListener("click", function () { openLightbox(shots, n, btn); });
        grid.appendChild(btn);
      })(j);
    }
    sec.appendChild(grid);
    return sec;
  }

  function renderVersionHistory(versions, current) {
    if (!Array.isArray(versions) || !versions.length) return null;
    var sorted = versions.slice().sort(function (a, b) {
      return versionCompare(b.version, a.version);
    });
    var sec = detailSection("Version history", "versions");
    var list = el("ul", "version-list");
    for (var i = 0; i < sorted.length; i++) {
      var v = sorted[i];
      var li = el("li", "version-item" + (v.version === current ? " current" : ""));
      li.appendChild(el("span", "version-name", "v" + v.version));
      var when = formatDate(v.published_at);
      if (when) li.appendChild(el("span", "", when));
      if (v.channels && v.channels.length) li.appendChild(el("span", "pill", v.channels.join(" \u00b7 ")));
      var vSize = formatSize(v.size);
      if (vSize) li.appendChild(el("span", "", vSize));
      if (v.version === current) li.appendChild(el("span", "pill", t("js.portal.current", null, "current")));
      list.appendChild(li);
    }
    sec.appendChild(list);
    return sec;
  }

  function renderRelated(item, items, metaIndex) {
    if (!Array.isArray(items) || items.length < 2) return [];
    var currentMeta = metaIndex ? metaIndex[item.app_id] : null;
    var publisher = currentMeta && currentMeta.publisher ? currentMeta.publisher : "";
    var samePublisher = [];
    var others = [];
    for (var i = 0; i < items.length; i++) {
      var it = items[i];
      if (!it || it.app_id === item.app_id) continue;
      var m = metaIndex ? metaIndex[it.app_id] : null;
      if (publisher && m && m.publisher === publisher) samePublisher.push(it);
      else others.push(it);
    }
    samePublisher.sort(nameCompare);
    others.sort(nameCompare);
    var out = [];
    function build(title, list) {
      if (!list.length) return null;
      var sec = detailSection(title, "related");
      var grid = el("div", "related-grid");
      for (var j = 0; j < list.length && j < 6; j++) {
        var it = list[j];
        var a = el("a", "related-card");
        a.href = appHref(it.app_id);
        a.appendChild(iconNode(it.name, it.iconUrl, "related-icon"));
        var body = el("span", "related-body");
        body.appendChild(el("span", "related-name", it.name));
        var bits = [];
        var rm = metaIndex ? metaIndex[it.app_id] : null;
        if (rm && rm.publisher) bits.push(rm.publisher);
        if (it.version) bits.push("v" + it.version);
        if (bits.length) body.appendChild(el("span", "related-meta", bits.join(" \u00b7 ")));
        a.appendChild(body);
        grid.appendChild(a);
      }
      sec.appendChild(grid);
      return sec;
    }
    var pubSec = build("More from this publisher", samePublisher);
    if (pubSec) out.push(pubSec);
    var otherSec = build("Other apps", others);
    if (otherSec) out.push(otherSec);
    return out;
  }

  function renderDetail(host, item, extra) {
    document.title = item.name + " \u2014 PlayOS Store";
    host.textContent = "";
    host.appendChild(breadcrumbNode(item));

    var metadata = extra && extra.detail ? extra.detail : null;
    var metaIndex = extra && extra.metaIndex ? extra.metaIndex : null;
    var items = extra && Array.isArray(extra.items) ? extra.items : [];
    var publisher = (metadata && metadata.publisher) ||
      (metaIndex && metaIndex[item.app_id] && metaIndex[item.app_id].publisher) || "";

    var card = el("div", "detail-card");
    // The fresh meta.json icon_url (latest published version) wins over a stale
    // catalog item handed over from the listing, so a re-published icon shows.
    var metaEntry = metaIndex ? metaIndex[item.app_id] : null;
    var detailIconUrl = (metaEntry && metaEntry.icon_url) ? metaEntry.icon_url : item.iconUrl;
    card.appendChild(iconNode(item.name, detailIconUrl, "detail-icon"));
    var body = el("div", "");

    var head = el("div", "detail-head");
    head.appendChild(el("h1", "detail-title", item.name));
    var badges = el("div", "detail-badges");
    if (item.version) badges.appendChild(el("span", "badge", "version " + item.version));
    var size = formatSize(item.size);
    if (size) badges.appendChild(el("span", "badge", size));
    var storeBadge = el("span", "badge", storeBadgeText());
    storeBadge.id = "store-badge";
    badges.appendChild(storeBadge);
    if (item.min_api !== undefined && item.min_api !== null && item.min_api !== "") {
      badges.appendChild(el("span", "badge", "API " + item.min_api));
    }
    body.appendChild(head);
    if (publisher) {
      var byLine = el("p", "detail-publisher", t("js.portal.by", null, "By "));
      var publisherLink = el("a", "", publisher);
      publisherLink.href = catalogHref({ publisher: sanitizePublisher(publisher) });
      byLine.appendChild(publisherLink);
      body.appendChild(byLine);
    }
    if (metadata && Array.isArray(metadata.categories) && metadata.categories.length) {
      var chipRow = el("div", "detail-chips");
      for (var c = 0; c < metadata.categories.length; c++) {
        var chipLink = el("a", "chip chip-static", categoryLabel(metadata.categories[c]));
        chipLink.href = catalogHref({ category: metadata.categories[c] });
        chipRow.appendChild(chipLink);
      }
      body.appendChild(chipRow);
    }
    body.appendChild(badges);

    if (item.description) body.appendChild(el("p", "detail-desc", item.description));
    if (metadata && metadata.long_description) {
      body.appendChild(el("p", "detail-long", metadata.long_description));
    }

    // Install guidance is the primary action; sideload is a disclosure.
    var install = el("div", "install-panel");
    install.appendChild(el("h2", "", t("js.portal.install-on-your-playos-device", null, "Install on your PlayOS device")));
    var installText = el("p", "", t("js.portal.open-the-playos-store-on-your-ha", null, "Open the PlayOS Store on your handheld and search for "));
    installText.appendChild(el("strong", "", item.name));
    installText.appendChild(document.createTextNode("."));
    install.appendChild(installText);
    body.appendChild(install);

    var detailsEl = document.createElement("details");
    detailsEl.className = "sideload";
    detailsEl.appendChild(el("summary", "", t("js.portal.sideload-developer-download", null, "Sideload / developer download")));
    var sbody = el("div", "sideload-body");
    var actions = el("div", "sideload-actions");
    if (item.packageUrl) {
      var dl = document.createElement("a");
      dl.className = "btn btn-primary";
      dl.href = item.packageUrl;
      dl.setAttribute("download", "");
      dl.textContent = t("js.portal.download-gpk", null, "Download .gpk");
      actions.appendChild(dl);
    }
    var backLink = document.createElement("a");
    backLink.className = "btn btn-ghost";
    backLink.href = catalogHref({});
    backLink.textContent = t("js.portal.back-to-the-store", null, "Back to the store");
    actions.appendChild(backLink);
    sbody.appendChild(actions);
    if (item.sha256) {
      var shaRow = el("div", "sideload-code");
      shaRow.appendChild(el("code", "", item.sha256));
      shaRow.appendChild(copyButton(item.sha256, "Copy SHA-256"));
      sbody.appendChild(shaRow);
    }
    var verifyRow = el("div", "sideload-code");
    verifyRow.appendChild(el("code", "", "playos pkg verify " + item.app_id + "-" + (item.version || "1.0.0") + ".gpk"));
    sbody.appendChild(verifyRow);
    detailsEl.appendChild(sbody);
    body.appendChild(detailsEl);

    var shots = renderScreenshots(metadata, item);
    if (shots) body.appendChild(shots);

    var currentVersion = metadata ? findVersion(metadata.versions, item.version) : null;
    if (currentVersion && currentVersion.release_notes) {
      var notesSec = detailSection("Release notes", "release-notes-section");
      notesSec.appendChild(el("p", "release-notes", currentVersion.release_notes));
      body.appendChild(notesSec);
    }
    var history = metadata ? renderVersionHistory(metadata.versions, item.version) : null;
    if (history) body.appendChild(history);

    var grid = el("div", "info-grid");
    grid.appendChild(infoCell("App ID", item.app_id, true));
    grid.appendChild(infoCell("Version", item.version || "\u2014", false));
    grid.appendChild(infoCell("Size", size || "\u2014", false));
    grid.appendChild(infoCell("Type", item.type || "game", false));
    if (item.min_api !== undefined && item.min_api !== null && item.min_api !== "") {
      grid.appendChild(infoCell("Minimum API", String(item.min_api), false));
    }
    if (currentVersion && currentVersion.architecture) {
      grid.appendChild(infoCell("Architecture", currentVersion.architecture, false));
    }
    grid.appendChild(infoCell("Source", storeInfo ? storeInfo.name : "PlayOS Store", false, "detail-source"));
    if (metadata && metadata.homepage) {
      grid.appendChild(infoLinkCell("Homepage", metadata.homepage, metadata.homepage));
    }
    var licenseText = (metadata && metadata.license) ? metadata.license : "License not specified";
    grid.appendChild(infoLinkCell("License", "https://playos.dev/licenses.html", licenseText));
    if (item.sha256) grid.appendChild(infoCell("Package SHA-256", item.sha256, true));
    body.appendChild(grid);

    body.appendChild(el("p", "detail-note",
      t("js.portal.install-from-the-playos-store-on", null, "Install from the PlayOS Store on your PlayOS device. Downloads are signed .gpk packages verified by the store key.")));

    card.appendChild(body);
    host.appendChild(card);
    applyStoreInfo(storeInfo);
    var related = renderRelated(item, items, metaIndex);
    for (var r = 0; r < related.length; r++) host.appendChild(related[r]);
  }

  var detailToken = 0;

  function enrichDetail(host, item, items) {
    var token = ++detailToken;
    Promise.all([fetchAppDetail(item.app_id), fetchMetaIndex()]).then(function (res) {
      if (token !== detailToken) return;
      var detail = res[0];
      var metaIndex = res[1];
      if (!detail && !metaIndex) return;
      renderDetail(host, item, { detail: detail, metaIndex: metaIndex, items: items });
    });
  }

  function loadDeepLink(host, appId, url, cached) {
    showState(host, t("js.portal.loading-app", null, "Loading app\u2026"), t("store.app.fetching-details-from-the-playos", null, "Fetching details from the PlayOS Store catalog."));
    var etag = cached ? cached.etag : "";
    fetchCatalog(etag).then(function (res) {
      var rawItems;
      var generatedAt;
      if (res.notModified) {
        if (!cached) throw new Error("Unexpected catalog response");
        rawItems = cached.items;
        generatedAt = cached.generatedAt;
      } else {
        writeCache(url, {
          etag: res.etag, bodyHash: res.bodyHash, generatedAt: res.generatedAt, items: res.rawItems
        });
        rawItems = res.rawItems;
        generatedAt = res.generatedAt;
      }
      var collapsed = collapseLatest(rawItems);
      var item = findItem(collapsed.items, appId);
      if (!item) { showNotFound(host); return; }
      setOffline(false);
      setCatalogGenerated(generatedAt);
      renderDetail(host, item);
      enrichDetail(host, item, collapsed.items);
    }).catch(function () {
      showState(host, t("js.portal.store-unavailable", null, "Store unavailable"), t("js.portal.the-playos-store-catalog-could-n", null, "The PlayOS Store catalog could not be loaded. Check your connection and try again."),
        [retryButton(function () { loadDeepLink(host, appId, url, cached); })]);
    });
  }

  // Revalidate the cached catalog for a detail page and re-render when the app's
  // newest published version changed (e.g. a stale handoff/cache item).
  function revalidateDetailCatalog(host, appId, url, cached) {
    var etag = cached ? cached.etag : "";
    fetchCatalog(etag).then(function (res) {
      if (res.notModified) {
        setOffline(false);
        if (res.generatedAt) setCatalogGenerated(res.generatedAt);
        return;
      }
      setOffline(false);
      if (cached && res.bodyHash === cached.bodyHash) {
        if (res.generatedAt) setCatalogGenerated(res.generatedAt);
        return;
      }
      writeCache(url, {
        etag: res.etag, bodyHash: res.bodyHash, generatedAt: res.generatedAt, items: res.rawItems
      });
      var nextCollapsed = collapseLatest(res.rawItems);
      var nextItem = findItem(nextCollapsed.items, appId);
      if (!nextItem) return;
      if (res.generatedAt) setCatalogGenerated(res.generatedAt);
      renderDetail(host, nextItem);
      enrichDetail(host, nextItem, nextCollapsed.items);
    }).catch(function () {
      setOffline(true);
    });
  }

  function initAppPage() {
    var host = document.getElementById("app-detail");
    if (!host) return;
    var appId = currentAppId();
    if (!appId || !APP_ID_RE.test(appId)) {
      showNotFound(host);
      return;
    }
    // Canonical URL: /app.html?id= forwards to /app/<id> (preview mode stays on app.html;
    // the server also returns a 302 for that route on marketplaced).
    if (window.location.pathname === "/app.html" && !isPreview()) {
      window.location.replace("/app/" + encodeURIComponent(appId));
      return;
    }
    setBackLink();

    var handoff = readHandoff();
    if (handoff) {
      var handed = findItem(handoff.items, appId);
      if (handed) {
        renderDetail(host, handed);
        enrichDetail(host, handed, handoff.items);
        revalidateDetailCatalog(host, appId, catalogUrl(), readCache(catalogUrl()));
        return;
      }
    }

    var url = catalogUrl();
    var cached = readCache(url);
    if (cached) {
      var collapsed = collapseLatest(cached.items);
      var cachedItem = findItem(collapsed.items, appId);
      if (cachedItem) {
        setCatalogGenerated(cached.generatedAt);
        renderDetail(host, cachedItem);
        enrichDetail(host, cachedItem, collapsed.items);
        revalidateDetailCatalog(host, appId, url, cached);
        return;
      }
    }
    loadDeepLink(host, appId, url, cached);
  }

  /* ---------- Boot ---------- */

  function registerServiceWorker() {
    if (typeof navigator === "undefined" || !("serviceWorker" in navigator)) return;
    if (window.location.protocol !== "https:" && window.location.hostname !== "localhost" &&
        window.location.hostname !== "127.0.0.1") return;
    if (isPreview()) return;
    var register = function () {
      navigator.serviceWorker.register("/sw.js").catch(function () {});
    };
    if (document.readyState === "complete") register();
    else window.addEventListener("load", register);
  }

  function boot() {
    var page = document.body.getAttribute("data-page");
    rewriteAuthLinks();
    registerServiceWorker();
    loadStoreInfo().then(applyStoreInfo);
    if (page === "app") {
      initAppPage();
    }
    loadSession().then(function (result) {
      if (page === "catalog") {
        if (result.ok && result.session && result.session.authenticated) {
          showCatalog();
        } else if (!result.ok && readCache(catalogUrl())) {
          showCatalog();
        } else {
          showStoreFront(signinUrl(), signupUrl());
        }
      }
    });
  }

  /* Exported for the Node logic tests (no DOM access needed). */
  var exportsApi = {
    APP_ID_RE: APP_ID_RE,
    PAGE_SIZE: PAGE_SIZE,
    SORTS: SORTS,
    versionCompare: versionCompare,
    normalizeItem: normalizeItem,
    collapseLatest: collapseLatest,
    sortItems: sortItems,
    computeVisible: computeVisible,
    availablePublishers: availablePublishers,
    readURLState: readURLState,
    buildURL: buildURL,
    parseCache: parseCache,
    cacheKey: cacheKey,
    fnv1a: fnv1a,
    isPublisherRole: isPublisherRole,
    isEarlybirdSession: isEarlybirdSession,
    formatSize: formatSize,
    parseMetaDoc: parseMetaDoc,
    parseAppDetail: parseAppDetail,
    safeScreenshotUrl: safeScreenshotUrl,
    safeLinkUrl: safeLinkUrl,
    parseStoreInfo: parseStoreInfo,
    parseFeaturedDoc: parseFeaturedDoc,
    shelfNewItems: shelfNewItems,
    storeAccent: storeAccent,
    storeDescription: storeDescription,
    storeHomepage: storeHomepage,
    storeLogoUrl: storeLogoUrl,
    CANONICAL_CATEGORIES: CANONICAL_CATEGORIES,
    categoryLabel: categoryLabel
  };
  if (typeof module !== "undefined" && module.exports) {
    module.exports = exportsApi;
  }

  if (typeof document !== "undefined" && typeof window !== "undefined") {
    var startPortal = function () {
      var api = window.PlayOSI18n;
      if (api && api.ready && typeof api.ready.then === "function") {
        api.ready.then(boot);
      } else {
        boot();
      }
    };
    if (document.readyState === "loading") {
      document.addEventListener("DOMContentLoaded", startPortal);
    } else {
      startPortal();
    }
  }
})();

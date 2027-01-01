/* PlayOS Store player portal — catalog browse, app detail and PlayOSUniverse
 * sign-in state (Sprint 133, extended by Sprint 142).
 *
 * Static, dependency-free. URL query state (?q=&type=&sort=), localStorage
 * catalog cache with ETag revalidation, sessionStorage hand-off between the
 * grid and the detail page, canonical /app/<app_id> URLs, a session-aware
 * account menu with a Publisher link, and store identity from /store.
 * All catalog strings render with textContent and URLs are validated. */
(function () {
  "use strict";

  var APP_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/;
  var ALLOWED_STORE_HOSTS = ["store.playos.dev"];
  var PAGE_SIZE = 24;
  var SORTS = ["name", "size"];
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

  function sortItems(items, sort) {
    var copy = items.slice();
    if (sort === "size") {
      copy.sort(function (a, b) {
        var as = Number(a.size) || 0;
        var bs = Number(b.size) || 0;
        if (as !== bs) return as - bs;
        return nameCompare(a, b);
      });
    } else {
      copy.sort(nameCompare);
    }
    return copy;
  }

  function computeVisible(items, state) {
    var query = String((state && state.q) || "").trim().toLowerCase();
    var type = (state && state.type) || "";
    var visible = [];
    for (var i = 0; i < items.length; i++) {
      var item = items[i];
      if (type && item.type !== type) continue;
      if (query) {
        var haystack = (item.name + " " + item.app_id + " " + item.description).toLowerCase();
        if (haystack.indexOf(query) === -1) continue;
      }
      visible.push(item);
    }
    return sortItems(visible, state && state.sort);
  }

  function readURLState(search) {
    var params = new URLSearchParams(search || "");
    var sort = params.get("sort");
    if (SORTS.indexOf(sort) === -1) sort = "name";
    return {
      q: (params.get("q") || "").trim(),
      type: params.get("type") || "",
      sort: sort
    };
  }

  function buildURL(pathname, search, state) {
    var params = new URLSearchParams(search || "");
    if (state.q) params.set("q", state.q); else params.delete("q");
    if (state.type) params.set("type", state.type); else params.delete("type");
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
      var info = {
        store_id: typeof data.store_id === "string" && data.store_id ? data.store_id : "official",
        name: typeof data.name === "string" && data.name ? data.name : "PlayOS Store",
        fingerprint: typeof data.public_key_fingerprint === "string" ? data.public_key_fingerprint : ""
      };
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
    storeInfo = info || { store_id: "official", name: "PlayOS Store", fingerprint: "" };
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
        var publisher = el("a", "", "Publisher console");
        publisher.href = authOrigin() + "/publisher";
        publisher.setAttribute("role", "menuitem");
        menu.appendChild(publisher);
      }
      var logout = el("a", "", "Log out");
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
    signin.textContent = "Sign in";
    area.appendChild(signin);
    var signup = document.createElement("a");
    signup.className = "nav-cta";
    signup.href = signupUrl();
    signup.textContent = "Sign up";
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
    var sortSelect = document.getElementById("sort-select");
    var count = document.getElementById("result-count");
    var loadMore = document.getElementById("load-more");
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

    function syncControls() {
      if (search) search.value = state.q;
      if (sortSelect) sortSelect.value = state.sort;
      if (typeFilter && (typesFilled || state.type === "")) {
        var found = false;
        for (var i = 0; i < typeFilter.options.length; i++) {
          if (typeFilter.options[i].value === state.type) found = true;
        }
        typeFilter.value = found ? state.type : "";
      }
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
      state = { q: "", type: "", sort: "name" };
      visibleCount = PAGE_SIZE;
      syncControls();
      replaceURL();
      render();
    }

    function updateCount(total) {
      if (!count) return;
      var filtered = !!(state.q || state.type);
      count.textContent = filtered
        ? total + " of " + allItems.length + " apps"
        : allItems.length + (allItems.length === 1 ? " app" : " apps");
    }

    function catalogCard(item) {
      var link = document.createElement("a");
      link.className = "app-card";
      link.href = appHref(item.app_id);
      link.addEventListener("click", rememberBeforeLeaving);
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
      foot.appendChild(el("span", "", "View details"));
      foot.appendChild(el("span", "arrow", "→"));
      link.appendChild(foot);
      return link;
    }

    function render() {
      if (!loaded) return;
      var visible = computeVisible(allItems, state);
      if (visibleCount < PAGE_SIZE) visibleCount = PAGE_SIZE;
      var shown = visible.slice(0, visibleCount);
      updateCount(visible.length);
      gridHost.textContent = "";
      if (allItems.length === 0) {
        showState(gridHost, "No apps yet", "The store catalog is empty right now. Check back soon.");
        if (loadMore) loadMore.hidden = true;
        return;
      }
      if (visible.length === 0) {
        var clearBtn = el("button", "btn btn-primary", "Clear filters");
        clearBtn.type = "button";
        clearBtn.addEventListener("click", clearFilters);
        showState(gridHost, "No matches", "No apps match your search. Try a different name or clear the filters.", [clearBtn]);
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
      all.textContent = "All types";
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
      fetchCatalog("").then(function (res) {
        if (res.notModified) return;
        cacheAndApply(url, res);
      }).catch(function () {
        if (count) count.textContent = "";
        showState(gridHost, "Store unavailable",
          "The PlayOS Store catalog could not be loaded. Check your connection and try again.",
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
        render();
      });
    }
    if (sortSelect) {
      sortSelect.addEventListener("change", function () {
        var v = sortSelect.value;
        state.sort = SORTS.indexOf(v) !== -1 ? v : "name";
        visibleCount = PAGE_SIZE;
        pushURL();
        render();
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
    load();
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
    document.title = "App not found — PlayOS Store";
    var back = document.createElement("a");
    back.className = "btn btn-ghost";
    back.href = "/";
    back.textContent = "Back to the store";
    showState(host, "App not found",
      "This app is not in the PlayOS Store catalog. It may have been unpublished or the link may be wrong.",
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

  function renderDetail(host, item) {
    document.title = item.name + " — PlayOS Store";
    host.textContent = "";
    var card = el("div", "detail-card");
    card.appendChild(iconNode(item.name, item.iconUrl, "detail-icon"));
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
    body.appendChild(badges);

    if (item.description) body.appendChild(el("p", "detail-desc", item.description));

    var actions = el("div", "detail-actions");
    if (item.packageUrl) {
      var dl = document.createElement("a");
      dl.className = "btn btn-primary";
      dl.href = item.packageUrl;
      dl.setAttribute("download", "");
      dl.textContent = "Download .gpk";
      actions.appendChild(dl);
    }
    var installLink = document.createElement("a");
    installLink.className = "btn btn-ghost";
    installLink.href = "/";
    installLink.textContent = "Back to the store";
    actions.appendChild(installLink);
    body.appendChild(actions);

    body.appendChild(el("p", "detail-note",
      "Install from the PlayOS Store on your PlayOS device. Downloads are signed .gpk packages verified by the store key."));

    var grid = el("div", "info-grid");
    grid.appendChild(infoCell("App ID", item.app_id, true));
    grid.appendChild(infoCell("Version", item.version || "—", false));
    grid.appendChild(infoCell("Size", size || "—", false));
    grid.appendChild(infoCell("Type", item.type || "game", false));
    if (item.min_api !== undefined && item.min_api !== null && item.min_api !== "") {
      grid.appendChild(infoCell("Minimum API", String(item.min_api), false));
    }
    grid.appendChild(infoCell("Source", storeInfo ? storeInfo.name : "PlayOS Store", false, "detail-source"));
    if (item.sha256) grid.appendChild(infoCell("Package SHA-256", item.sha256, true));
    body.appendChild(grid);

    card.appendChild(body);
    host.appendChild(card);
  }

  function loadDeepLink(host, appId, url, cached) {
    showState(host, "Loading app…", "Fetching details from the PlayOS Store catalog.");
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
    }).catch(function () {
      showState(host, "Store unavailable",
        "The PlayOS Store catalog could not be loaded. Check your connection and try again.",
        [retryButton(function () { loadDeepLink(host, appId, url, cached); })]);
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
    // Canonical URL: /app.html?id= forwards to /app/<id> (preview mode stays on app.html).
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
        fetchCatalog(cached.etag).then(function (res) {
          if (res.notModified) { setOffline(false); return; }
          setOffline(false);
          if (res.bodyHash === cached.bodyHash) {
            if (res.generatedAt) setCatalogGenerated(res.generatedAt);
            return;
          }
          writeCache(url, {
            etag: res.etag, bodyHash: res.bodyHash, generatedAt: res.generatedAt, items: res.rawItems
          });
          var nextCollapsed = collapseLatest(res.rawItems);
          var nextItem = findItem(nextCollapsed.items, appId);
          if (!nextItem) { showNotFound(host); return; }
          if (res.generatedAt) setCatalogGenerated(res.generatedAt);
          renderDetail(host, nextItem);
        }).catch(function () {
          setOffline(true);
        });
        return;
      }
    }
    loadDeepLink(host, appId, url, cached);
  }

  /* ---------- Boot ---------- */

  function boot() {
    var page = document.body.getAttribute("data-page");
    rewriteAuthLinks();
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
    readURLState: readURLState,
    buildURL: buildURL,
    parseCache: parseCache,
    cacheKey: cacheKey,
    fnv1a: fnv1a,
    isPublisherRole: isPublisherRole,
    formatSize: formatSize
  };
  if (typeof module !== "undefined" && module.exports) {
    module.exports = exportsApi;
  }

  if (typeof document !== "undefined" && typeof window !== "undefined") {
    if (document.readyState === "loading") {
      document.addEventListener("DOMContentLoaded", boot);
    } else {
      boot();
    }
  }
})();

/* PlayOS Store player portal — catalog browse, app detail and PlayOSUniverse
 * sign-in state. Static, dependency-free, renders catalog strings with
 * textContent and validates every URL from the catalog. */
(function () {
  "use strict";

  var APP_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/;
  var ALLOWED_STORE_HOSTS = ["store.playos.dev"];

  function authOrigin() {
    var raw = String(window.PLAYOS_AUTH_ORIGIN || "https://auth.playos.dev");
    return raw.replace(/\/+$/, "");
  }

  function catalogUrl() {
    var params = new URLSearchParams(window.location.search);
    var override = params.get("catalog");
    if (override) return override;
    return String(window.PLAYOS_CATALOG_URL || "/api/v1/marketplace/catalog.json");
  }

  function appHref(id) {
    return "app.html?id=" + encodeURIComponent(id);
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

  function formatSize(bytes) {
    var n = Number(bytes);
    if (!isFinite(n) || n <= 0) return "";
    if (n < 1024) return n + " B";
    if (n < 1024 * 1024) return (n / 1024).toFixed(n < 10240 ? 1 : 0) + " KB";
    return (n / (1024 * 1024)).toFixed(2) + " MB";
  }

  /* Same ordering as playos_store_list_items' ps_version_cmp (playos-platform-api):
   * dot-separated segments compared numerically when both are all digits,
   * otherwise lexicographically. */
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

  function safeStoreUrl(raw, allowStoreHost) {
    if (!raw || typeof raw !== "string") return null;
    try {
      var u = new URL(raw, window.location.origin);
      if (u.protocol !== "https:" && u.protocol !== "http:") return null;
      if (u.username || u.password) return null;
      if (u.host === window.location.host) return u.href;
      if (allowStoreHost && ALLOWED_STORE_HOSTS.indexOf(u.host) !== -1) return u.href;
      return null;
    } catch (err) {
      return null;
    }
  }

  function initialFor(name) {
    var s = String(name || "?").trim();
    return s ? s.charAt(0).toUpperCase() : "?";
  }

  function normalizeItem(raw) {
    if (!raw || typeof raw !== "object") return null;
    var id = typeof raw.app_id === "string" ? raw.app_id : "";
    if (!APP_ID_RE.test(id)) return null;
    return {
      app_id: id,
      name: typeof raw.name === "string" && raw.name ? raw.name : id,
      version: typeof raw.version === "string" ? raw.version : "",
      description: typeof raw.description === "string" ? raw.description : "",
      type: typeof raw.type === "string" && raw.type ? raw.type : "game",
      size: typeof raw.size === "number" ? raw.size : Number(raw.size),
      min_api: raw.min_api,
      sha256: typeof raw.sha256 === "string" ? raw.sha256 : "",
      iconUrl: safeStoreUrl(raw.icon_url, true),
      packageUrl: safeStoreUrl(raw.url, true)
    };
  }

  function collapseLatest(items) {
    var byApp = Object.create(null);
    for (var i = 0; i < items.length; i++) {
      var item = normalizeItem(items[i]);
      if (!item) continue;
      var prev = byApp[item.app_id];
      if (!prev || versionCompare(item.version, prev.version) > 0) {
        byApp[item.app_id] = item;
      }
    }
    return Object.keys(byApp).map(function (k) { return byApp[k]; });
  }

  function sortByName(items) {
    return items.sort(function (a, b) {
      return a.name.localeCompare(b.name, undefined, { sensitivity: "base" }) ||
        a.app_id.localeCompare(b.app_id);
    });
  }

  function fetchCatalog() {
    return fetch(catalogUrl(), {
      method: "GET",
      headers: { "Accept": "application/json" },
      cache: "no-store"
    }).then(function (response) {
      if (!response.ok) throw new Error("Store returned " + response.status);
      return response.json();
    }).then(function (catalog) {
      if (!catalog || !Array.isArray(catalog.items)) {
        throw new Error("Unexpected catalog response");
      }
      return sortByName(collapseLatest(catalog.items));
    });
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

  /* ---------- PlayOSUniverse session ---------- */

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
      var user = el("span", "auth-user");
      user.appendChild(el("span", "auth-avatar", initialFor(username)));
      user.appendChild(el("span", "", username));
      area.appendChild(user);
      var logout = el("a", "auth-logout", "Log out");
      logout.href = authOrigin() + "/auth/logout";
      area.appendChild(logout);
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

  /* ---------- Shared states ---------- */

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

  function initCatalogPage() {
    var gridHost = document.getElementById("catalog-list");
    var search = document.getElementById("search-input");
    var typeFilter = document.getElementById("type-filter");
    var count = document.getElementById("result-count");
    if (!gridHost) return;

    var allItems = [];

    function render() {
      var query = String(search && search.value || "").trim().toLowerCase();
      var type = typeFilter ? typeFilter.value : "";
      var visible = allItems.filter(function (item) {
        if (type && item.type !== type) return false;
        if (!query) return true;
        return (item.name + " " + item.app_id + " " + item.description).toLowerCase().indexOf(query) !== -1;
      });
      if (count) {
        count.textContent = query || type
          ? visible.length + " of " + allItems.length + " apps"
          : allItems.length + (allItems.length === 1 ? " app" : " apps");
      }
      gridHost.textContent = "";
      if (allItems.length === 0) {
        showState(gridHost, "No apps yet", "The store catalog is empty right now. Check back soon.");
        return;
      }
      if (visible.length === 0) {
        showState(gridHost, "No matches", "No apps match your search. Try a different name or clear the filters.");
        return;
      }
      var grid = el("div", "catalog-grid");
      for (var i = 0; i < visible.length; i++) grid.appendChild(catalogCard(visible[i]));
      gridHost.appendChild(grid);
    }

    function catalogCard(item) {
      var link = document.createElement("a");
      link.className = "app-card";
      link.href = appHref(item.app_id);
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

    function load() {
      renderSkeletons(gridHost, 6);
      if (count) count.textContent = "";
      fetchCatalog().then(function (items) {
        allItems = items;
        if (typeFilter) {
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
        }
        render();
      }).catch(function (err) {
        if (count) count.textContent = "";
        showState(gridHost, "Store unavailable",
          "The PlayOS Store catalog could not be loaded. Check your connection and try again.",
          [retryButton(load)]);
      });
    }

    if (search) search.addEventListener("input", render);
    if (typeFilter) typeFilter.addEventListener("change", render);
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

  function initAppPage() {
    var host = document.getElementById("app-detail");
    if (!host) return;
    var appId = currentAppId();
    if (!appId || !APP_ID_RE.test(appId)) {
      showNotFound(host);
      return;
    }
    showState(host, "Loading app…", "Fetching details from the PlayOS Store catalog.");
    fetchCatalog().then(function (items) {
      var item = null;
      for (var i = 0; i < items.length; i++) {
        if (items[i].app_id === appId) { item = items[i]; break; }
      }
      if (!item) { showNotFound(host); return; }
      renderDetail(host, item);
    }).catch(function () {
      showState(host, "Store unavailable",
        "The PlayOS Store catalog could not be loaded. Check your connection and try again.",
        [retryButton(function () { initRetry(host, appId); })]);
    });
  }

  function initRetry(host, appId) {
    showState(host, "Loading app…", "Fetching details from the PlayOS Store catalog.");
    fetchCatalog().then(function (items) {
      var item = null;
      for (var i = 0; i < items.length; i++) {
        if (items[i].app_id === appId) { item = items[i]; break; }
      }
      if (!item) { showNotFound(host); return; }
      renderDetail(host, item);
    }).catch(function () {
      showState(host, "Store unavailable",
        "The PlayOS Store catalog could not be loaded. Check your connection and try again.",
        [retryButton(function () { initRetry(host, appId); })]);
    });
  }

  function showNotFound(host) {
    document.title = "App not found — PlayOS Store";
    var back = document.createElement("a");
    back.className = "btn btn-ghost";
    back.href = "index.html";
    back.textContent = "Back to the store";
    showState(host, "App not found",
      "This app is not in the PlayOS Store catalog. It may have been unpublished or the link may be wrong.",
      [back]);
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
    badges.appendChild(el("span", "badge", "PlayOS Store · official"));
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
    installLink.href = "index.html";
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
    grid.appendChild(infoCell("Source", "PlayOS Store (official)", false));
    if (item.sha256) grid.appendChild(infoCell("Package SHA-256", item.sha256, true));
    body.appendChild(grid);

    card.appendChild(body);
    host.appendChild(card);
  }

  function infoCell(label, value, mono) {
    var cell = el("div", "info-cell");
    cell.appendChild(el("span", "label", label));
    cell.appendChild(el("span", "value" + (mono ? " mono" : ""), value));
    return cell;
  }

  /* ---------- Boot ---------- */

  function boot() {
    var page = document.body.getAttribute("data-page");
    loadSession().then(function (result) {
      if (page === "catalog") {
        if (result.ok && result.session && result.session.authenticated) {
          showCatalog();
        } else {
          showStoreFront(signinUrl(), signupUrl());
        }
      } else if (page === "app") {
        initAppPage();
      }
    });
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", boot);
  } else {
    boot();
  }
})();

// SPDX-License-Identifier: AGPL-3.0-only
/* Shared helpers for the PlayOS Store portal browser suites (Sprint 144). */
const fs = require("fs");
const path = require("path");

const PORT = process.env.PORT || "8142";
const BASE = `http://127.0.0.1:${PORT}`;
const APP_HTML = fs.readFileSync(path.resolve(__dirname, "../../web/app.html"), "utf8");
const CATALOG_FIXTURE = fs.readFileSync(path.resolve(__dirname, "../fixtures/catalog.json"), "utf8");
const META_FIXTURE = fs.readFileSync(path.resolve(__dirname, "../fixtures/meta.json"), "utf8");
const FEATURED_FIXTURE = fs.readFileSync(path.resolve(__dirname, "../fixtures/featured.json"), "utf8");
const APP_DETAIL_FIXTURE = JSON.parse(
  fs.readFileSync(path.resolve(__dirname, "../fixtures/app-detail.json"), "utf8")
);
const META_DOC = JSON.parse(META_FIXTURE);

function newState(overrides) {
  return Object.assign(
    {
      authenticated: true,
      roles: ["player", "publisher"],
      earlyBird: false,
      offline: false,
      catalogRequests: [],
    },
    overrides || {}
  );
}

/* Route the portal's store/session/catalog endpoints.  Everything off the
 * local static server is aborted so tests never touch auth.playos.dev or
 * store.playos.dev. */
async function installRoutes(page, state) {
  await page.route("**/*", (route) => {
    if (route.request().url().startsWith(BASE)) {
      return route.continue();
    }
    return route.abort();
  });

  await page.route("**/auth/session", async (route) => {
    const body = state.authenticated
      ? {
          enabled: true,
          authenticated: true,
          sub: "s",
          email: "player@example.test",
          username: "player",
          roles: state.roles,
          early_bird: state.earlyBird === true,
        }
      : { enabled: true, authenticated: false };
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      headers: {
        "Access-Control-Allow-Origin": BASE,
        "Access-Control-Allow-Credentials": "true",
      },
      body: JSON.stringify(body),
    });
  });

  await page.route("**/api/v1/marketplace/store", async (route) => {
    const store = Object.assign(
      {
        ok: true,
        store_id: "official",
        name: "Test Store",
        public_key: "AAAA",
        public_key_fingerprint: "fp123",
        catalog_url: BASE + "/api/v1/marketplace/catalog.json",
        api_base: BASE + "/api/v1/marketplace",
        status: "ok",
      },
      state.store || {}
    );
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify(store),
    });
  });

  // Sprint 149: admin-curated featured list.
  await page.route("**/api/v1/marketplace/featured.json", async (route) => {
    if (state.featuredStatus && state.featuredStatus !== 200) {
      return route.fulfill({ status: state.featuredStatus, contentType: "application/json", body: "{}" });
    }
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: state.featured || FEATURED_FIXTURE,
    });
  });

  const catalogHandler = async (route) => {
    const inm = route.request().headers()["if-none-match"] || "";
    state.catalogRequests.push(inm);
    if (state.offline) {
      return route.abort("failed");
    }
    if (inm === '"cat-v1"') {
      return route.fulfill({ status: 304, headers: { ETag: '"cat-v1"' }, body: "" });
    }
    return route.fulfill({
      status: 200,
      contentType: "application/json",
      headers: { ETag: '"cat-v1"' },
      body: CATALOG_FIXTURE,
    });
  };
  await page.route("**/fixture-catalog.json", catalogHandler);
  await page.route("**/api/v1/marketplace/catalog.json", catalogHandler);

  // Sprint 146: unsigned metadata index and app detail view.
  await page.route("**/api/v1/marketplace/meta.json", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: META_FIXTURE,
    });
  });
  await page.route("**/api/v1/marketplace/apps/*", async (route) => {
    const url = new URL(route.request().url());
    const id = decodeURIComponent(url.pathname.split("/").pop() || "");
    if (id === APP_DETAIL_FIXTURE.app_id) {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(APP_DETAIL_FIXTURE),
      });
      return;
    }
    const entry = META_DOC.apps && META_DOC.apps[id];
    if (entry) {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          ok: true,
          app_id: id,
          metadata: {
            publisher: entry.publisher || "",
            categories: entry.categories || [],
            updated_at: entry.updated_at || "",
          },
          versions: [],
        }),
      });
      return;
    }
    await route.fulfill({
      status: 404,
      contentType: "application/json",
      body: JSON.stringify({ ok: false, error: { code: "not_found", message: "app not found" } }),
    });
  });

  await page.route("**/app/com.example.app00", async (route) => {
    await route.fulfill({ status: 200, contentType: "text/html; charset=utf-8", body: APP_HTML });
  });
}

function collectErrors(page) {
  const errors = [];
  page.on("pageerror", (err) => errors.push("pageerror: " + err.message));
  page.on("console", (msg) => {
    if (msg.type() === "error" && !/Failed to load resource|net::ERR/.test(msg.text())) {
      errors.push("console: " + msg.text());
    }
  });
  return errors;
}

async function openCatalog(page, state, query) {
  await page.goto(`${BASE}/?catalog=fixture-catalog.json${query || ""}`, {
    waitUntil: "domcontentloaded",
  });
  await page.waitForSelector(".app-card");
  await page.waitForFunction(
    () => document.getElementById("store-name-footer").textContent === "Test Store"
  );
}

module.exports = { BASE, newState, installRoutes, collectErrors, openCatalog };

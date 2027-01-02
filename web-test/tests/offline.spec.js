// SPDX-License-Identifier: AGPL-3.0-only
/* Sprint 149 — conservative service worker: offline shell + catalog, cache purge,
 * and pass-through of admin/auth/preview requests. This spec allows the service
 * worker; all other specs run with serviceWorkers: "block" (playwright.config). */
const { test, expect } = require("@playwright/test");
const { BASE, newState, installRoutes, collectErrors } = require("./support");

test.use({ serviceWorkers: "allow" });

async function waitControlled(page) {
  await page.waitForFunction(
    () => navigator.serviceWorker && navigator.serviceWorker.controller !== null,
    null,
    { timeout: 15000 }
  );
}

async function cacheNames(page) {
  return page.evaluate(() => caches.keys());
}

test("service worker caches the shell and catalog and serves them offline", async ({ page, context }) => {
  const errors = collectErrors(page);
  const state = newState();
  await installRoutes(page, state);

  // First load registers the SW (after window load) and precaches the shell.
  await page.goto(`${BASE}/`, { waitUntil: "load" });
  await page.waitForSelector("#catalog-list .app-card");
  await waitControlled(page);

  // Reload under SW control so navigations + data go through the worker.
  await page.reload({ waitUntil: "load" });
  await page.waitForSelector("#catalog-list .app-card");
  await expect(page.locator("#shelves")).toBeVisible();

  // Wait until the catalog/meta/featured responses are in the portal cache.
  await page.waitForFunction(async () => {
    const keys = await caches.keys();
    const name = keys.find((k) => k.indexOf("playos-portal-") === 0);
    if (!name) return false;
    const cache = await caches.open(name);
    const hit = await cache.match("/api/v1/marketplace/catalog.json");
    return !!hit;
  }, null, { timeout: 15000 });

  const names = await cacheNames(page);
  expect(names.some((n) => n.indexOf("playos-portal-playos-store-") === 0)).toBe(true);
  // Admin/auth endpoints are never cached.
  const cachedUrls = await page.evaluate(async () => {
    const out = [];
    for (const name of await caches.keys()) {
      const cache = await caches.open(name);
      for (const req of await cache.keys()) out.push(req.url);
    }
    return out;
  });
  expect(cachedUrls.some((u) => u.indexOf("/api/v1/marketplace/admin/") !== -1)).toBe(false);
  expect(cachedUrls.some((u) => u.indexOf("/auth/") !== -1)).toBe(false);

  // Go offline: the shell (cached navigation) and the catalog render.
  await context.setOffline(true);
  await page.reload({ waitUntil: "load" });
  await page.waitForSelector("#catalog-list .app-card", { timeout: 15000 });
  await expect(page.locator(".app-card").first()).toBeVisible();
  await context.setOffline(false);
  expect(errors).toEqual([]);
});

test("activating a new service worker purges old portal caches", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await page.goto(`${BASE}/`, { waitUntil: "load" });
  await page.waitForSelector("#catalog-list .app-card");
  await waitControlled(page);

  // Seed an obsolete cache version, then unregister + reload to re-run install/activate.
  await page.evaluate(async () => {
    const old = await caches.open("playos-portal-old-version");
    await old.put("/stale", new Response("old"));
  });
  expect(await cacheNames(page)).toContain("playos-portal-old-version");
  await page.evaluate(async () => {
    const regs = await navigator.serviceWorker.getRegistrations();
    await Promise.all(regs.map((r) => r.unregister()));
  });
  await page.reload({ waitUntil: "load" });
  await waitControlled(page);
  await page.waitForFunction(
    async () => !(await caches.keys()).includes("playos-portal-old-version"),
    null,
    { timeout: 15000 }
  );
  const names = await cacheNames(page);
  expect(names.some((n) => n.indexOf("playos-portal-playos-store-") === 0)).toBe(true);
  expect(names).not.toContain("playos-portal-old-version");
});

test("preview mode does not register the service worker", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await page.goto(`${BASE}/?catalog=fixture-catalog.json`, { waitUntil: "load" });
  await page.waitForSelector("#catalog-list .app-card");
  await page.waitForTimeout(300);
  const regs = await page.evaluate(async () => (await navigator.serviceWorker.getRegistrations()).length);
  expect(regs).toBe(0);
});

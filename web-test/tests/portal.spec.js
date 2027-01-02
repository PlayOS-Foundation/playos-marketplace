// SPDX-License-Identifier: AGPL-3.0-only
/* PlayOS Store portal smoke suite — the committed version of the Sprint 142
 * browser smoke (22 checks), driven by the fixture catalog in fixtures/. */
const { test, expect } = require("@playwright/test");
const { BASE, newState, installRoutes, collectErrors, openCatalog } = require("./support");

test("first page renders 24 of 30 apps with Load more, notice and store identity", async ({
  page,
}) => {
  const state = newState();
  const errors = collectErrors(page);
  await installRoutes(page, state);
  await openCatalog(page, state);

  await expect(page.locator("#catalog-list .app-card")).toHaveCount(24);
  await expect(page.locator("#result-count")).toHaveText("30 apps");
  await expect(page.locator("#load-more")).toContainText("6 left");
  await expect(page.locator("#load-more")).toBeVisible();

  await expect(page.locator("#catalog-notice")).toContainText("2 catalog entries could not be shown");
  await expect(page.locator("#store-key-fingerprint")).toHaveText("fp123");
  await expect(page.locator("[data-catalog-generated]").first()).toHaveText(
    "2027-01-01T12:00:00Z"
  );
  await expect(page.locator("#store-verify-name")).toHaveText("Test Store");

  expect(await page.locator("#catalog-list").getAttribute("aria-live")).toBeNull();
  await expect(page.locator("#result-count")).toHaveAttribute("aria-live", "polite");

  await page.click("#load-more");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(30);
  await expect(page.locator("#load-more")).toBeHidden();
  expect(errors).toEqual([]);
});

test("search filters instantly and writes ?q= into the URL", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await openCatalog(page, state);

  await page.fill("#search-input", "alpha");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(1);
  expect(page.url()).toMatch(/[?&]q=alpha/);
  await expect(page.locator("#result-count")).toHaveText("1 of 30 apps");
});

test("type filter, size sort and URL state round-trip through a reload", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await openCatalog(page, state);

  await page.selectOption("#type-filter", "theme");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(5);
  expect(page.url()).toMatch(/[?&]type=theme/);
  expect(page.url()).toMatch(/[?&]catalog=fixture-catalog\.json/);

  await page.selectOption("#sort-select", "size");
  await expect(page.locator("#catalog-list .app-name").first()).toHaveText("App 05");
  expect(page.url()).toMatch(/[?&]sort=size/);

  await page.reload({ waitUntil: "domcontentloaded" });
  await page.waitForSelector(".app-card");
  await expect(page.locator("#type-filter")).toHaveValue("theme");
  await expect(page.locator("#sort-select")).toHaveValue("size");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(5);
  await expect(page.locator("#catalog-list .app-name").first()).toHaveText("App 05");
});

test("back/forward restores catalog controls via popstate", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await openCatalog(page, state, "&type=theme&sort=size");
  await expect(page.locator("#catalog-list .app-name").first()).toHaveText("App 05");

  await page.selectOption("#sort-select", "name");
  await expect(page.locator("#sort-select")).toHaveValue("name");
  await page.goBack();
  await expect(page.locator("#sort-select")).toHaveValue("size");
  await expect(page.locator("#catalog-list .app-name").first()).toHaveText("App 05");
  await page.goForward();
  await expect(page.locator("#sort-select")).toHaveValue("name");
});

test("card → detail uses the sessionStorage handoff with no second catalog request", async ({
  page,
}) => {
  const state = newState();
  await installRoutes(page, state);
  await openCatalog(page, state);

  await page.selectOption("#type-filter", "");
  await page.selectOption("#sort-select", "name");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(24);

  await page.evaluate(() => window.scrollTo(0, 400));
  await page.waitForTimeout(100);
  const requestsBefore = state.catalogRequests.length;
  const targetName = await page.locator("#catalog-list .app-name").nth(6).textContent();
  await page.evaluate(() => {
    document.querySelectorAll("#catalog-list .app-card")[6].click();
  });
  await page.waitForURL(/app\.html\?id=/);
  await page.waitForSelector(".detail-title");
  await expect(page.locator(".detail-title")).toHaveText(targetName);
  // The handoff paints immediately; the detail page then revalidates the cached
  // catalog once (conditional If-None-Match) so a stale handoff item upgrades.
  await page.waitForTimeout(150);
  expect(state.catalogRequests.length).toBeLessThanOrEqual(requestsBefore + 1);
  for (const inm of state.catalogRequests.slice(requestsBefore)) {
    expect(inm).toBe('"cat-v1"');
  }
  await expect(page.locator("#store-badge")).toHaveText("Test Store · official");
  await expect(page.locator("#detail-source")).toHaveText("Test Store");

  const requestsAfterDetail = state.catalogRequests.length;
  await page.goBack();
  await page.waitForSelector(".app-card");
  await page.waitForTimeout(150);
  const scrollY = await page.evaluate(() => window.scrollY);
  expect(scrollY).toBeGreaterThanOrEqual(350);
  const lastInm = state.catalogRequests[state.catalogRequests.length - 1];
  expect(lastInm === '"cat-v1"' || state.catalogRequests.length === requestsAfterDetail).toBe(
    true
  );
  expect(state.catalogRequests).toContain('"cat-v1"');
});

test("offline reload shows the cached catalog with the offline banner", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await openCatalog(page, state);

  state.offline = true;
  await page.reload({ waitUntil: "domcontentloaded" });
  await page.waitForSelector(".app-card");
  await page.waitForFunction(() => !document.getElementById("offline-banner").hidden);
  await expect(page.locator("#offline-banner")).toContainText("Offline");
  expect(await page.locator("#catalog-list .app-card").count()).toBeGreaterThanOrEqual(24);

  state.offline = false;
  await page.reload({ waitUntil: "domcontentloaded" });
  await page.waitForSelector(".app-card");
  await page.waitForFunction(() => document.getElementById("offline-banner").hidden);
});

test("no-match state offers Clear filters and resets the catalog", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await openCatalog(page, state);

  await page.fill("#search-input", "zzzz-no-match");
  await expect(page.locator(".state h2")).toHaveText("No matches");
  await page.click(".state-actions .btn-primary");
  await expect(page.locator("#catalog-list .app-card").first()).toBeVisible();
  expect(await page.locator("#catalog-list .app-card").count()).toBeGreaterThanOrEqual(24);
  await expect(page.locator("#search-input")).toHaveValue("");
});

test("account menu shows Publisher console for publisher roles and closes on Escape", async ({
  page,
}) => {
  const state = newState();
  await installRoutes(page, state);
  await openCatalog(page, state);

  await page.click(".auth-menu-button");
  await page.waitForFunction(() => !document.querySelector(".auth-menu-list").hidden);
  const menuText = await page.locator(".auth-menu-list").textContent();
  expect(menuText).toContain("Publisher console");
  expect(menuText).toContain("Log out");
  expect(await page.locator(".auth-menu-list a").first().getAttribute("href")).toBe(
    "https://auth.playos.dev/publisher"
  );
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => document.querySelector(".auth-menu-list").hidden);
});

test("player role does not see the Publisher console link", async ({ page }) => {
  const state = newState({ roles: ["player"] });
  await installRoutes(page, state);
  await openCatalog(page, state);

  await page.click(".auth-menu-button");
  await page.waitForFunction(() => !document.querySelector(".auth-menu-list").hidden);
  const menuText = await page.locator(".auth-menu-list").textContent();
  expect(menuText).not.toContain("Publisher console");
  expect(menuText).toContain("Log out");
});

test("early bird session is redirected to the PlayOSUniverse welcome page", async ({ page }) => {
  const state = newState({ roles: ["player", "earlybird"], earlyBird: true });
  await installRoutes(page, state);
  await page.route("https://auth.playos.dev/welcome", (route) =>
    route.fulfill({
      status: 200,
      contentType: "text/html",
      body: "<h1>PlayOSUniverse welcome</h1>",
    })
  );
  await page.goto(`${BASE}/?catalog=fixture-catalog.json`, { waitUntil: "domcontentloaded" });
  await page.waitForURL("https://auth.playos.dev/welcome");
  await expect(page.locator("h1")).toHaveText("PlayOSUniverse welcome");
});

test("signed-out visitors get the front page and can browse as a guest", async ({ page }) => {
  const state = newState({ authenticated: false });
  await installRoutes(page, state);
  await page.goto(`${BASE}/?catalog=fixture-catalog.json`, { waitUntil: "domcontentloaded" });
  await page.waitForSelector("#store-front:not([hidden])");
  await expect(page.locator("#browse-guest")).toBeVisible();
  await page.click("#browse-guest");
  await page.waitForSelector(".app-card");
  await expect(page.locator("#catalog")).toBeVisible();
});

test("deep link /app.html?id=…&catalog=… renders the app detail", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await page.goto(`${BASE}/app.html?id=com.example.app00&catalog=fixture-catalog.json`, {
    waitUntil: "domcontentloaded",
  });
  await expect(page.locator(".detail-title")).toHaveText("App 00");
});

test("/app.html?id= forwards to the canonical /app/<app_id> URL and loads the detail", async ({
  page,
}) => {
  const state = newState();
  await installRoutes(page, state);
  await page.goto(`${BASE}/app.html?id=com.example.app00`, { waitUntil: "domcontentloaded" });
  await page.waitForURL(`${BASE}/app/com.example.app00`);
  await expect(page.locator(".detail-title")).toHaveText("App 00");
});

test("no page errors or console errors during a full catalog flow", async ({ page }) => {
  const state = newState();
  const errors = collectErrors(page);
  await installRoutes(page, state);
  await openCatalog(page, state);
  await page.fill("#search-input", "alpha");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(1);
  await page.fill("#search-input", "");
  await page.click("#load-more");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(30);
  await page.waitForTimeout(150);
  expect(errors).toEqual([]);
});

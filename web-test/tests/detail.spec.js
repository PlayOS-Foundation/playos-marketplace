// SPDX-License-Identifier: AGPL-3.0-only
/* Sprint 146: rich app detail, category chips / updated sort, related rows and
 * View Transitions (Playwright with the fixture catalog + metadata). */
const { test, expect } = require("@playwright/test");
const { BASE, newState, installRoutes, openCatalog, collectErrors } = require("./support");

async function openRichDetail(page, state) {
  await installRoutes(page, state);
  await page.goto(`${BASE}/app.html?id=com.example.app00&catalog=fixture-catalog.json`, {
    waitUntil: "domcontentloaded",
  });
  await expect(page.locator(".detail-title")).toHaveText("App 00");
  await expect(page.locator(".detail-publisher")).toContainText("Example Studio");
  await expect(page.locator(".detail-section").first()).toBeVisible();
}

test("rich detail renders S145 metadata with catalog values taking precedence", async ({ page }) => {
  const state = newState();
  const errors = collectErrors(page);
  await openRichDetail(page, state);

  await expect(page.locator(".detail-long")).toContainText("longer description");
  await expect(page.locator(".detail-chips .chip")).toHaveCount(2);
  await expect(page.locator(".detail-chips .chip").first()).toHaveText("Puzzle");
  await expect(page.locator(".detail-chips")).toContainText("Puzzle");

  // Catalog says App 00 v2.0.0 is 900 B; the detail metadata fixture claims 999999.
  const badges = page.locator(".detail-badges");
  await expect(badges).toContainText("900 B");
  await expect(badges).not.toContainText("999999");
  await expect(page.locator(".info-grid")).toContainText("900 B");

  // Release notes + version history from GET /apps/{id}.
  await expect(page.locator(".release-notes")).toContainText("Version 2.0.0 release notes");
  await expect(page.locator(".version-item")).toHaveCount(2);
  await expect(page.locator(".version-item.current")).toContainText("2.0.0");
  await expect(page.locator(".version-item.current")).toContainText("current");

  // Screenshots are allowlist-validated and lazy/no-referrer.
  const shots = page.locator(".shot");
  await expect(shots).toHaveCount(2);
  await expect(shots.first().locator("img")).toHaveAttribute("src", "https://store.playos.dev/media/app00-1.png");
  await expect(shots.first().locator("img")).toHaveAttribute("referrerpolicy", "no-referrer");

  // Info grid: architecture + homepage + license.
  await expect(page.locator(".info-grid")).toContainText("x86_64");
  await expect(page.locator(".info-grid a[href='https://playos.dev/']")).toHaveCount(1);
  await expect(page.locator(".info-grid")).toContainText("MIT");

  // Install guidance primary + sideload disclosure.
  await expect(page.locator(".install-panel")).toContainText("Install on your PlayOS device");
  await expect(page.locator(".install-panel")).toContainText("App 00");
  const sideload = page.locator("details.sideload");
  await expect(sideload.locator("summary")).toHaveText("Sideload / developer download");
  await sideload.locator("summary").click();
  await expect(sideload.locator("a.btn", { hasText: "Download .gpk" })).toHaveAttribute(
    "href",
    "https://store.playos.dev/packages/com.example.app00/2.0.0/app00.gpk"
  );
  await expect(sideload).toContainText("playos pkg verify com.example.app00-2.0.0.gpk");
  await expect(sideload.locator(".copy-btn")).toBeVisible();

  expect(errors).toEqual([]);
});

test("screenshot lightbox opens, steps with arrow keys and closes with Escape", async ({ page }) => {
  const state = newState();
  await openRichDetail(page, state);
  const lightbox = page.locator("#shot-lightbox");
  await expect(lightbox).toBeHidden();

  await page.locator(".shot").first().click();
  await expect(lightbox).toBeVisible();
  await expect(lightbox).toHaveAttribute("role", "dialog");
  await expect(lightbox).toHaveAttribute("aria-modal", "true");
  await expect(lightbox.locator(".lightbox-img")).toHaveAttribute(
    "src",
    "https://store.playos.dev/media/app00-1.png"
  );
  await expect(lightbox.locator(".lightbox-caption")).toHaveText("App 00 screenshot 1 of 2");

  await page.keyboard.press("ArrowRight");
  await expect(lightbox.locator(".lightbox-img")).toHaveAttribute(
    "src",
    "https://store.playos.dev/media/app00-2.png"
  );
  await page.keyboard.press("ArrowLeft");
  await expect(lightbox.locator(".lightbox-img")).toHaveAttribute(
    "src",
    "https://store.playos.dev/media/app00-1.png"
  );
  await page.keyboard.press("Escape");
  await expect(lightbox).toBeHidden();
  await expect(page.locator(".shot").first()).toBeFocused();
});

test("related rows show same-publisher apps and other apps", async ({ page }) => {
  const state = newState();
  await openRichDetail(page, state);

  const pubSection = page.locator(".detail-section.related", { hasText: "More from this publisher" });
  await expect(pubSection).toBeVisible();
  await expect(pubSection.locator(".related-card")).toHaveCount(2);
  await expect(pubSection).toContainText("App 01");
  await expect(pubSection).toContainText("App 02");

  const otherSection = page.locator(".detail-section.related", { hasText: "Other apps" });
  await expect(otherSection).toBeVisible();
  await expect(otherSection.locator(".related-card")).toHaveCount(6);
  await expect(otherSection).not.toContainText("App 00");
});

test("category chips filter with URL state and the Recently updated sort works", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await openCatalog(page, state);

  const chips = page.locator("#category-chips");
  await expect(chips).toBeVisible();
  await expect(chips.locator(".chip")).toHaveCount(4); // All + puzzle + arcade + theme

  const sortSelect = page.locator("#sort-select");
  await expect(sortSelect.locator('option[value="updated"]')).toBeEnabled();

  await chips.locator(".chip", { hasText: /^Puzzle$/ }).click();
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(2);
  await expect(page.locator("#result-count")).toHaveText("2 of 30 apps");
  expect(page.url()).toMatch(/[?&]category=puzzle/);
  expect(page.url()).toMatch(/[?&]catalog=fixture-catalog\.json/);
  await expect(chips.locator(".chip[data-category='puzzle']")).toHaveAttribute("aria-pressed", "true");

  await page.reload({ waitUntil: "domcontentloaded" });
  await page.waitForSelector(".app-card");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(2);
  await expect(chips.locator(".chip[data-category='puzzle']")).toHaveAttribute("aria-pressed", "true");

  await page.selectOption("#sort-select", "updated");
  await expect(page.locator("#catalog-list .app-name").first()).toHaveText("App 00");
  expect(page.url()).toMatch(/[?&]sort=updated/);

  // Clear filters resets category too.
  await page.fill("#search-input", "zzzz-no-match");
  await expect(page.locator(".state h2")).toHaveText("No matches");
  await page.click(".state-actions .btn-primary");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(24);
  expect(page.url()).not.toMatch(/[?&]category=/);
  await expect(page.locator("#sort-select")).toHaveValue("name");
});

test("without metadata the chips stay hidden and the updated sort is disabled", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await page.route("**/api/v1/marketplace/meta.json", (route) =>
    route.fulfill({ status: 404, contentType: "application/json", body: '{"ok":false}' })
  );
  await openCatalog(page, state);
  await expect(page.locator("#category-chips")).toBeHidden();
  await expect(page.locator('#sort-select option[value="updated"]')).toBeDisabled();
  await expect(page.locator("#sort-select")).toHaveValue("name");
  // The catalog still works with the existing filters.
  await page.selectOption("#type-filter", "theme");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(5);
});

test("View Transitions are used only when motion is allowed", async ({ browser }) => {
  // Normal motion: startViewTransition is invoked for filter re-renders.
  const normalCtx = await browser.newContext({ reducedMotion: "no-preference" });
  const normalPage = await normalCtx.newPage();
  await normalPage.addInitScript(() => {
    window.__vtCalls = 0;
    if (document.startViewTransition) {
      const orig = document.startViewTransition.bind(document);
      document.startViewTransition = function (cb) {
        window.__vtCalls += 1;
        return orig(cb);
      };
    }
  });
  const normalState = newState();
  await installRoutes(normalPage, normalState);
  await openCatalog(normalPage, normalState);
  await normalPage.selectOption("#sort-select", "size");
  await normalPage.waitForFunction(() => document.querySelector("#catalog-list .app-name").textContent === "App 00");
  const normalCalls = await normalPage.evaluate(() => window.__vtCalls || 0);
  if (await normalPage.evaluate(() => typeof document.startViewTransition === "function")) {
    expect(normalCalls).toBeGreaterThan(0);
  }
  await normalCtx.close();

  // Reduced motion: never invoked.
  const reducedCtx = await browser.newContext({ reducedMotion: "reduce" });
  const reducedPage = await reducedCtx.newPage();
  await reducedPage.addInitScript(() => {
    window.__vtCalls = 0;
    if (document.startViewTransition) {
      const orig = document.startViewTransition.bind(document);
      document.startViewTransition = function (cb) {
        window.__vtCalls += 1;
        return orig(cb);
      };
    }
  });
  const reducedState = newState();
  await installRoutes(reducedPage, reducedState);
  await openCatalog(reducedPage, reducedState);
  await reducedPage.selectOption("#sort-select", "size");
  await reducedPage.waitForFunction(() => document.querySelector("#catalog-list .app-name").textContent === "App 00");
  const reducedCalls = await reducedPage.evaluate(() => window.__vtCalls || 0);
  expect(reducedCalls).toBe(0);
  await reducedCtx.close();
});

// The listing hands a possibly stale (cached) catalog item to the detail page;
// the fresh GET /apps/{id} versions must upgrade the rendered version so the
// badges, release notes and version history agree on the newest version.
test("detail upgrades a stale handed-over catalog version", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await page.addInitScript(() => {
    sessionStorage.setItem("playos.catalog.handoff", JSON.stringify({
      savedAt: Date.now(),
      items: [{
        app_id: "com.example.app00",
        name: "App 00",
        version: "1.0.0",
        description: "stale",
        type: "theme",
        size: 1000,
        sha256: "a".repeat(64),
        iconUrl: "",
        packageUrl: "https://store.playos.dev/packages/com.example.app00/1.0.0/app00.gpk"
      }]
    }));
  });
  await page.goto(`${BASE}/app/com.example.app00`, { waitUntil: "domcontentloaded" });
  await expect(page.locator(".detail-badges")).toContainText("version 2.0.0");
  await expect(page.locator(".detail-badges")).toContainText("900 B");
  await expect(page.locator(".release-notes")).toContainText("Version 2.0.0 release notes");
  const firstVersion = page.locator(".version-item").first();
  await expect(firstVersion).toContainText("v2.0.0");
  await expect(firstVersion).toContainText("current");
});

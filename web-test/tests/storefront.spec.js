// SPDX-License-Identifier: AGPL-3.0-only
/* Sprint 149 — store presentation fields and Featured / New shelves. */
const { test, expect } = require("@playwright/test");
const { BASE, newState, installRoutes, openCatalog, collectErrors } = require("./support");

test("shelves render Featured (with blurb) and New above the catalog grid", async ({ page }) => {
  const errors = collectErrors(page);
  const state = newState();
  await installRoutes(page, state);
  await openCatalog(page, state);

  const shelves = page.locator("#shelves");
  await expect(shelves).toBeVisible();
  const featured = page.locator("#shelf-featured");
  await expect(featured.locator(".shelf-title")).toHaveText("Featured");
  await expect(featured.locator(".app-card")).toHaveCount(2);
  await expect(featured.locator(".app-card").first()).toContainText("App 02");
  await expect(featured.locator(".shelf-blurb")).toContainText("Featured pick from Example Studio");
  await expect(featured.locator(".shelf-browse")).toHaveAttribute("href", "#catalog-list");

  const fresh = page.locator("#shelf-new");
  await expect(fresh.locator(".shelf-title")).toHaveText("New");
  await expect(fresh.locator(".app-card")).toHaveCount(6);
  // Updated_at desc with app_id tie-break: app00 is the newest in the fixture.
  await expect(fresh.locator(".app-card").first()).toContainText("App 00");

  // The grid itself is unchanged (24 of 30 on the first page).
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(24);

  // Shelves hide while a filter/search is active and return when cleared.
  await page.locator("#search-input").fill("app");
  await expect(shelves).toBeHidden();
  await page.locator("#search-input").fill("");
  await expect(shelves).toBeVisible();
  expect(errors).toEqual([]);
});

test("shelves are hidden when featured is empty and metadata is missing", async ({ page }) => {
  const state = newState({
    featured: JSON.stringify({ ok: true, items: [] }),
  });
  await installRoutes(page, state);
  await page.route("**/api/v1/marketplace/meta.json", (route) =>
    route.fulfill({ status: 404, contentType: "application/json", body: "{}" })
  );
  await page.goto(`${BASE}/?catalog=fixture-catalog.json`, { waitUntil: "domcontentloaded" });
  await page.waitForSelector("#catalog-list .app-card");
  await expect(page.locator("#shelves")).toBeHidden();
});

test("store presentation fields theme the portal with validation", async ({ page }) => {
  const state = newState({
    store: {
      description: "Community games for handhelds",
      homepage: "https://store.playos.dev/",
      accent: "#22ccff",
      logo_url: "/assets/logo.svg",
    },
  });
  await installRoutes(page, state);
  await openCatalog(page, state);

  await expect(page.locator("#store-description")).toBeVisible();
  await expect(page.locator("#store-description")).toHaveText("Community games for handhelds");
  await expect(page.locator("#store-homepage")).toBeVisible();
  await expect(page.locator("#store-homepage")).toHaveAttribute("href", "https://store.playos.dev/");
  await expect(page.locator("#store-logo")).toBeVisible();
  await expect(page.locator("#store-logo")).toHaveAttribute("src", "/assets/logo.svg");
  const accent = await page.evaluate(() =>
    getComputedStyle(document.documentElement).getPropertyValue("--accent").trim().toLowerCase()
  );
  expect(accent).toBe("#22ccff");
});

test("hostile store presentation values are ignored and never injected into styles", async ({ page }) => {
  const state = newState({
    store: {
      description: "bad\u0001text",
      homepage: "javascript:alert(1)",
      accent: "red;background:url(https://evil.example/x)",
      logo_url: "https://evil.example/logo.png",
    },
  });
  await installRoutes(page, state);
  await openCatalog(page, state);

  await expect(page.locator("#store-description")).toBeHidden();
  await expect(page.locator("#store-homepage")).toBeHidden();
  await expect(page.locator("#store-logo")).toBeHidden();
  const styleAttr = await page.evaluate(() => document.documentElement.getAttribute("style") || "");
  expect(styleAttr).not.toContain("evil");
  expect(styleAttr).not.toContain("background");
  const accent = await page.evaluate(() =>
    getComputedStyle(document.documentElement).getPropertyValue("--accent").trim().toLowerCase()
  );
  expect(accent).not.toContain("url");
  expect(accent).not.toContain("red");
});

// SPDX-License-Identifier: AGPL-3.0-only
/* Publisher filter on the catalog: meta.json-derived select, URL state round-trip
 * and the detail-page publisher link into the filtered catalog. */
const { test, expect } = require("@playwright/test");
const { BASE, newState, installRoutes, openCatalog, collectErrors } = require("./support");

test("publisher filter lists meta publishers and filters the catalog", async ({ page }) => {
  const errors = collectErrors(page);
  const state = newState();
  await installRoutes(page, state);
  await openCatalog(page, state);

  const filter = page.locator("#publisher-filter");
  await expect(filter).toBeEnabled();
  expect(await filter.locator("option").allTextContents()).toEqual([
    "All publishers",
    "Example Labs",
    "Example Studio",
  ]);

  await filter.selectOption("Example Studio");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(3);
  await expect(page.locator("#result-count")).toHaveText("3 of 30 apps");
  expect(page.url()).toMatch(/[?&]publisher=Example(\+|%20)Studio/);
  await expect(page.locator("#shelves")).toBeHidden();

  await page.reload({ waitUntil: "domcontentloaded" });
  await page.waitForSelector(".app-card");
  await expect(page.locator("#publisher-filter")).toHaveValue("Example Studio");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(3);
  await expect(page.locator("#result-count")).toHaveText("3 of 30 apps");

  await page.locator("#publisher-filter").selectOption("Example Labs");
  await expect(page.locator("#result-count")).toHaveText("27 of 30 apps");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(24);
  await expect(page.locator("#load-more")).toContainText("3 left");

  await page.locator("#publisher-filter").selectOption("");
  await expect(page.locator("#result-count")).toHaveText("30 apps");
  await expect(page.locator("#shelves")).toBeVisible();
  expect(page.url()).not.toMatch(/publisher=/);
  expect(errors).toEqual([]);
});

test("unknown publisher in the URL falls back to all publishers", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await page.goto(`${BASE}/?catalog=fixture-catalog.json&publisher=Nope+Studio`, {
    waitUntil: "domcontentloaded",
  });
  await page.waitForSelector(".app-card");
  await expect(page.locator("#publisher-filter")).toHaveValue("");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(24);
  await expect(page.locator("#result-count")).toHaveText("30 apps");
  expect(page.url()).not.toMatch(/publisher=/);
});

test("detail publisher links into the filtered catalog", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await page.goto(`${BASE}/app.html?id=com.example.app00&catalog=fixture-catalog.json`, {
    waitUntil: "domcontentloaded",
  });
  const link = page.locator(".detail-publisher a");
  await expect(link).toHaveText("Example Studio");
  expect(await link.getAttribute("href")).toMatch(/publisher=Example(\+|%20)Studio/);

  await link.click();
  await page.waitForSelector("#catalog-list .app-card");
  await expect(page.locator("#publisher-filter")).toHaveValue("Example Studio");
  await expect(page.locator("#catalog-list .app-card")).toHaveCount(3);
  await expect(page.locator("#result-count")).toHaveText("3 of 30 apps");
});

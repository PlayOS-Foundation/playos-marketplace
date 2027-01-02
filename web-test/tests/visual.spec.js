// SPDX-License-Identifier: AGPL-3.0-only
const { test, expect } = require("@playwright/test");
const { BASE, newState, installRoutes, openCatalog } = require("./support");

test.use({ reducedMotion: "reduce", timezoneId: "UTC", locale: "en-US" });

const VIEWPORTS = [
  { label: "desktop", width: 1280, height: 900 },
  { label: "mobile", width: 390, height: 844 },
];

async function freezeAndSettle(page, name) {
  await page.clock.setFixedTime(new Date("2027-01-01T12:00:00Z"));
  await page.evaluate(async () => {
    await document.fonts.ready;
  });
  await page.evaluate(() => {
    document.body.style.backgroundAttachment = "scroll";
  });
  await page.waitForTimeout(150);
  return name;
}

for (const viewport of VIEWPORTS) {
  test(`catalog ${viewport.label} matches its visual baseline`, async ({ page }) => {
    const state = newState();
    await installRoutes(page, state);
    await page.setViewportSize({ width: viewport.width, height: viewport.height });
    await openCatalog(page, state);
    await freezeAndSettle(page, "catalog");
    await expect(page).toHaveScreenshot(`catalog-${viewport.label}.png`, {
      fullPage: false,
      animations: "disabled",
      maxDiffPixelRatio: 0.01,
    });
  });

  test(`front ${viewport.label} matches its visual baseline`, async ({ page }) => {
    const state = newState({ authenticated: false });
    await installRoutes(page, state);
    await page.setViewportSize({ width: viewport.width, height: viewport.height });
    await page.goto(`${BASE}/?catalog=fixture-catalog.json`, { waitUntil: "domcontentloaded" });
    await page.waitForSelector("#store-front:not([hidden])");
    await freezeAndSettle(page, "front");
    await expect(page).toHaveScreenshot(`front-${viewport.label}.png`, {
      fullPage: false,
      animations: "disabled",
      maxDiffPixelRatio: 0.01,
    });
  });

  test(`detail ${viewport.label} matches its visual baseline`, async ({ page }) => {
    const state = newState();
    await installRoutes(page, state);
    await page.setViewportSize({ width: viewport.width, height: viewport.height });
    await page.goto(`${BASE}/app.html?id=com.example.app00&catalog=fixture-catalog.json`, {
      waitUntil: "domcontentloaded",
    });
    await expect(page.locator(".detail-title")).toHaveText("App 00");
    await freezeAndSettle(page, "detail");
    await expect(page).toHaveScreenshot(`detail-${viewport.label}.png`, {
      fullPage: false,
      animations: "disabled",
      maxDiffPixelRatio: 0.01,
    });
  });

  test(`404 ${viewport.label} matches its visual baseline`, async ({ page }) => {
    await page.setViewportSize({ width: viewport.width, height: viewport.height });
    await page.goto(`${BASE}/notfound.html`, { waitUntil: "domcontentloaded" });
    await expect(page.locator("h1")).toBeVisible();
    await freezeAndSettle(page, "404");
    await expect(page).toHaveScreenshot(`404-${viewport.label}.png`, {
      fullPage: false,
      animations: "disabled",
      maxDiffPixelRatio: 0.01,
    });
  });
}

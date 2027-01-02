// SPDX-License-Identifier: AGPL-3.0-only
/* Sprint 150 — Store portal localization: ?lang=de, localStorage persistence,
 * per-key English fallback and an ignored invalid locale. */
const { test, expect } = require("@playwright/test");
const { BASE, newState, installRoutes, openCatalog, collectErrors } = require("./support");

test("?lang=de renders the German portal draft and persists", async ({ page }) => {
  const errors = collectErrors(page);
  const state = newState();
  await installRoutes(page, state);
  await page.goto(`${BASE}/?catalog=fixture-catalog.json&lang=de`, { waitUntil: "domcontentloaded" });
  await page.waitForSelector("#catalog-list .app-card");
  await expect(page.locator("html")).toHaveAttribute("lang", "de");
  await expect(page.locator("#type-filter option[value=\"\"]")).toHaveText("Alle Typen");
  await expect(page.locator("#publisher-filter option[value=\"\"]")).toHaveText("Alle Publisher");
  await expect(page.locator("#search-input")).toHaveAttribute("placeholder", "Apps suchen…");
  const switcher = page.locator(".lang-switcher");
  await expect(switcher).toBeVisible();
  await expect(switcher.locator('a[hreflang="de"]')).toHaveAttribute("aria-current", "true");
  await expect(switcher.locator(".lang-draft")).toContainText("Community-Übersetzungsentwurf");
  // Persisted via localStorage for subsequent navigations.
  await page.goto(`${BASE}/?catalog=fixture-catalog.json`, { waitUntil: "domcontentloaded" });
  await page.waitForSelector("#catalog-list .app-card");
  await expect(page.locator("html")).toHaveAttribute("lang", "de");
  await expect(page.locator("#type-filter option[value=\"\"]")).toHaveText("Alle Typen");
  expect(errors).toEqual([]);
});

test("invalid lang is ignored and missing de keys fall back to English", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await page.route("**/i18n/de.json", (route) =>
    route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ _meta: { name: "Deutsch" } }) })
  );
  await page.goto(`${BASE}/?catalog=fixture-catalog.json&lang=de`, { waitUntil: "domcontentloaded" });
  await page.waitForSelector("#catalog-list .app-card");
  await expect(page.locator("html")).toHaveAttribute("lang", "de");
  await expect(page.locator("#type-filter option[value=\"\"]")).toHaveText("All types");
  await page.goto(`${BASE}/?catalog=fixture-catalog.json&lang=xx`);
  await page.evaluate(() => { try { localStorage.removeItem("playos.lang"); } catch (e) {} });
  await page.goto(`${BASE}/?catalog=fixture-catalog.json&lang=xx`, { waitUntil: "domcontentloaded" });
  await page.waitForSelector("#catalog-list .app-card");
  await expect(page.locator("html")).toHaveAttribute("lang", "en");
  await expect(page.locator("#type-filter option[value=\"\"]")).toHaveText("All types");
});

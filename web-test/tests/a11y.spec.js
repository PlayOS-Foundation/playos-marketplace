// SPDX-License-Identifier: AGPL-3.0-only
const { test, expect } = require("@playwright/test");
const AxeBuilder = require("@axe-core/playwright").default;
const { BASE, newState, installRoutes, openCatalog } = require("./support");

async function audit(page, label) {
  const results = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"])
    .analyze();
  const serious = results.violations.filter(
    (v) => v.impact === "serious" || v.impact === "critical"
  );
  const summary = results.violations.map(
    (v) => `${v.impact || "unknown"} ${v.id}: ${v.nodes.length} node(s)`
  );
  if (summary.length) {
    console.log("axe findings:", summary.join("; "));
  }
  expect(
    serious.map(
      (v) => `${v.id} (${v.impact}): ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`
    ),
    `serious/critical axe violations on ${label}`
  ).toEqual([]);
}

test("catalog page has no serious/critical axe violations", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await openCatalog(page, state);
  await audit(page, "catalog");
});

test("signed-out front page has no serious/critical axe violations", async ({ page }) => {
  const state = newState({ authenticated: false });
  await installRoutes(page, state);
  await page.goto(`${BASE}/?catalog=fixture-catalog.json`, { waitUntil: "domcontentloaded" });
  await page.waitForSelector("#store-front:not([hidden])");
  await audit(page, "front");
});

test("app detail page has no serious/critical axe violations", async ({ page }) => {
  const state = newState();
  await installRoutes(page, state);
  await page.goto(`${BASE}/app.html?id=com.example.app00&catalog=fixture-catalog.json`, {
    waitUntil: "domcontentloaded",
  });
  await expect(page.locator(".detail-title")).toHaveText("App 00");
  await audit(page, "detail");
});

test("404 page has no serious/critical axe violations", async ({ page }) => {
  await page.goto(`${BASE}/notfound.html`, { waitUntil: "domcontentloaded" });
  await expect(page.locator("h1")).toBeVisible();
  await audit(page, "404");
});

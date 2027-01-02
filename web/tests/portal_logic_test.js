#!/usr/bin/env node
// SPDX-License-Identifier: AGPL-3.0-only
/* Logic tests for web/assets/portal.js (Sprint 142).
 * Pure-helper coverage for URL state, catalog cache parsing, version collapse,
 * sorting/filtering and the account-role check. No DOM/browser required.
 *
 * Run: node web/tests/portal_logic_test.js
 */
"use strict";

var assert = require("assert");
var portal = require("../assets/portal.js");

var assertions = 0;
function check(name, fn) {
  fn();
  assertions += 1;
  console.log("ok    " + name);
}

check("versionCompare orders numeric segments", function () {
  assert.strictEqual(portal.versionCompare("1.10.0", "1.9.0"), 1);
  assert.strictEqual(portal.versionCompare("1.9.0", "1.10.0"), -1);
  assert.strictEqual(portal.versionCompare("1.0.0", "1.0.0"), 0);
  assert.strictEqual(portal.versionCompare("2.0", "2.0.1"), -1);
});

check("normalizeItem validates ids and store URLs", function () {
  var ok = portal.normalizeItem({
    app_id: "com.example.app",
    name: "Example",
    version: "1.0.0",
    description: "desc",
    type: "game",
    size: 1234,
    sha256: "abc",
    icon_url: "https://store.playos.dev/packages/com.example.app/1.0.0/icon.png",
    url: "https://store.playos.dev/packages/com.example.app/1.0.0/com.example.app-1.0.0.gpk"
  });
  assert.ok(ok);
  assert.strictEqual(ok.iconUrl, "https://store.playos.dev/packages/com.example.app/1.0.0/icon.png");
  assert.ok(ok.packageUrl.indexOf("https://store.playos.dev/") === 0);
  assert.strictEqual(portal.normalizeItem({ app_id: "../evil", version: "1.0.0" }), null);
  assert.strictEqual(portal.normalizeItem(null), null);
  var hostile = portal.normalizeItem({
    app_id: "com.example.hostile",
    version: "1.0.0",
    icon_url: "https://evil.example/icon.png",
    url: "javascript:alert(1)"
  });
  assert.ok(hostile);
  assert.strictEqual(hostile.iconUrl, null);
  assert.strictEqual(hostile.packageUrl, null);
});

check("collapseLatest picks the highest version and counts skipped entries", function () {
  var result = portal.collapseLatest([
    { app_id: "com.example.b", name: "B", version: "1.2.0" },
    { app_id: "com.example.b", name: "B", version: "1.10.0" },
    { app_id: "com.example.a", name: "A", version: "2.0.0" },
    { app_id: "bad id", name: "Bad", version: "1.0.0" },
    "not-an-object",
    null
  ]);
  assert.strictEqual(result.items.length, 2);
  assert.strictEqual(result.skipped, 3);
  var byId = {};
  result.items.forEach(function (item) { byId[item.app_id] = item; });
  assert.strictEqual(byId["com.example.b"].version, "1.10.0");
});

check("sortItems sorts by name, size or updated deterministically", function () {
  var items = [
    { app_id: "b", name: "beta", size: 10 },
    { app_id: "a", name: "Alpha", size: 30 },
    { app_id: "c", name: "gamma", size: 20 }
  ];
  assert.deepStrictEqual(portal.sortItems(items, "name").map(function (i) { return i.app_id; }), ["a", "b", "c"]);
  assert.deepStrictEqual(portal.sortItems(items, "size").map(function (i) { return i.app_id; }), ["b", "c", "a"]);
});

check("computeVisible applies search, type filter and sort", function () {
  var items = [
    { app_id: "com.example.zeta", name: "Zeta", description: "puzzle game", type: "game", size: 50 },
    { app_id: "com.example.alpha", name: "Alpha", description: "theme pack", type: "theme", size: 10 },
    { app_id: "com.example.beta", name: "Beta", description: "another game", type: "game", size: 20 }
  ];
  var q = portal.computeVisible(items, { q: "game", type: "", sort: "name" });
  assert.deepStrictEqual(q.map(function (i) { return i.app_id; }), ["com.example.beta", "com.example.zeta"]);
  var typed = portal.computeVisible(items, { q: "", type: "theme", sort: "name" });
  assert.deepStrictEqual(typed.map(function (i) { return i.app_id; }), ["com.example.alpha"]);
  var bySize = portal.computeVisible(items, { q: "", type: "game", sort: "size" });
  assert.deepStrictEqual(bySize.map(function (i) { return i.app_id; }), ["com.example.beta", "com.example.zeta"]);
});

check("category filter and updated sort use the meta index", function () {
  var items = [
    { app_id: "com.example.zeta", name: "Zeta", type: "game", size: 50 },
    { app_id: "com.example.alpha", name: "Alpha", type: "game", size: 10 },
    { app_id: "com.example.beta", name: "Beta", type: "game", size: 20 }
  ];
  var meta = portal.parseMetaDoc({
    ok: true,
    apps: {
      "com.example.zeta": { name: "Zeta", publisher: "Pub A", categories: ["puzzle"], updated_at: "2026-12-20T00:00:00Z" },
      "com.example.alpha": { name: "Alpha", publisher: "Pub A", categories: ["puzzle", "arcade"], updated_at: "2026-12-25T00:00:00Z" },
      "com.example.beta": { name: "Beta", publisher: "Pub B", categories: ["arcade"], updated_at: "2026-12-22T00:00:00Z" }
    }
  });
  var puzzle = portal.computeVisible(items, { q: "", type: "", category: "puzzle", sort: "name" }, meta);
  assert.deepStrictEqual(puzzle.map(function (i) { return i.app_id; }), ["com.example.alpha", "com.example.zeta"]);
  var updated = portal.computeVisible(items, { q: "", type: "", category: "", sort: "updated" }, meta);
  assert.deepStrictEqual(updated.map(function (i) { return i.app_id; }),
    ["com.example.alpha", "com.example.beta", "com.example.zeta"]);
  var noMeta = portal.computeVisible(items, { q: "", type: "", category: "puzzle", sort: "updated" }, null);
  assert.deepStrictEqual(noMeta.map(function (i) { return i.app_id; }), []);
});

check("categoryLabel renders canonical labels and prettifies unknown slugs", function () {
  var labels = {
    game: "Game", demo: "Demo", "sdk-sample": "SDK Sample", sample: "Sample",
    tool: "Tool", theme: "Theme", audio: "Audio", graphics: "Graphics",
    "asset-pack": "Asset Pack", action: "Action", adventure: "Adventure",
    arcade: "Arcade", puzzle: "Puzzle", racing: "Racing", rpg: "RPG",
    shooter: "Shooter", simulation: "Simulation", sports: "Sports", strategy: "Strategy",
  };
  Object.keys(labels).forEach(function (slug) {
    assert.strictEqual(portal.categoryLabel(slug), labels[slug]);
  });
  assert.strictEqual(portal.CANONICAL_CATEGORIES.length, 19);
  portal.CANONICAL_CATEGORIES.forEach(function (entry) {
    assert.strictEqual(entry.label, labels[entry.slug]);
    assert.ok(entry.group === "kind" || entry.group === "genre");
  });
  assert.strictEqual(portal.categoryLabel("my-cat"), "My cat");
  assert.strictEqual(portal.categoryLabel("  puzzle  "), "Puzzle");
  assert.strictEqual(portal.categoryLabel(""), "");
  assert.strictEqual(portal.categoryLabel(null), "");
});

check("parseMetaDoc and parseAppDetail validate metadata shapes", function () {
  assert.strictEqual(portal.parseMetaDoc(null), null);
  assert.strictEqual(portal.parseMetaDoc({ apps: "nope" }), null);
  var meta = portal.parseMetaDoc({
    apps: {
      "bad id!": { name: "Bad" },
      "com.example.a": { name: "A", publisher: "Pub", categories: ["puzzle", "Bad Cat", 5], updated_at: "2026-12-25T00:00:00Z" }
    }
  });
  assert.deepStrictEqual(Object.keys(meta), ["com.example.a"]);
  assert.deepStrictEqual(meta["com.example.a"].categories, ["puzzle"]);
  assert.strictEqual(meta["com.example.a"].publisher, "Pub");

  var detail = portal.parseAppDetail({
    metadata: {
      publisher: "Pub", categories: ["puzzle"], long_description: "Long",
      homepage: "https://playos.dev/", license: "MIT", screenshots: ["https://store.playos.dev/a.png", 7]
    },
    versions: [
      { version: "1.0.0", type: "game", size: 120, release_notes: "notes", channels: ["prod"], architecture: "x86_64" },
      { version: "1.1.0", type: "game", size: 130, channels: ["prod", "beta"], published_at: "2026-12-30T00:00:00Z" },
      "bogus"
    ]
  });
  assert.ok(detail);
  assert.strictEqual(detail.publisher, "Pub");
  assert.strictEqual(detail.long_description, "Long");
  assert.strictEqual(detail.screenshots.length, 1);
  assert.strictEqual(detail.versions.length, 2);
  assert.strictEqual(detail.versions[0].release_notes, "notes");
  assert.strictEqual(detail.versions[0].architecture, "x86_64");
  assert.strictEqual(portal.parseAppDetail(null), null);
});

check("safeScreenshotUrl enforces the https host allowlist", function () {
  assert.strictEqual(portal.safeScreenshotUrl("https://store.playos.dev/x.png", "store.playos.dev"), "https://store.playos.dev/x.png");
  assert.strictEqual(portal.safeScreenshotUrl("https://store.playos.dev/x.png", "localhost:8142"), "https://store.playos.dev/x.png");
  assert.strictEqual(portal.safeScreenshotUrl("https://cdn.example/x.png", "cdn.example"), "https://cdn.example/x.png");
  assert.strictEqual(portal.safeScreenshotUrl("https://cdn.example/x.png", "localhost:8142"), null);
  assert.strictEqual(portal.safeScreenshotUrl("http://store.playos.dev/x.png", "store.playos.dev"), null);
  assert.strictEqual(portal.safeScreenshotUrl("https://user:pass@store.playos.dev/x.png", "store.playos.dev"), null);
  assert.strictEqual(portal.safeScreenshotUrl("javascript:alert(1)", "store.playos.dev"), null);
  assert.strictEqual(portal.safeLinkUrl("https://playos.dev/"), "https://playos.dev/");
  assert.strictEqual(portal.safeLinkUrl("javascript:alert(1)"), null);
});

check("readURLState defaults and validates sort/category", function () {
  assert.deepStrictEqual(portal.readURLState(""),
    { q: "", type: "", category: "", publisher: "", sort: "name" });
  assert.deepStrictEqual(portal.readURLState("?q=+puzzle+&type=game&sort=size"),
    { q: "puzzle", type: "game", category: "", publisher: "", sort: "size" });
  assert.strictEqual(portal.readURLState("?sort=bogus").sort, "name");
  assert.strictEqual(portal.readURLState("?sort=updated").sort, "updated");
  assert.strictEqual(portal.readURLState("?category=puzzle").category, "puzzle");
  assert.strictEqual(portal.readURLState("?category=Bad%20Value").category, "");
  assert.strictEqual(portal.readURLState("?publisher=Example+Studio").publisher, "Example Studio");
  assert.strictEqual(portal.readURLState("?publisher=%20%20").publisher, "");
  assert.strictEqual(portal.readURLState("?publisher=bad%01value").publisher, "");
  assert.strictEqual(portal.readURLState("?publisher=" + "x".repeat(81)).publisher, "");
});

check("availablePublishers lists sorted unique publishers from the meta index", function () {
  var items = [
    { app_id: "com.example.a" }, { app_id: "com.example.b" }, { app_id: "com.example.c" },
  ];
  var meta = {
    "com.example.a": { publisher: "Example Studio" },
    "com.example.b": { publisher: "Example Labs" },
    "com.example.c": { publisher: "  Example Studio  " },
  };
  assert.deepStrictEqual(portal.availablePublishers(items, meta), ["Example Labs", "Example Studio"]);
  assert.deepStrictEqual(portal.availablePublishers(items, null), []);
  assert.deepStrictEqual(portal.availablePublishers([], meta), []);
  assert.deepStrictEqual(portal.availablePublishers(items, { "com.example.a": { publisher: "bad\u0001" } }), []);
});

check("computeVisible filters by publisher through the meta index", function () {
  var items = [
    { app_id: "com.example.a", name: "Alpha", type: "game" },
    { app_id: "com.example.b", name: "Beta", type: "game" },
    { app_id: "com.example.c", name: "Gamma", type: "theme" },
  ];
  var meta = {
    "com.example.a": { publisher: "Example Studio" },
    "com.example.b": { publisher: "Example Labs" },
    "com.example.c": { publisher: "Example Studio" },
  };
  var studio = portal.computeVisible(items, { q: "", type: "", publisher: "Example Studio", sort: "name" }, meta);
  assert.deepStrictEqual(studio.map(function (i) { return i.app_id; }), ["com.example.a", "com.example.c"]);
  var studioGames = portal.computeVisible(items,
    { q: "", type: "game", publisher: "Example Studio", sort: "name" }, meta);
  assert.deepStrictEqual(studioGames.map(function (i) { return i.app_id; }), ["com.example.a"]);
  var noMeta = portal.computeVisible(items, { q: "", type: "", publisher: "Example Studio", sort: "name" }, null);
  assert.deepStrictEqual(noMeta, []);
  var combined = portal.computeVisible(items,
    { q: "gamma", type: "", publisher: "Example Studio", sort: "name" }, meta);
  assert.deepStrictEqual(combined.map(function (i) { return i.app_id; }), ["com.example.c"]);
  var none = portal.computeVisible(items,
    { q: "beta", type: "", publisher: "Example Studio", sort: "name" }, meta);
  assert.deepStrictEqual(none, []);
});

check("buildURL preserves unrelated params (preview catalog) and drops defaults", function () {
  var preview = portal.buildURL("/", "?catalog=catalog.json", { q: "star", type: "game", sort: "size" });
  assert.strictEqual(preview, "/?catalog=catalog.json&q=star&type=game&sort=size");
  var defaults = portal.buildURL("/", "?catalog=catalog.json&q=star&type=game&sort=size",
    { q: "", type: "", sort: "name" });
  assert.strictEqual(defaults, "/?catalog=catalog.json");
  var publisherUrl = portal.buildURL("/", "", { q: "", type: "", publisher: "Example Studio", sort: "name" });
  assert.strictEqual(publisherUrl, "/?publisher=Example+Studio");
  assert.strictEqual(portal.buildURL("/", "?publisher=Old", { q: "", type: "", sort: "name" }), "/");
  assert.strictEqual(portal.buildURL("/", "?q=old", { q: "new name", type: "", sort: "name" }), "/?q=new+name");
});

check("parseCache validates shape and normalizes fields", function () {
  assert.strictEqual(portal.parseCache(null), null);
  assert.strictEqual(portal.parseCache("not json"), null);
  assert.strictEqual(portal.parseCache(JSON.stringify({ etag: "x" })), null);
  var parsed = portal.parseCache(JSON.stringify({
    etag: "\"abc\"", bodyHash: "deadbeef", generatedAt: "2027-01-01T00:00:00Z",
    items: [{ app_id: "com.example.a", version: "1.0.0" }], savedAt: 5
  }));
  assert.ok(parsed);
  assert.strictEqual(parsed.etag, "\"abc\"");
  assert.strictEqual(parsed.bodyHash, "deadbeef");
  assert.strictEqual(parsed.items.length, 1);
  assert.strictEqual(parsed.savedAt, 5);
  assert.strictEqual(portal.cacheKey("/api/x"), "playos.catalog.v1:/api/x");
});

check("publisher role check and page size constants", function () {
  assert.strictEqual(portal.isPublisherRole(["player", "publisher"]), true);
  assert.strictEqual(portal.isPublisherRole(["admin"]), true);
  assert.strictEqual(portal.isPublisherRole(["player"]), false);
  assert.strictEqual(portal.isPublisherRole(undefined), false);

check("isEarlybirdSession parks earlybird accounts and lets admin/publisher through", function () {
  assert.strictEqual(portal.isEarlybirdSession(null), false);
  assert.strictEqual(portal.isEarlybirdSession({ authenticated: false, roles: ["earlybird"] }), false);
  assert.strictEqual(portal.isEarlybirdSession({ authenticated: true, roles: ["player", "earlybird"] }), true);
  assert.strictEqual(portal.isEarlybirdSession({ authenticated: true, early_bird: true, roles: [] }), true);
  assert.strictEqual(portal.isEarlybirdSession({ authenticated: true, roles: ["player", "earlybird", "admin"] }), false);
  assert.strictEqual(portal.isEarlybirdSession({ authenticated: true, roles: ["player", "earlybird", "publisher"] }), false);
  assert.strictEqual(portal.isEarlybirdSession({ authenticated: true, roles: ["player"] }), false);
});
  assert.strictEqual(portal.PAGE_SIZE, 24);
  assert.deepStrictEqual(portal.SORTS, ["name", "size", "updated"]);
});

check("fnv1a and formatSize helpers behave", function () {
  assert.strictEqual(portal.fnv1a("hello"), portal.fnv1a("hello"));
  assert.notStrictEqual(portal.fnv1a("hello"), portal.fnv1a("hello!"));
  assert.strictEqual(portal.formatSize(0), "");
  assert.strictEqual(portal.formatSize(2048), "2.0 KB");
  assert.strictEqual(portal.formatSize(5 * 1024 * 1024), "5.00 MB");
});

check("parseFeaturedDoc validates ids, dedupes and caps the list", function () {
  assert.deepStrictEqual(portal.parseFeaturedDoc(null), []);
  assert.deepStrictEqual(portal.parseFeaturedDoc({ ok: true, items: "x" }), []);
  var parsed = portal.parseFeaturedDoc({
    ok: true,
    items: [
      { app_id: "com.example.a", blurb: "  pick  " },
      { app_id: "../bad", blurb: "x" },
      { app_id: "com.example.a", blurb: "dup" },
      { app_id: "com.example.b" },
    ],
  });
  assert.strictEqual(parsed.length, 2);
  assert.strictEqual(parsed[0].app_id, "com.example.a");
  assert.strictEqual(parsed[0].blurb, "pick");
  assert.strictEqual(parsed[1].blurb, "");
  var many = [];
  for (var i = 0; i < 30; i++) many.push({ app_id: "com.example.app" + i });
  assert.strictEqual(portal.parseFeaturedDoc({ items: many }).length, 20);
});

check("shelfNewItems orders by meta updated_at desc with app_id tie-break", function () {
  var items = [
    { app_id: "com.example.a" }, { app_id: "com.example.b" }, { app_id: "com.example.c" },
  ];
  var meta = {
    "com.example.a": { updated_at: "2027-01-01T00:00:00Z" },
    "com.example.b": { updated_at: "2027-01-03T00:00:00Z" },
    "com.example.c": { updated_at: "2027-01-01T00:00:00Z" },
  };
  var fresh = portal.shelfNewItems(items, meta, 6);
  assert.deepStrictEqual(fresh.map(function (i) { return i.app_id; }), ["com.example.b", "com.example.a", "com.example.c"]);
  assert.deepStrictEqual(portal.shelfNewItems(items, null, 6), []);
  assert.strictEqual(portal.shelfNewItems(items, meta, 2).length, 2);
});

check("store presentation helpers validate accent, description, homepage and logo", function () {
  assert.strictEqual(portal.storeAccent("#22ccff"), "#22ccff");
  assert.strictEqual(portal.storeAccent("#12345"), "");
  assert.strictEqual(portal.storeAccent("blue"), "");
  assert.strictEqual(portal.storeDescription("  Community store  "), "Community store");
  assert.strictEqual(portal.storeDescription("bad\u0001text"), "");
  assert.strictEqual(portal.storeDescription("x".repeat(301)), "");
  assert.strictEqual(portal.storeHomepage("https://store.playos.dev/"), "https://store.playos.dev/");
  assert.strictEqual(portal.storeHomepage("javascript:alert(1)"), "");
  assert.strictEqual(portal.storeHomepage("http://store.playos.dev/"), "");
  assert.strictEqual(portal.storeLogoUrl("/assets/logo.svg", "store.playos.dev"), "/assets/logo.svg");
  assert.strictEqual(portal.storeLogoUrl("/../secret.svg", "store.playos.dev"), null);
  assert.strictEqual(portal.storeLogoUrl("https://store.playos.dev/logo.png", "store.playos.dev"), "https://store.playos.dev/logo.png");
  assert.strictEqual(portal.storeLogoUrl("https://evil.example/logo.png", "store.playos.dev"), null);
  var info = portal.parseStoreInfo({
    store_id: "official", name: "Test Store", public_key_fingerprint: "fp",
    description: "Desc", homepage: "https://store.playos.dev/", accent: "#22ccff",
    logo_url: "/assets/logo.svg",
  }, "store.playos.dev");
  assert.strictEqual(info.name, "Test Store");
  assert.strictEqual(info.description, "Desc");
  assert.strictEqual(info.accent, "#22ccff");
  assert.strictEqual(info.logo_url, "/assets/logo.svg");
  var fallback = portal.parseStoreInfo({ accent: "nope", logo_url: "https://evil.example/x.png" }, "store.playos.dev");
  assert.strictEqual(fallback.accent, "");
  assert.strictEqual(fallback.logo_url, "");
  assert.strictEqual(fallback.store_id, "official");
});

console.log("portal logic tests OK (" + assertions + " groups)");

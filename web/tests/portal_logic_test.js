#!/usr/bin/env node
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

check("sortItems sorts by name or size deterministically", function () {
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

check("readURLState defaults and validates sort", function () {
  assert.deepStrictEqual(portal.readURLState(""), { q: "", type: "", sort: "name" });
  assert.deepStrictEqual(portal.readURLState("?q=+puzzle+&type=game&sort=size"),
    { q: "puzzle", type: "game", sort: "size" });
  assert.strictEqual(portal.readURLState("?sort=bogus").sort, "name");
});

check("buildURL preserves unrelated params (preview catalog) and drops defaults", function () {
  var preview = portal.buildURL("/", "?catalog=catalog.json", { q: "star", type: "game", sort: "size" });
  assert.strictEqual(preview, "/?catalog=catalog.json&q=star&type=game&sort=size");
  var defaults = portal.buildURL("/", "?catalog=catalog.json&q=star&type=game&sort=size",
    { q: "", type: "", sort: "name" });
  assert.strictEqual(defaults, "/?catalog=catalog.json");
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
  assert.strictEqual(portal.PAGE_SIZE, 24);
  assert.deepStrictEqual(portal.SORTS, ["name", "size"]);
});

check("fnv1a and formatSize helpers behave", function () {
  assert.strictEqual(portal.fnv1a("hello"), portal.fnv1a("hello"));
  assert.notStrictEqual(portal.fnv1a("hello"), portal.fnv1a("hello!"));
  assert.strictEqual(portal.formatSize(0), "");
  assert.strictEqual(portal.formatSize(2048), "2.0 KB");
  assert.strictEqual(portal.formatSize(5 * 1024 * 1024), "5.00 MB");
});

console.log("portal logic tests OK (" + assertions + " groups)");

# PlayOS Store web portal (Sprint 133, extended by Sprint 142)

Static, dependency-free player storefront for `https://store.playos.dev`, embedded into
`marketplaced` (`embed.go` → `FS()`). It reads the signed catalog from the same origin
(`/api/v1/marketplace/catalog.json`), store identity from `/api/v1/marketplace/store`, and
signs players in with their PlayOSUniverse account at `auth.playos.dev`.

## Layout

- `index.html` — signed-out front page (Sign in / Create account through playos.dev) +
  catalog grid with search, type filter, sort, "Load more" paging, offline/notice banners
  and the "How downloads are verified" disclosure
- `app.html` — app detail and `.gpk` download (`/app/<app_id>`, also reachable as
  `app.html?id=<app_id>` which forwards to the canonical URL client-side)
- `notfound.html` — themed 404 page (served for unknown/invalid `/app/<app_id>`)
- `assets/tokens.css` — vendored design tokens (byte-identical copy of
  `playos-foundation/site/assets/tokens.css`; linked before `portal.css`)
- `assets/portal.css` — PlayOS/OpenXMB theme (glass cards, nav, footer, focus ring, account
  menu, verification disclosure, touch-target sizing; consumes the tokens)
- `assets/fonts/` — Space Grotesk + IBM Plex Sans/Mono WOFF2 subsets (OFL, from the Foundation
  site; `@font-face` uses WOFF2 only)
- `tools/check-web-tokens.sh` — vendored tokens pin, no token re-declarations, shared classes
- `assets/config.js` — `PLAYOS_AUTH_ORIGIN`, `PLAYOS_CATALOG_URL`
- `assets/portal.js` — catalog loading, URL query state, cache, detail view, session header
- `tests/portal_logic_test.js` — Node logic tests for the pure helpers (no browser needed)

## Behaviour (Sprint 142)

- **Canonical URLs:** catalog cards link to `/app/<app_id>`; `/app.html?id=<id>` redirects
  client-side to the canonical path. In `?catalog=` preview mode cards keep using
  `app.html?id=…&catalog=…`.
- **URL state:** `?q=`, `?type=` and `?sort=name|size` (default `name`) live in the query
  string. Typing uses `history.replaceState`; filter/sort changes use `pushState`; back and
  forward restore controls, results and scroll position (scroll is saved in
  `history.state.scrollY` before leaving and restored after the first render). Unknown
  query params (including `catalog`) are preserved.
- **Catalog cache:** the last catalog is cached in `localStorage` under
  `playos.catalog.v1:<catalog URL>` as `{etag, bodyHash, generatedAt, items, savedAt}`.
  Cached data paints immediately and is revalidated with `If-None-Match`; a `304` (or an
  unchanged body hash) does not re-render. When a refresh fails and a cached catalog exists,
  the cached catalog stays visible with an "Offline — showing the last known catalog" banner.
- **Detail hand-off:** clicking a card stores the catalog in `sessionStorage` so the detail
  page renders without a second catalog request; deep links read the cache (painting
  immediately and revalidating in the background) or fetch the catalog.
- **Store identity:** `/api/v1/marketplace/store` supplies the store name, store key
  fingerprint and official/community status (footer, verification disclosure, detail badge
  and Source cell). `/api/v1/marketplace/store` failures fall back to "PlayOS Store".
- **Session menu:** `/auth/session` returns `{enabled, authenticated, sub, email, username,
  roles}` (roles are the caller's own realm roles). The signed-in header opens an account
  menu with **Publisher console** (`auth.playos.dev/publisher`) only when `roles` contains
  `publisher` or `admin`, plus Log out.
- **States:** distinct empty / no-match (with Clear filters) / offline / unavailable states;
  a notice reports entries that could not be shown; the result count is the only `aria-live`
  region.
- **CSP:** the static HTML ships the production policy (`connect-src 'self'
  https://auth.playos.dev`). For local/LAN stacks, `marketplaced` injects extra connect-src
  origins from `PLAYOS_MARKETPLACE_PORTAL_EXTRA_CONNECT_SRC` (comma-separated, validated
  http(s) origins or `'self'`; empty in production — `test-public-local.sh` sets it).

## Local preview

```sh
cd playos-marketplace/web
curl -fsS https://store.playos.dev/api/v1/marketplace/catalog.json -o catalog.json
python3 -m http.server 8000
# open http://localhost:8000/?catalog=catalog.json
```

`?catalog=` overrides the catalog URL for standalone preview (do not commit `catalog.json`);
network calls to the store API (`/api/v1/marketplace/store`, `/auth/session`) simply fail
and fall back to their neutral defaults in preview. Opening `/` signed-out shows the Store
front page.

## Tests

- `go test ./internal/httpapi/` (root module) covers `/`, `/app/<id>`, `/app.html?id=`,
  `/assets/*`, traversal rejection, 404 pages, the production CSP (and configured dev-origin
  injection), shell landmarks/controls and unchanged API endpoints.
- `node --check assets/portal.js` and `node web/tests/portal_logic_test.js` cover the JS
  syntax and the pure URL-state/cache/version/sort/filter/role helpers.
- `bash web/tools/check-web-tokens.sh` checks the vendored tokens pin, the shared component
  class contract and that no portal stylesheet re-declares canonical tokens.
  `marketplace-verify.yml` runs the logic tests and the token check in its `portal assets` step.

## Rich app pages (Sprint 146)

- `/app/<app_id>` is server-rendered: `marketplaced` injects an escaped head (title,
  description, canonical, Open Graph/Twitter, JSON-LD `SoftwareApplication`) between the
  `<!-- portal-head-start -->` / `<!-- portal-head-end -->` markers of the embedded
  `web/app.html` and preserves `data-page="app"`, `#app-detail`, script tags and the
  `connect-src 'self' https://auth.playos.dev;` CSP substring (dev-origin CSP injection still
  applies). `/app.html?id=<id>` is a 302 to `/app/<id>`; `/app/<id>/` works too.
- New routes: `GET /app/<app_id>/og.png` (1200×630 stdlib PNG with ETag/`public, max-age=3600`
  and monogram fallback), `GET /robots.txt`, `GET /sitemap.xml` (prod-published apps only).
- The detail page consumes the Sprint 145 metadata (`GET /api/v1/marketplace/apps/{id}` and
  `/api/v1/marketplace/meta.json`) and renders publisher, category chips, long description,
  release notes, version history, screenshots + lightbox, related rows, install guidance and
  a sideload disclosure. The signed catalog stays authoritative for version/size/sha256/url.
- Screenshot URLs are allowlisted to `store.playos.dev` or the page origin (the CSP
  `img-src` allowlist) and rendered with `loading="lazy"` + `referrerpolicy="no-referrer"`.
- Catalog: category chips (`?category=`) and "Recently updated" sort (`?sort=updated`) from
  `meta.json`; hidden/disabled when metadata is unavailable. View Transitions are
  progressive (`startViewTransition` / `@view-transition`) and disabled under reduced motion.
- Catalog publisher filter: the `#publisher-filter` select lists the distinct non-empty
  `publisher` values from `meta.json` (sorted, enabled with ≥2 publishers), filters the
  catalog (`?publisher=`, URL state + history/scroll restore), clears on "Clear filters" and
  hides the shelves while active; unknown values in the URL fall back to all publishers. The
  detail page "By <publisher>" line links into `/?publisher=<publisher>`.
- Asset versions: `portal.css?v=10`, `portal.js?v=12`, `i18n.js?v=1`, `config.js?v=3`, `tokens.css?v=1` —
  bump them in the pages that link them **and** in `internal/httpapi/portal_test.go`, and
  bump `VERSION` in `web/sw.js` (its precache list names the versioned assets).
- **Sprint 149:** store presentation fields from `GET /api/v1/marketplace/store`
  (`description`, `homepage`, `accent`, `logo_url`, validated and applied by
  `applyStoreInfo` — accent via `--accent`, description/homepage/logo into
  `#store-description`/`#store-homepage`/`#store-logo`); the `#shelves` container renders
  the **Featured** shelf (`featured.json`, with blurbs) and **New** shelf (top 6 by
  `meta.json` `updated_at`, tie-break app id) joined with the signed catalog, hidden while
  filters/search are active; the catalog is fetched together with `meta.json` and
  `featured.json` before first paint (no CLS). `web/sw.js` is a conservative service worker
  (navigations network-first with cached shell fallback; `/assets/*` cache-first; catalog,
  meta, featured, store and app-detail GETs stale-while-revalidate; never admin/auth/
  mutations/previews/redirects; versioned caches purged on activate; registered from
  `portal.js` after `window.load` on secure origins only). The portal does not display
  download counts; the publisher console does.

- **Sprint 150 (localization):** `web/i18n/{en,de}.json` hold all portal strings
  (`de` flagged community draft with per-key fallback); `web/assets/i18n.js?v=1`
  (loaded `config.js` → `i18n.js` → `portal.js`, all `defer`) selects the locale
  (`?lang=`, `localStorage` `playos.lang`, browser language), applies
  `data-i18n`/`data-i18n-attr`, sets `<html lang>`, injects the footer language
  switcher and exposes `window.PlayOSI18n`; `portal.js` boots after
  `PlayOSI18n.ready` and always calls `t("key", null, "English fallback")`.
  `web/embed.go` embeds `i18n`; `web/tools/i18n-check.py` enforces parity and key
  usage in `marketplace-verify.yml`; the service worker (`playos-store-v12`)
  precaches `/i18n/en.json`, `/i18n/de.json` and `i18n.js` and serves `/i18n/*`
  cache-first for offline use. `notfound.html` (CSP `script-src 'none'`) stays
  English. Lighthouse script budget raised to 98,304 B for the loader/locale
  strings (total scripts ~88 KB, performance 100).

- **Sprint 158 (app display metadata):** catalog and detail category chips render
  `categoryLabel(slug)` — human labels from `category.<slug>` i18n keys (en/de) with
  the canonical English table fallback and prettified unknown slugs — while
  `data-category`/`?category=` stay slugs; the Publisher filter and detail link use
  the `meta.json` publisher display name (app-level override or package fallback).
  See `AGENTS.md` and `playos-spec/src/marketplace.md` §12 for the API contract.

## Browser tests (Sprint 144, extended by Sprint 146)

`web-test/` holds the committed Playwright + Lighthouse tooling (dev/CI only, outside the
embedded `web/` tree): `tests/portal.spec.js` (the Sprint 142 smoke checks against
`fixtures/catalog.json` — pagination, malformed notice, store identity, URL state,
reload/back/scroll restore, handoff with no second catalog request, `If-None-Match`/304,
offline banner, no-match clear, role-gated account menu, signed-out guest browse, deep link
and the `/app.html?id=` → `/app/<id>` redirect), `tests/detail.spec.js` (Sprint 146: rich
detail from `fixtures/app-detail.json` + `fixtures/meta.json`, catalog precedence over
conflicting metadata, screenshots lightbox with keyboard/Escape and focus restore, related
rows, category chips + Recently updated sort with URL state, metadata-less fallback, View
Transitions gated on reduced motion), `tests/a11y.spec.js` (axe, 0 serious/critical on
catalog, signed-out front, detail and 404) and `tests/visual.spec.js` with baselines in
`tests/visual.spec.js-snapshots/`, plus `tests/storefront.spec.js` (Sprint 149: shelves,
store theming valid/hostile) and `tests/offline.spec.js` (SW-allowed offline shell +
catalog, cache purge, preview mode without registration) and `tests/publisher.spec.js`
(publisher filter options/filtering/URL round-trip, unknown-value fallback, detail-page
publisher link into the filtered catalog). `playwright.config.js` sets
`serviceWorkers: "block"` for every suite except the offline spec and runs `serve.py`
(fixture APIs + static `web/`, including `/sw.js`).

```sh
cd web-test
npm ci
npx playwright install chromium
npx playwright test
python3 serve.py 8142 &          # fixture server for Playwright + Lighthouse (web/ + fixtures/*.json)
CHROME_PATH="$(node -e 'console.log(require("playwright").chromium.executablePath())')" \
  npx lhci autorun --config=lighthouserc.json          # mobile
CHROME_PATH="$(node -e 'console.log(require("playwright").chromium.executablePath())')" \
  npx lhci autorun --config=lighthouserc.desktop.json  # desktop
```

The Playwright config serves `web/` with `python3 serve.py` (the fixture server used by
Lighthouse and manual previews: it serves `web/` plus the fixture endpoints same-origin) and
the specs route `/auth/session`, `/api/v1/marketplace/store`, the catalog, `meta.json`,
`featured.json` and `/api/v1/marketplace/apps/*` (all external hosts are aborted);
`support.js` exposes `installRoutes`/`openCatalog`. `PORT` overrides 8142 locally. Refresh baselines only with evidence: `npx playwright test tests/visual.spec.js
--update-snapshots`.

Lighthouse budgets (S146, `lighthouserc.json` mobile + `lighthouserc.desktop.json` desktop):
performance ≥0.85, accessibility ≥0.95, best-practices ≥0.90, SEO ≥0.90, LCP ≤2000 ms,
CLS ≤0.05, TBT ≤200 ms, script ≤81,920 B, stylesheet ≤51,200 B, image ≤819,200 B; external
hosts (`auth.playos.dev`, `store.playos.dev`) are blocked, `is-on-https` is skipped for the
local HTTP server and Chrome runs with `--no-sandbox`. `marketplace-verify.yml` runs the
Playwright suite and both Lighthouse configs.

## Publisher license display

The app detail page shows the publisher-chosen `license` metadata (SPDX identifier or short text) and falls back to “License not specified”; it links to https://playos.dev/licenses.html. PlayOS code licenses do not apply to publisher packages.

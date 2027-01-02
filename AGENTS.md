> **License:** see [`README.md`](README.md) `## License`, `LICENSE` and `NOTICE`/`THIRD_PARTY_NOTICES.md`.

# AGENTS.md — playos-marketplace

Guidance for AI agents and contributors working in this repository.

## What this repository is

The open **PlayOS Marketplace**: publishing, discovering, installing, and
updating PlayOS applications, games, themes, and developer content. Marketplace
behavior is specified in `playos-spec` (Part XI); this repository implements it.

The governing spec chapters now exist:

- **Part X — Package Format (`.gpk`)** → `playos-spec/src/package-format.md`
  (container layout, header JSON, Merkle tree, signature, install/rollback).
- **Part XI — Cloud and Marketplace** → `playos-spec/src/marketplace.md`
  (catalog format, multi-store model, entitlements, publishing, trust).
- **Part XII — Store Client Surface** → `playos-spec/src/store-client.md`
  (`playos_store.h`, worker-process model, shell Store screen, error model).

Schemas: `playos-spec/schemas/gpk-header-v1.json`, `schemas/catalog-v1.json`.
The historical `.play` extension is superseded by **`.gpk`**.

## Golden rules

1. **SDK-first.** A developer using the PlayOS SDK can publish without owning a
   PlayOS device. Do not assume the publisher is on a runtime device.
2. **Multiple store sources.** Clients support official, community, OEM,
   private, and LAN stores. Never hard-code a single store.
3. **Self-hostable.** A store must be runnable by communities/OEMs/individuals.
4. **Spec first.** Package format (`.gpk`), signing, entitlements, and catalog
   behavior are specified in `playos-spec` before implementation.
5. **Trust.** Verify package signatures; respect permissions and the trust
   model.

## Implemented surface (Sprint 117, extended by Sprint 126)

- **Service:** `cmd/marketplaced` + `internal/{config,auth,keys,canonical,catalog,gpk,
  storage,market,httpapi,ed25519stream}` implement the API-first marketplace (upload/
  verify/store, draft/publish/unpublish, store-key-signed catalog, package downloads,
  Keycloak publisher/admin RS256 JWT auth, PostgreSQL metadata, filesystem storage).
  Contract: `api/marketplace-v1.yaml`; guide: `docs/selfhost.md`.
- **Build/test:** Go 1.22 module (`github.com/PlayOS-Foundation/playos-marketplace`,
  `github.com/lib/pq` only); `go test ./...`, `go vet ./...`, `go build ./...`;
  CI `.github/workflows/marketplace-verify.yml`; dev stack
  `deploy/docker-compose.dev.yml`.
- **Device store worker (Sprint 24):** `worker/` is a C99 CMake project building
  `/usr/bin/playos-store-worker` (one request per process: `refresh-catalog`, `install`,
  `update`, `uninstall`). It reads `/data/config/stores.json`, fetches/verifies signed
  catalogs and `.gpk` packages with `libplayos-verify` (playos-runtime) + libcurl, extracts
  to `.new` / swaps `.old`, writes device-local HMAC entitlements and emits JSON-line
  events on `PLAYOS_STORE_EVENT_FD`. Build host tests with `cmake -S worker -B worker/build
  && cmake --build worker/build && ctest --test-dir worker/build` (requires a built
  `playos-runtime/build/libplayos-verify.a`, or pass `-DPLAYOS_VERIFY_LIB=...`).
  `PLAYOS_STORE_FAULT_TEST=swap` is a test-only rollback seam.
- **Publisher tooling:** `playos publish --store <http(s)-url> --token <t>` lives in
  `playos-tools/sdk/py/playos_cli/store.py` (Sprint 117); device store worker/client
  (`playos-store-worker`) and shell Store screens are Sprints 24/119.
- **Channels and metadata (Sprint 126):** migration `0003_release_channels.sql` adds
  `package_channels` (`dev`/`beta`/`prod`), `packages.release_notes`/`categories` and
  `marketplace_audit`; endpoints `.../channels/{channel}/publish|unpublish`,
  `GET .../channels`, `PUT .../metadata`, `GET admin/audit`; `catalog.json?channel=`
  serves signed per-channel `catalog-v1` documents (official default stays prod-only);
  `PLAYOS_MARKETPLACE_CLIENTS` default is `playos-web,playos-publisher,playos-cli`.
  **S147:** `GET /api/v1/marketplace/admin/audit` gained additive `kind` (validated against
  `channel_publish|channel_unpublish|metadata_update|app_metadata_update`), `actor_sub` and
  `offset` parameters (`market.AuditQuery` on `Repository.ListAudit`, Postgres + memory);
  OpenAPI updated; the publisher console itself (`auth.playos.dev/publisher`) is hosted by
  the `playos-cloud` BFF, which proxies `/publisher/api/marketplace/*` here.
  **S149:** additive store presentation fields on `/store` (`description`, `homepage`,
  `accent`, `logo_url` — config-validated, present only when configured); migration
  `0005_store_featured.sql` (`store_featured` + `marketplace_audit_kind_check` gains
  `featured_update`) with admin `GET/PUT /api/v1/marketplace/admin/featured` (audited) and
  public `featured.json`; migration `0006_package_downloads.sql` with aggregate counters on
  successful `.gpk` GETs, owner/admin `…/packages/{app}/{ver}/stats` and owner/admin-only
  `downloads` in package DTOs (public detail unchanged); portal `featured.json`/`New` shelves,
  store theming, service worker `web/sw.js` (embedded + `GET /sw.js` headers; Caddy route in
  `playos-cloud`); portal asset pins `portal.css?v=10`/`portal.js?v=12`/`i18n.js?v=1`; the Sprint 176 pre-launch store gate lives in `internal/httpapi/prelaunch.go` (`PLAYOS_MARKETPLACE_PRELAUNCH` + `PLAYOS_MARKETPLACE_AUTH_SESSION_URL`, device worker/site-data User-Agent allowlist); `web-test` runs
  `serve.py` with `serviceWorkers: "block"` by default plus `storefront.spec.js` and
  `offline.spec.js`.
- **Localization (Sprint 150):** `web/i18n/{en,de}.json` + `web/assets/i18n.js`
  (SPDX, `PlayOSI18n` loader, `?lang=`/`localStorage`, `data-i18n`/`data-i18n-attr`,
  footer switcher); `web/embed.go` embeds `i18n`; `web/tools/i18n-check.py` parity
  + usage checker wired into CI; `portal.js` boot waits on `PlayOSI18n.ready` and
  wraps JS UI strings in `t("key", null, "fallback")`; SW `playos-store-v12`
  precaches and cache-first serves `/i18n/*`; `notfound.html` stays English
  (`script-src 'none'`); LHCI script budget 98,304 B.
- **Store app display metadata (Sprint 158):** migration `0007_app_metadata_display.sql`
  adds `app_metadata.publisher` (display name override, ≤80 chars) and
  `app_metadata.categories` (≤8 slugs); `PUT /apps/{id}/meta` accepts both (empty
  clears; audited as `app_metadata_update`), `meta.json`/`apps/{id}` return the
  override or package `publisher_name` fallback and the sorted union of app-level +
  published-version categories; OpenAPI updated; portal `CANONICAL_CATEGORIES` +
  `categoryLabel(slug)` (labels from `category.<slug>` i18n keys with English table
  fallback; unknown slugs prettified; `?category=` stays slug) applied to catalog
  and detail chips; `portal.js?v=12`, SW `playos-store-v12`, `web/i18n` 113 keys;
  tests `TestAppMetadataPublisherAndCategories`, logic 19 groups, `publisher.spec.js`.
- **Store-hosted screenshot media (Sprint 177):** `internal/httpapi/media.go` adds
  `PUT/DELETE /api/v1/marketplace/apps/{app_id}/media/{name}` (raw PNG/JPEG body; owner or
  admin; name `^[a-z0-9][a-z0-9._-]{0,63}$` with `.png`/`.jpg`/`.jpeg` matching the sniffed
  type; `image.DecodeConfig` 16–4096 px; `PLAYOS_MARKETPLACE_MAX_MEDIA_BYTES` default 5 MiB;
  16 files per app; overwrite allowed), `GET /api/v1/marketplace/apps/{app_id}/media`
  (public list) and public `GET/HEAD /media/{app_id}/{name}` (ETag SHA-256, 304,
  `Cache-Control: public, max-age=300`, `nosniff`, inline); storage
  `<data>/media/<app_id>/<name>`; audit kinds `media_upload`/`media_delete` (migration
  `0008_marketplace_media.sql`, S175's migration is `0009`); `/media/*` is a pre-launch
  data path; `storage.FS.List`; `docs/publisher-media.md`; portal/worker/`catalog-v1`
  unchanged.
- **Delta updates (Sprint 132):** `internal/delta` verifies `.gpd` (`gpd-1`) deltas and
  builds/signs `deltas-v1` indexes; `POST /api/v1/marketplace/packages/{app}/{ver}/deltas`
  uploads/stores delta blobs under `deltas/<app>/<from>/<to>/` with `package_deltas`
  metadata (migration 0002); `GET /api/v1/marketplace/deltas.json` serves the
  store-key-signed index; `GET /deltas/...` serves Range/ETag downloads; retention
  `PLAYOS_MARKETPLACE_DELTA_MAX_BASES` (default 3). Worker `update` uses a matching
  delta and transparently falls back to the full `.gpk`; `PLAYOS_STORE_FAULT_TEST=delta`
  forces fallback in tests. `catalog-v1`/GPK1 stay unchanged.
- **Web portal (Sprint 133):** `web/` is the static PlayOS Store player storefront
  (PlayOS/OpenXMB theme + self-hosted fonts copied from `playos-foundation/site/assets`),
  embedded into `marketplaced` via `go:embed`. `GET /` serves a signed-out front page
  (Sign in / Create account via `playos.dev/signin.html|signup.html?next=`, or "Browse the
  catalog without signing in") and the catalog UI for authenticated sessions, `GET
  /app/<app_id>` the app detail (clean 404 page for unknown/invalid ids), `GET /assets/*`
  the embedded assets; all API/package/delta routes are unchanged. The portal reads the
  signed `/api/v1/marketplace/catalog.json` same-origin (latest version per `app_id`),
  links the package `url`, validates/escapes catalog strings and URLs, and talks to the
  `auth.playos.dev` BFF for player sign-in (allowlisted `next` + exact-origin CORS).
  Preview: `web/README.md` (`python3 -m http.server` with `?catalog=catalog.json`); tests
  `internal/httpapi/portal_test.go` and `node web/tests/portal_logic_test.js`.
  **S142 additions:** URL query state (`q`/`type`/`sort`) with history + scroll restore,
  `localStorage` catalog cache with `If-None-Match` revalidation and offline banner,
  sessionStorage hand-off to the detail page, canonical `/app/<app_id>` (client redirect from
  `/app.html?id=`), store identity/key fingerprint via `/api/v1/marketplace/store`, account
  menu with Publisher link from `/auth/session` `roles`, and server-side CSP injection of
  `PLAYOS_MARKETPLACE_PORTAL_EXTRA_CONNECT_SRC` (empty in production) — static HTML carries
  the production `connect-src` only. `portal.js` exports pure helpers on `module.exports`
  for the Node tests and skips boot when there is no DOM.
  **S146 additions:** server-rendered `/app/<app_id>` head injection (escaped title/description/
  canonical/OG/Twitter/JSON-LD between `portal-head-start|end` markers in `web/app.html`),
  `/app.html?id=` 302 redirect, `/app/<id>/og.png` (bounded stdlib PNG, ETag/cache, monogram
  fallback), `/robots.txt` + `/sitemap.xml`, rich detail from the S145 metadata (publisher,
  chips, long description, release notes, version history, screenshots lightbox, related rows,
  install guidance + sideload disclosure; catalog wins on version/size/sha256/url), catalog
  category chips (`?category=`) + "Recently updated" sort (`?sort=updated`), View Transitions
  with reduced-motion fallback; asset versions `portal.css?v=7`, `portal.js?v=6`;
  `web-test/` gains `serve.py`, `lighthouserc.json`/`lighthouserc.desktop.json` (`@lhci/cli`),
  `tests/detail.spec.js` and fixtures `meta.json`/`app-detail.json`.
  **S145 additions:** unsigned storefront metadata views — `GET /api/v1/marketplace/meta.json`
  (prod-published, latest version per app by numeric-segment comparison, ETag/304),
  extended `GET /api/v1/marketplace/apps/{app_id}` (top-level `metadata` + per-version
  `channels`/`architecture`) and `PUT /api/v1/marketplace/apps/{app_id}/meta` (owner/admin,
  partial update, 32 KiB cap, audited as `app_metadata_update`), backed by migration
  `0004_app_metadata.sql` (`app_metadata` table + `marketplace_audit_kind_check`); signed
  `catalog-v1` bytes stay unchanged.
  **S143 additions:** `web/assets/tokens.css` (vendored byte-identical copy of
  `playos-foundation/site/assets/tokens.css`, pinned in `web/tools/check-web-tokens.sh`),
  WOFF2-only `@font-face` + font preloads, pointer-gated hover rules and token-based motion
  timings (`playos-foundation/docs/web-motion.md`, `--motion-*`). Bump `portal.css` asset
  version in the three pages and `portal_test.go` when the stylesheet changes.
- **VPS storage/deployment:** Sprint 118 (`playos-cloud` identity compose/Caddy + dedicated
  Hetzner volume at `/srv/marketplace`, `store.playos.dev`); `marketplaced` uses
  `PLAYOS_MARKETPLACE_STORE_KEY[_FILE]` and `PLAYOS_MARKETPLACE_ALLOWED_PUBKEYS`.
- **Fixtures:** `internal/gpk/testdata/fixture.gpk` (generated by `playos pkg package` with
  the test-only seed in `gpk_test.go`) and `internal/catalog/testdata/catalog.json`
  (generated by Python `playos_cli.store`; `catalog_test.go` asserts byte equality).
- Never commit real store/package seeds, `.env`, generated catalogs or data directories.

## Where things go

- Marketplace services, publishing flows, and client integration live here.
- The package format and entitlement contracts live in `playos-spec`.
- The VPS deployment pieces live in `playos-cloud/identity` and `playos-marketplace/docs`.

## Container user (Sprint 120)

The runtime image runs as uid/gid 65532 (`USER 65532:65532`). When deployed on the VPS, `/srv/marketplace` and the store-key seed mounted at `/run/secrets/store-key.sec` must be owned by 65532 (volume dirs 755, store-key seed 600, parent `marketplace/` 700); the official VPS runbook is `docs/vps-deploy.md` and `playos-cloud/docs/security-hardening.md`.

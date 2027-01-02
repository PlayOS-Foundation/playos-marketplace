# Hosting the PlayOS Marketplace (API-first, Sprint 117)

`marketplaced` is a self-hostable Go service that lets authenticated publishers
upload signed `.gpk` packages, stores metadata in PostgreSQL and package bytes on
the filesystem, and serves a store-key-signed `catalog-v1` document plus the
package download URLs. It is the hosted P3 companion to the static store tooling
(`playos store serve`/`playos publish --store <dir>`), and the official VPS deployment
runbook is [`docs/vps-deploy.md`](vps-deploy.md) (Sprint 118, `store.playos.dev`).

## Prerequisites

- Go 1.22 (local build/tests) or Docker + Docker Compose (development stack).
- PostgreSQL 16 (the dev compose file provides one).
- A Keycloak realm issuing RS256 access tokens with the `publisher` (or `admin`)
  realm role — the PlayOS `playos` realm at `https://auth.playos.dev/realms/playos`,
  with the confidential service-account client `playos-publisher` and its secret
  in the operator's `.env` (`PUBLISHER_CLIENT_SECRET`, applied by
  `playos-cloud/identity/scripts/apply-secrets.sh`).
- Two Ed25519 key pairs (never commit private seeds):
  - **Store key**: signs `catalog.json` (`PLAYOS_MARKETPLACE_STORE_KEY` or
    `PLAYOS_MARKETPLACE_STORE_KEY_FILE`; 64-hex or base64 32-byte seed; file mode
    0600). The public half is served at `/api/v1/marketplace/store` and is what
    devices pin in their store record.
  - **Allowed package signers**: `PLAYOS_MARKETPLACE_ALLOWED_PUBKEYS`
    (comma-separated 64-hex/base64 Ed25519 public keys). Default is the S93 dev
    platform key `ac908bc7…`; alpha publishing uses that key, while production
    publisher-key onboarding is future ADR work. `playos pkg package --key <seed>`
    signs a package with a matching key; the server rejects unknown signers.

## Configuration

| Env | Default | Meaning |
|---|---|---|
| `DATABASE_URL` | required | PostgreSQL DSN (`postgres://playos_marketplace:…@postgres:5432/playos_marketplace?sslmode=disable`) |
| `PLAYOS_HTTP_ADDR` | `:8080` | Listen address |
| `PLAYOS_MARKETPLACE_DATA_DIR` | `/srv/marketplace` | Data root: `packages/` (published blobs/icons), `deltas/` (signed `.gpd` blobs), and `tmp/` (staging uploads, same filesystem) |
| `PLAYOS_MARKETPLACE_PUBLIC_BASE_URL` | `http://localhost:8080` | Public HTTPS/HTTP base used to build catalog `url`/`icon_url` (e.g. `https://store.playos.dev`) |
| `PLAYOS_MARKETPLACE_STORE_ID` | `official` | Catalog `store_id` |
| `PLAYOS_MARKETPLACE_STORE_NAME` | `PlayOS Store` | Store display name |
| `PLAYOS_MARKETPLACE_STORE_DESCRIPTION` | empty | Optional store description (≤ 300 chars; `/store` + portal footer, S149) |
| `PLAYOS_MARKETPLACE_STORE_HOMEPAGE` | empty | Optional https store homepage (validated; `/store` + portal link, S149) |
| `PLAYOS_MARKETPLACE_STORE_ACCENT` | empty | Optional store accent `#rrggbb` (validated; portal `--accent`, S149) |
| `PLAYOS_MARKETPLACE_STORE_LOGO_URL` | empty | Optional logo: same-origin path or https URL on the store's own public host (CSP allowlist, S149) |
| `PLAYOS_MARKETPLACE_STORE_KEY` / `_FILE` | required | Store Ed25519 signing seed (hex/base64/raw; file 0600) |
| `PLAYOS_MARKETPLACE_ALLOWED_PUBKEYS` | S93 dev key | Allowed `.gpk` signer public key(s), comma-separated |
| `PLAYOS_MARKETPLACE_ISSUER` | `https://auth.playos.dev/realms/playos` | Expected JWT `iss` |
| `PLAYOS_MARKETPLACE_JWKS_URL` | `http://keycloak:8080/realms/playos/protocol/openid-connect/certs` | Keycloak JWKS endpoint (public URL for non-compose runs) |
| `PLAYOS_MARKETPLACE_CLIENTS` | `playos-web,playos-publisher,playos-cli` | Allowed token `azp`/`aud` clients |
| `PLAYOS_MARKETPLACE_MAX_MEDIA_BYTES` | `5242880` | Max uploaded screenshot/media image body (64 KiB–10 MiB; Sprint 177) |
| `PLAYOS_MARKETPLACE_MAX_UPLOAD_BYTES` | `1073741824` | Max `.gpk` upload (1 GiB) |
| `PLAYOS_MARKETPLACE_MAX_API_VERSION` | `1` | Max package/manifest `api_version` |
| `PLAYOS_MARKETPLACE_ARCHITECTURES` | `x86_64` | Allowed package architectures |
| `PLAYOS_MARKETPLACE_PRELAUNCH` | `0` | `1` closes the public storefront until launch: portal pages, SSR/OG and public JSON/download endpoints require a signed-in non-earlybird PlayOSUniverse session (verified via `PLAYOS_MARKETPLACE_AUTH_SESSION_URL`); anonymous/earlybird visitors see a coming-soon page, `robots.txt` disallows all. Device store workers (`User-Agent: playos-store-worker/*`) and the site snapshot generator (`playos-site-data/*`) stay allowlisted for data endpoints |
| `PLAYOS_MARKETPLACE_AUTH_SESSION_URL` | — | Internal BFF session endpoint used by the pre-launch gate (e.g. `http://web:8080/auth/session`); required when `PLAYOS_MARKETPLACE_PRELAUNCH=1` |
| `PLAYOS_MARKETPLACE_DELTA_MAX_BASES` | `3` | Retained delta base versions per target package (oldest pruned) |

Migrations are embedded and run automatically at startup (`marketplaced -migrate`
runs them and exits). Storage layout:

```text
$PLAYOS_MARKETPLACE_DATA_DIR/
  tmp/                                   # staging uploads (cleaned on success/error)
  packages/<app_id>/<version>/<app_id>-<version>.gpk
  packages/<app_id>/<version>/icon.png   # when the manifest declares an icon
  deltas/<app_id>/<from_version>/<to_version>/<app_id>-<from>-to-<to>.gpd
```

## Run locally

```sh
cd playos-marketplace
# Optional: PLAYOS_MARKETPLACE_PORT=18080 if host :8080 is busy (also set
# PLAYOS_MARKETPLACE_PUBLIC_BASE_URL=http://localhost:18080 so catalog URLs match).
PLAYOS_MARKETPLACE_STORE_KEY=$(openssl rand -hex 32) \
  docker compose -f deploy/docker-compose.dev.yml up --build
curl -s http://localhost:8080/healthz
curl -s http://localhost:8080/api/v1/marketplace/store
curl -s http://localhost:8080/api/v1/marketplace/catalog.json
```

Host tests (no Docker, no exported SDK needed):

```sh
go test ./...
go vet ./...
go build ./...
```

For manual publishing locally without a real Keycloak, point the verifier at a
test JWKS service or run against the public realm (`PLAYOS_MARKETPLACE_JWKS_URL`/
`PLAYOS_MARKETPLACE_ISSUER` defaults in the dev compose use `auth.playos.dev`);
the HTTP handler tests in `internal/httpapi/server_test.go` cover the full
upload/publish/download/auth matrix against an in-process JWKS.

## Publisher workflow

1. Ask a realm admin to assign the `publisher` realm role (or use the
   `playos-publisher` service-account client's client-credentials token).
   Obtain an access token from Keycloak (`grant_type=client_credentials`,
   `client_id=playos-publisher`, `client_secret=$PUBLISHER_CLIENT_SECRET`).
2. Package and sign a project:

   ```sh
   export PLAYOS_SDK=/path/to/playos-tools/sdk
   "$PLAYOS_SDK/bin/playos" pkg package my-game my-game.gpk --key my-signing-key.sec --json
   "$PLAYOS_SDK/bin/playos" publish --store https://store.playos.dev \
     --token "$TOKEN" my-game.gpk --json
   ```

   `playos publish` uploads the multipart `.gpk`, verifies the response and (unless
   `--no-publish`) calls the publish endpoint; after full publish it automatically
   generates/uploads signed `.gpd` deltas against previous published versions
   (`--delta-from old.gpk`, `--no-delta`, `--key`/`PLAYOS_DEV_KEY` for delta signing)
   and reports `deltas`/`delta_skipped`. Pass `--no-publish` to leave a draft (deltas
   are skipped), and use `--json` for machine output. `PLAYOS_MARKETPLACE_TOKEN` may
   carry the token instead of `--token`; never print/commit it.
3. Verify the signed catalog with the tooling (`playos store verify` semantics) or
   the store public key from `/api/v1/marketplace/store`; clients verify the
   catalog signature before listing items and the `.gpk` signature/hashes before
   installing (Part XI trust model).

## API summary

See [`api/marketplace-v1.yaml`](../api/marketplace-v1.yaml) for the full contract.

- Public: `GET /healthz`, `GET /api/v1/marketplace/store`,
  `GET /api/v1/marketplace/catalog.json` (official prod catalog; `?channel=beta|dev`
  returns a signed catalog for that channel), `GET /api/v1/marketplace/apps/{app_id}`,
  `GET/HEAD /api/v1/marketplace/packages/{app_id}/{version}` (published only),
  `GET/HEAD /packages/{app_id}/{version}/<app_id>-<version>.gpk|icon.png`
  (Range/ETag supported via `http.ServeContent`).
- Public deltas (Sprint 132): `GET /api/v1/marketplace/deltas.json` (canonical
  store-key-signed `deltas-v1` index), `GET/HEAD /deltas/{app_id}/{from_version}/
  {to_version}/<app_id>-<from>-to-<to>.gpd` (Range/ETag). `catalog.json` remains
  `catalog-v1` unchanged.
- Publisher/admin (`Authorization: Bearer`): `POST /api/v1/marketplace/packages`
  (multipart `file`; verifies GPK1 signature/allowed key, per-file SHA-256,
  Merkle root, canonical manifest, api/arch; stores draft),
  `POST .../packages/{app_id}/{version}/publish|unpublish`,
  `POST .../packages/{app_id}/{version}/channels/{channel}/publish|unpublish`
  (`dev`/`beta`/`prod`; channel changes audited), `GET
  .../packages/{app_id}/{version}/channels`, `PUT
  .../packages/{app_id}/{version}/metadata` (`release_notes`, `categories`),
  `GET /api/v1/marketplace/admin/audit` (admin),
  `POST .../packages/{app_id}/{version}/deltas` (multipart `file` `.gpd`;
  verifies signature/schema/target package/base package; stores under `deltas/`),
  `GET /api/v1/marketplace/packages[?status=…]`,
  `GET /api/v1/marketplace/packages/{app_id}/{version}` (own drafts).
- Errors are JSON `{"ok":false,"error":{"code","message"}}` with stable codes
  (`unauthorized`, `forbidden_publisher`, `package_conflict`,
  `payload_too_large`, `not_found`, `invalid_signature`, `invalid_manifest`,
  `manifest_mismatch`, `hash_mismatch`, `bad_merkle`, `arch_mismatch`,
  `api_too_new`, `unsafe_path`, `unsupported_format`, `delta_target_mismatch`,
  `delta_base_missing`, `delta_conflict`, `delta_too_large`, …).

## Web portal (Sprint 133)

`marketplaced` also serves the static player storefront on the same origin:

- `GET /` — PlayOS Store catalog (search/filter, latest version per `app_id`), with a
  signed-out front page asking players to sign in through PlayOSUniverse
  (`auth.playos.dev`, optional — "Browse the catalog without signing in" stays available).
- `GET /app/<app_id>` — app details and the `.gpk` download link (unknown/invalid ids get a
  themed 404 page); `GET /assets/*` — embedded CSS/JS/fonts (PlayOS theme).

The portal reads the same signed `/api/v1/marketplace/catalog.json` and needs no extra
configuration. Player sign-in is optional: point the `..` BFF at the store origin with
`PLAYOS_WEB_ALLOWED_NEXT_ORIGINS` (absolute `?next=` return origins) and
`PLAYOS_WEB_CORS_ORIGINS` (exact origins allowed credentialed CORS on `/auth/session` and
`/auth/logout`); with both unset the portal still works signed-out. Static preview:
`web/README.md`. To disable/serve the portal elsewhere, serve the store API from
`marketplaced` behind your own static host and route `/api/v1/marketplace/*`,
`/packages/*`, `/deltas/*`, `/healthz` to it.

## Notes and limits

- v1 is **free content only**; no payments, accounts for downloaders, ratings or
  moderation UI. Upload → draft, publish → included in the signed catalog,
  unpublish → removed from the catalog (blob retained; GC later).
- Alpha packages are verified against the shared S93 dev platform key; do not
  expose that seed publicly. Production publisher keys / key ceremony are future
  ADR work.
- The store seed never appears in logs or responses; startup logs only the store
  id/name/public-key fingerprint. Rotate by generating a new store key, republishing
  the catalog, and updating the store record devices pin.
- Single-instance v1: publishes/unpublishes are serialized in-process; packages
  are immutable per `(app_id, version)` (same sha is idempotent, different sha is
  `package_conflict`). Run one `marketplaced` replica against the volume.
- Self-host drop-in: the same image/compose works for LAN/community stores; point
  `PLAYOS_MARKETPLACE_PUBLIC_BASE_URL`, the issuer/JWKS and the store id/name at
  your deployment. [`docs/vps-deploy.md`](vps-deploy.md) documents the official VPS
  volume/deploy/backups (Sprint 118).

## Keycloak publisher client

`playos-cloud/identity/realm/playos-realm.json` defines the confidential
service-account client `playos-publisher` (`serviceAccountsEnabled: true`,
default scopes `roles` + `service_account`). Its client secret is injected from
`PUBLISHER_CLIENT_SECRET` by `identity/scripts/apply-secrets.sh`, which also maps
the realm role `publisher` onto the service-account user. Publisher users can be
granted the `publisher` realm role directly; tokens for either path must carry
the role in `realm_access.roles` (or top-level `roles`) and an allowed client in
`azp`/`aud`.

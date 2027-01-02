# Publisher media (store-hosted screenshots, Sprint 177)

Publishers can upload screenshots to the PlayOS Store so app metadata `screenshots[]` can
use store-hosted, same-origin URLs. The storefront app page renders them with its existing
gallery/lightbox (no CSP or portal-script change: `img-src` already allows
`https://store.playos.dev`).

## API

| Method | Path | Auth | Notes |
|---|---|---|---|
| `PUT` | `/api/v1/marketplace/apps/{app_id}/media/{name}` | app owner (publisher) or admin | raw PNG/JPEG body; returns `{ok, app_id, name, url, content_type, size, width, height, sha256}` |
| `DELETE` | `/api/v1/marketplace/apps/{app_id}/media/{name}` | app owner or admin | returns `{ok, app_id, name, removed:true}` |
| `GET` | `/api/v1/marketplace/apps/{app_id}/media` | public | JSON list of stored media |
| `GET`/`HEAD` | `/media/{app_id}/{name}` | public (data path) | image bytes, `ETag` = sha256, `If-None-Match` → 304 |

Rules: `name` matches `^[a-z0-9][a-z0-9._-]{0,63}$` with a `.png`/`.jpg`/`.jpeg` extension
matching the sniffed image type (PNG or JPEG); dimensions 16–4096 px; body ≤
`PLAYOS_MARKETPLACE_MAX_MEDIA_BYTES` (default 5 MiB); at most 16 stored files per app
(new name past the cap → `409 media_limit`); overwriting a name replaces it (atomic,
new ETag). Errors: `400 invalid_media`, `401 unauthorized`, `403 forbidden_publisher`,
`404 not_found`, `409 media_limit`, `413 payload_too_large`. Uploads/deletes are audited as
`media_upload` / `media_delete`.

Files are stored at `<PLAYOS_MARKETPLACE_DATA_DIR>/media/<app_id>/<name>`; the
`store.playos.dev` Caddy block reverse-proxies `/media/*` to `marketplaced`.

## curl example

```sh
TOKEN=...   # playos-publisher client-credentials token or a publisher/admin user token
APP=com.playos.sample-jungle-cave
curl -sS -X PUT -H "Authorization: Bearer $TOKEN" -H 'Content-Type: image/png' \
  --data-binary @screenshots/title.png \
  "https://store.playos.dev/api/v1/marketplace/apps/$APP/media/01-title.png"

curl -sS -X PUT -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  --data '{"screenshots":["https://store.playos.dev/media/'"$APP"'/01-title.png"]}' \
  "https://store.playos.dev/api/v1/marketplace/apps/$APP/meta"
```

## Publisher console

The `auth.playos.dev/publisher` Profile tab has an upload control: choose PNG/JPEG files,
they are uploaded through the BFF proxy
(`PUT /publisher/api/marketplace/apps/{app}/media/{name}`) as `shot-<n>.<ext>` and the
returned URLs are appended to the screenshots list; save the profile to persist them.

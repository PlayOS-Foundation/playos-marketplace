# PlayOS Store web portal (Sprint 133)

Static, dependency-free player storefront for `https://store.playos.dev`, embedded into
`marketplaced` (`embed.go` → `FS()`). It reads the signed catalog from the same origin
(`/api/v1/marketplace/catalog.json`) and signs players in with their PlayOSUniverse
account at `auth.playos.dev`.

## Layout

- `index.html` — signed-out front page (Sign in / Create account through playos.dev) +
  catalog grid with search/filter and PlayOSUniverse sign-in header
- `app.html` — app detail and `.gpk` download (`app.html?id=<app_id>`, also served at
  `/app/<app_id>` by `marketplaced`)
- `notfound.html` — themed 404 page (served for unknown/invalid `/app/<app_id>`)
- `assets/portal.css` — PlayOS/OpenXMB theme copied from `playos-foundation/site/assets/style.css`
  (palette tokens, glass cards, nav, footer, focus ring)
- `assets/fonts/` — Space Grotesk + IBM Plex Sans/Mono (OFL, copied from the Foundation site
  with licenses)
- `assets/config.js` — `PLAYOS_AUTH_ORIGIN`, `PLAYOS_CATALOG_URL`
- `assets/portal.js` — catalog loading (latest version per `app_id` using the device's
  `ps_version_cmp` ordering), rendering, detail view, session header

## Local preview

```sh
cd playos-marketplace/web
curl -fsS https://store.playos.dev/api/v1/marketplace/catalog.json -o catalog.json
python3 -m http.server 8000
# open http://localhost:8000/?catalog=catalog.json
```

`?catalog=` overrides the catalog URL for standalone preview (do not commit `catalog.json`).
Opening `/` signed-out shows the Store front page (Sign in / Create account via the
PlayOS-themed Keycloak login/register flow with `?next=`, or "Browse the catalog without
signing in").
Icons and package links point at `https://store.playos.dev` and are allowed by the CSP.
Sign-in needs the BFF (`auth.playos.dev`) with CORS for the preview origin and
`PLAYOS_WEB_ALLOWED_NEXT_ORIGINS`/`PLAYOS_WEB_CORS_ORIGINS`; otherwise the front page's
Sign in buttons still lead to the playos.dev sign-in page.

## Tests

`go test ./internal/httpapi/` (root module) covers `/`, `/app/<id>`, `/assets/*`,
traversal rejection, 404 pages and unchanged API endpoints. JS syntax: `node --check assets/portal.js`.

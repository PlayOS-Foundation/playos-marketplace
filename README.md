# playos-marketplace

Open marketplace platform for publishing, discovering, installing, and updating PlayOS
applications, games, themes, and developer content.

## Implemented surface

- **API-first marketplace service (Sprint 117):** `marketplaced` (`cmd/marketplaced`) in Go
  1.22 with PostgreSQL metadata (`internal/market`, embedded migrations), filesystem package
  storage (`internal/storage`), GPK1 verification (`internal/gpk`), canonical catalog +
  Ed25519 store-key signing (`internal/catalog`, `internal/canonical`), Keycloak RS256
  OIDC access-token auth with `publisher`/`admin` roles (`internal/auth`), and the HTTP API
  (`internal/httpapi`, contract `api/marketplace-v1.yaml`).
- **Publisher path:** `playos publish --store <http(s)-url> --token <t> [--no-publish]
  [--json] <file.gpk>` in `playos-tools` (SDK CLI, Sprint 117) uploads to
  `/api/v1/marketplace/packages` and publishes; the service verifies the `.gpk` signature
  against `PLAYOS_MARKETPLACE_ALLOWED_PUBKEYS` and signs the catalog with
  `PLAYOS_MARKETPLACE_STORE_KEY`.
- **Local development:** `deploy/docker-compose.dev.yml` (Postgres + `marketplaced` +
  `./data` volume); `go test ./...`, `go vet ./...`, `go build ./...`.
- **Docs:** [`docs/selfhost.md`](docs/selfhost.md) (configuration, publisher workflow, API
  summary, signing keys, limits) and [`api/marketplace-v1.yaml`](api/marketplace-v1.yaml).
- **VPS deployment** (dedicated Hetzner volume + `https://store.playos.dev` + backups) is
  Sprint 118; the device Store client/UI is Sprint 24/Sprint 119.

## Repository layout

```text
cmd/marketplaced/          service entry point (config, migrations, catalog init, HTTP)
internal/{config,auth,keys,canonical,catalog,gpk,storage,market,httpapi,ed25519stream}
migrations/                embedded SQL (via internal/market/migrations)
api/marketplace-v1.yaml    OpenAPI contract
deploy/docker-compose.dev.yml
Dockerfile                 multi-stage golang:1.22-alpine build
docs/selfhost.md           self-hosting and publisher guide
```

Contract and background: `playos-spec/src/marketplace.md` (Part XI),
`store-tooling.md` (Part XIII), `package-format.md` (Part X), `store-client.md` (Part XII).

## License

Licensed under **AGPL-3.0-only** — see [`LICENSE`](LICENSE): at the repository root; `worker/` is MIT (`worker/LICENSE`); third-party components keep their own licenses — see THIRD_PARTY_NOTICES.md.

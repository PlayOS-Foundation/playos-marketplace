# Copilot instructions — playos-marketplace

Open PlayOS marketplace: publish, discover, install, update PlayOS content.
Contracts are in
[`playos-spec`](https://github.com/PlayOS-Foundation/playos-spec) (Part XI).
Also read `AGENTS.md`.

## Implemented surface

- `marketplaced` (Sprint 117): Go 1.22 API-first marketplace service — `cmd/marketplaced`,
  `internal/{config,auth,keys,canonical,catalog,gpk,storage,market,httpapi,ed25519stream}`,
  `migrations/` (embedded), `api/marketplace-v1.yaml`, `Dockerfile`,
  `deploy/docker-compose.dev.yml`, `docs/selfhost.md`.
- Tests: `go test ./...` with committed `.gpk`/catalog golden fixtures; CI
  `.github/workflows/marketplace-verify.yml`. Publisher CLI:
  `playos publish --store <http(s)-url> --token <t>` in `playos-tools`.
- VPS deployment (Sprint 118) and device store client/UI (Sprint 24/119) are separate.

## Rules for changes here

1. **SDK-first** — publishing works without owning a device.
2. **Multiple store sources** — official/community/OEM/private/LAN.
3. **Self-hostable** — a store can be run by anyone.
4. **Spec first** — `.gpk`, signing, entitlements, catalog defined in the spec.
5. **Trust** — verify signatures; respect permissions.

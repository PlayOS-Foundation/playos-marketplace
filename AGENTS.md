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

## Where things go

- Marketplace services, publishing flows, and client integration live here.
- The package format and entitlement contracts live in `playos-spec`.

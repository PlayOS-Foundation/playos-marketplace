# AGENTS.md — playos-marketplace

Guidance for AI agents and contributors working in this repository.

## What this repository is

The open **PlayOS Marketplace**: publishing, discovering, installing, and
updating PlayOS applications, games, themes, and developer content. Marketplace
behavior is specified in `playos-spec` (Part XI); this repository implements it.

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

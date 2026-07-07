# Copilot instructions — playos-marketplace

Open PlayOS marketplace: publish, discover, install, update PlayOS content.
Contracts are in
[`playos-spec`](https://github.com/PlayOS-Foundation/playos-spec) (Part XI).
Also read `AGENTS.md`.

## Rules for changes here

1. **SDK-first** — publishing works without owning a device.
2. **Multiple store sources** — official/community/OEM/private/LAN.
3. **Self-hostable** — a store can be run by anyone.
4. **Spec first** — `.gpk`, signing, entitlements, catalog defined in the spec.
5. **Trust** — verify signatures; respect permissions.

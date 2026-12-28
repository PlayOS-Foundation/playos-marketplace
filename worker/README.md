# playos-store-worker

On-device marketplace client worker (Sprint 24, `playos-spec/src/sprints/Sprint-24.md`).
One request per process, spawned by the trusted `playos_store_*` API in the shell.

```text
playos-store-worker [--data-dir DIR] [--allow-http] <command> [args]
  refresh-catalog <store_id>
  install <store_id> <app_id>
  update <app_id>
  uninstall <app_id>
```

- Reads `<data-dir>/config/stores.json` (JSON array); HTTPS is required unless
  `--allow-http` or `<data-dir>/config/allow-http-store` is present (LAN/dev stores).
- Verifies signed catalogs and `.gpk` packages with `libplayos-verify`
  (`playos-runtime`), caches verified catalogs at `<data-dir>/stores/<store>/catalog.json`,
  extracts to `<data-dir>/games/<app>.new`, swaps `.old`, writes HMAC entitlement records
  at `<data-dir>/entitlements/<app>.json` (key `<data-dir>/system/store-entitlement.key`,
  0600), and logs to `<data-dir>/log/store-worker.log`.
- Emits line-delimited JSON events on the inherited fd in `PLAYOS_STORE_EVENT_FD`:
  `catalog_ready`, `download_progress`, `install_progress`, `complete`, `error`
  (terminal `complete`/`error` always; exit 0 on success).
- Delta updates (Sprint 132): `update` first fetches the store-signed sibling
  `deltas.json` (replace trailing `/catalog.json` with `/deltas.json`; missing/404/
  invalid is non-fatal). It matches the installed version manifest and entitlement
  `package_sha256` to a delta entry for the selected catalog item, downloads/applies
  the `.gpd` into `<data>/games/<app>.new` with `libplayos-verify` (base validation,
  target hashes/Merkle/manifest), atomically swaps and records the target package sha.
  Any delta/index/download/base/apply/space failure transparently falls back to the
  full `.gpk` update path; logs distinguish `update delta ...` from `update full ...`.
- Test-only seams: `PLAYOS_STORE_FAULT_TEST=swap` simulates a swap failure to exercise
  rollback; `PLAYOS_STORE_FAULT_TEST=delta` forces a delta-stage failure to exercise
  full-package fallback (host tests use delta-store fixtures with a 200 KiB package
  and a small `.gpd`).

## Build/test

```sh
# build playos-runtime first (libplayos-verify.a)
cmake -S ../playos-runtime -B ../playos-runtime/build -DBUILD_TESTS=OFF
cmake --build ../playos-runtime/build --target playos-verify
cmake -S . -B build
cmake --build build
ctest --test-dir build --output-on-failure
```

Fixtures under `tests/fixtures/` were generated with the S93 CLI
(`playos pkg package --key playos-refdistro/keys/dev/manifest-key.sec` and
`playos store ...`) using a throwaway test store key; the test HTTP server serves them
on `127.0.0.1:18724`.

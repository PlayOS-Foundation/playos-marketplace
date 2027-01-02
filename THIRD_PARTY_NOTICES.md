# Third-party notices — playos-marketplace

PlayOS-authored server code is AGPL-3.0-only (root `LICENSE`); the on-device
C store worker in `worker/` is MIT (`worker/LICENSE`); see `NOTICE`.
Third-party components/dependencies keep their own licenses:

- **github.com/lib/pq v1.12.3** (Go module used by `marketplaced`) — MIT;
  `THIRD_PARTY_LICENSES/libpq-LICENSE`.
- **Go standard library** — BSD-3-Clause (Go authors); linked into the static
  service binary.
- **Runtime container base** — `alpine:3.20` with `ca-certificates` for the
  built service image (build-stage `golang:1.22-alpine` is not distributed):
  Alpine base packages include BusyBox (GPL-2.0), musl libc (MIT) and
  ca-certificates (MPL-2.0); when distributing images provide the corresponding
  Alpine source/license references alongside this notice.
- **Fonts** (`web/assets/fonts/`) — IBM Plex Sans/Mono (OFL) and Space Grotesk
  (OFL); license files are alongside the fonts (`LICENSE-IBMPlex.txt`,
  `LICENSE-SpaceGrotesk.txt`).
- **Web/test tooling** — npm packages under `web-test/` (`node_modules` not
  committed) are development/test-only and not distributed in production
  images; Playwright/Lighthouse screenshots are test fixtures.
- No third-party code is vendored in `worker/`; the C worker source is PlayOS
  MIT (SPDX MIT headers). Store publisher packages are governed by the
  publisher's own license (see the publisher metadata `license` field).

The PlayOS name, logo and brand marks are not licensed by AGPL/MIT or any
third-party license here; see `playos-foundation/TRADEMARKS.md`.

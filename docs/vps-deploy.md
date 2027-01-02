# Deploying `marketplaced` on the PlayOS VPS (Sprint 118)

Runbook for the hosted PlayOS Store at `https://store.playos.dev` on the existing
Hetzner Cloud VPS (`playos-auth-01`, `2.31.11.15`, CAX11 aarch64, Nuremberg
`nbg1-dc3`) running the hardened `playos-identity` Compose stack from
`/opt/playos-cloud/identity` (Sprint 120 pins: Keycloak 26.8.4, Caddy 2.11.9-alpine,
Postgres 16.16-alpine3.24). Never print or commit `.env` values, publisher secrets,
tokens or the store signing seed.

## 1. Prerequisites

- Hetzner Cloud **100 GB volume** created in **Nuremberg (`nbg1`)** and attached to
  `ubuntu-4gb-nbg1-2` (unformatted, no automount).
- GoDaddy DNS: `store.playos.dev A 2.31.11.15` (TTL 300), propagated publicly.
- The S120-hardened cloud checkout on the VPS and its local repo (`playos-cloud`,
  `playos-marketplace`, `playos-tools` on the workstation).
- Keycloak `playos-publisher` client + realm role `publisher` already applied by
  Sprint 120; its `PUBLISHER_CLIENT_SECRET` lives in `identity/.env` (never print).
- Alpha package signer allowlist is the S93 dev platform key
  (`ac908bc7d69f3a582c2f62c54b231a9ff2b9814983af3355cffc11473e0cc05d`); dev signing
  seed is `playos-refdistro/keys/dev/manifest-key.sec` on the workstation.

## 2. Volume: format, mount, ownership, guard

On the VPS (`ssh root@2.31.11.15`):

```sh
lsblk -o NAME,SIZE,FSTYPE,MOUNTPOINT,LABEL
ls -l /dev/disk/by-id/scsi-0HC_Volume_*
VOL=/dev/disk/by-id/scsi-0HC_Volume_<ID>       # the new 100G device, never sda*
mkfs.ext4 -F -L playos-marketplace "$VOL"      # SKIP if the Console already formatted ext4
mkdir -p /srv/marketplace
UUID=$(blkid -s UUID -o value "$VOL")
echo "UUID=$UUID /srv/marketplace ext4 defaults,noatime,nofail 0 2" >> /etc/fstab
mount /srv/marketplace
mkdir -p /srv/marketplace/{packages,deltas,tmp,backups}
chown -R 65532:65532 /srv/marketplace
chmod 755 /srv/marketplace
findmnt -o FSTYPE,LABEL,SOURCE,TARGET /srv/marketplace
df -h /srv/marketplace
```

`marketplaced` runs as uid/gid `65532` (Sprint 120 non-root image), so `/srv/marketplace`
must be owned by `65532:65532`. Because `/etc/fstab` uses `nofail`, a missing volume
would leave `/srv/marketplace` on the root filesystem: the deploy preflight and
`playos-cloud/identity/scripts/security-audit.sh` fail unless `findmnt` shows a separate
ext4 mount (source not `/dev/sda1`). Check remount (`umount /srv/marketplace && mount -a`)
**before** starting `marketplaced`.

Sizing/cost: 100 GB ≈ ~100 packages at the 1 GiB max or several hundred 50–300 MB games.
Keep ≥20% free; resize online in the Hetzner console and run `resize2fs "$VOL"`.

**Hetzner Cloud Volumes do not support snapshots or backups** (and server snapshots do
not include attached Volumes). Durability relies on Hetzner's 3-way block replication,
the Postgres catalog/metadata + `.env` + store-key restic backups, and package blobs
being re-uploadable by publishers. For stronger protection against volume loss or
corruption, configure the offsite restic repository (S120) and copy/sync
`/srv/marketplace/packages` there (restic/Storage Box/S3), or keep a publisher-side
copy of every `.gpk`; do not claim volume snapshots as a backup.

## 3. Store signing key (workstation → VPS, seed never printed)

On the workstation:

```sh
export PLAYOS_SDK=/path/to/playos-tools/sdk
"$PLAYOS_SDK/bin/playos" store keygen /tmp/playos-store-key --json > /tmp/store-keygen.json
```

Record `public_key_b64` and `public_key_fingerprint` from `/tmp/store-keygen.json`
(needed for S24-T9 and the store record). Install only the seed file on the VPS via
stdin (do not `cat` it):

```sh
ssh -o BatchMode=yes root@2.31.11.15 'umask 077; mkdir -p /opt/playos-cloud/identity/marketplace; chmod 700 /opt/playos-cloud/identity/marketplace; cat > /opt/playos-cloud/identity/marketplace/store-key.sec' < /tmp/playos-store-key/store.key.sec
ssh -o BatchMode=yes root@2.31.11.15 'chown 65532:65532 /opt/playos-cloud/identity/marketplace/store-key.sec; chmod 600 /opt/playos-cloud/identity/marketplace/store-key.sec'
rm -rf /tmp/playos-store-key
```

Keep an offline copy of `store-key.sec` (password manager/encrypted offline media).
Never commit it or place it in `.env`; the Compose service mounts
`./marketplace/store-key.sec` read-only at `/run/secrets/store-key.sec`. Rotation =
generate a new key, replace the file, restart `marketplaced`, republish the catalog and
update the S24 default store record.

## 4. Clone, env, DB, Compose and Caddy

On the VPS:

```sh
cd /opt/playos-cloud && git pull --ff-only
[ -d /opt/playos-marketplace/.git ] || git clone https://github.com/PlayOS-Foundation/playos-marketplace.git /opt/playos-marketplace
cd /opt/playos-cloud/identity
# Append PLAYOS_MARKETPLACE_DB_PASSWORD if absent (never print it):
grep -q '^PLAYOS_MARKETPLACE_DB_PASSWORD=' .env || \
  printf 'PLAYOS_MARKETPLACE_DB_PASSWORD=%s\n' "$(openssl rand -hex 24)" >> .env
chmod 600 .env
./scripts/init-cloud-db.sh marketplace
docker compose --env-file versions.lock --env-file .env config -q
docker compose --env-file versions.lock --env-file .env build marketplaced
docker compose --env-file versions.lock --env-file .env up -d marketplaced caddy
docker compose --env-file versions.lock --env-file .env ps
```

The stack: `marketplaced` is built from `../../playos-marketplace`, joins
`playos-identity`, mounts `/srv/marketplace` and the store key, runs as `65532:65532`
with `no-new-privileges`, `cap_drop: ALL`, read-only rootfs + `/tmp` tmpfs, 512m/0.5CPU/
256-pid limits, log rotation and healthcheck `/healthz`. Migrations run automatically at
startup. Caddy adds the `{$MARKETPLACE_DOMAIN:store.playos.dev}` site block importing
`(playos_security_headers)` and routing `/api/v1/marketplace/*`, `/packages/*`,
`/deltas/*`, `/healthz` to `marketplaced:8080`; all other paths 404. Migration 0002
creates `package_deltas` automatically; keep `/srv/marketplace/deltas` owned by
65532:65532 and configured with the same backup/retention policy as packages
(`PLAYOS_MARKETPLACE_DELTA_MAX_BASES`, default 3; unpublishing removes deltas from
the signed index). `auth.playos.dev` is unchanged.

Required env (set on VPS in `.env`, placeholders in `.env.example`):
`PLAYOS_MARKETPLACE_DB_PASSWORD`; optional overrides `MARKETPLACE_DOMAIN`,
`PLAYOS_MARKETPLACE_DB_PASSWORD`, `PLAYOS_MARKETPLACE_PUBLIC_BASE_URL` (default
`https://store.playos.dev`), `PLAYOS_MARKETPLACE_STORE_ID` (`official`),
`PLAYOS_MARKETPLACE_STORE_NAME` (`PlayOS Store`), `PLAYOS_MARKETPLACE_STORE_KEY_PATH`
(`./marketplace/store-key.sec`), `PLAYOS_MARKETPLACE_STORE_KEY_FILE`
(`/run/secrets/store-key.sec`), `PLAYOS_MARKETPLACE_ALLOWED_PUBKEYS`,
`PLAYOS_MARKETPLACE_ISSUER`, `PLAYOS_MARKETPLACE_JWKS_URL`,
`PLAYOS_MARKETPLACE_CLIENTS` (default `playos-web,playos-publisher,playos-cli`),
`PLAYOS_MARKETPLACE_MAX_UPLOAD_BYTES` (1 GiB),
`PLAYOS_MARKETPLACE_ARCHITECTURES` (`x86_64`; PlayOS targets x86_64 even though the
VPS is arm64), `PLAYOS_MARKETPLACE_DELTA_MAX_BASES` (default `3`), and the optional
Sprint 149 store presentation fields `PLAYOS_MARKETPLACE_STORE_DESCRIPTION`,
`PLAYOS_MARKETPLACE_STORE_HOMEPAGE`, `PLAYOS_MARKETPLACE_STORE_ACCENT` (`#rrggbb`) and
`PLAYOS_MARKETPLACE_STORE_LOGO_URL` (same-origin path or `https://store.playos.dev/…`;
all validated at startup, omitted from `/store` when unset). The store site block also
routes `/sw.js` (portal service worker, S149) and `/robots.txt`/`/sitemap.xml` (S146). Keycloak is already applied — do not run `apply-realm.sh` or recreate
`playos-publisher`; verify `./scripts/apply-secrets.sh` idempotently if needed and keep
`./scripts/check-drift.sh` clean.

## 5. DNS/TLS and public smoke

From an external workstation (not the VPS):

```sh
getent hosts store.playos.dev            # must be 2.31.11.15
curl -fsS https://store.playos.dev/healthz
curl -fsS https://store.playos.dev/api/v1/marketplace/store
curl -fsS https://store.playos.dev/api/v1/marketplace/catalog.json | jq .
# from playos-cloud checkout:
PLAYOS_SDK=/path/to/playos-tools/sdk ./identity/scripts/marketplace-smoke.sh https://store.playos.dev
./identity/scripts/public-smoke.sh https://auth.playos.dev
```

`marketplace-smoke.sh` checks `/healthz`, store metadata, signed catalog, security
headers (`Server` suppressed), `/admin/`+`/realms/master` 404 fallback and TLS. Verify
the auth stack (`public-smoke.sh`) remains green. On the VPS run
`./scripts/security-audit.sh` (it checks the store routes/headers/TLS, the
`/srv/marketplace` mount/owner/usage and store-key ownership/snapshot). Keep the S120
operator warnings (TOTP enrollment, SMTP, offsite restic) unchanged.

## 6. Publish/download smoke

External workstation (token never printed/committed):

```sh
# fetch the existing publisher secret from the VPS into a shell variable only
PUBLISHER_CLIENT_SECRET=$(ssh -o BatchMode=yes root@2.31.11.15 \
  "grep '^PUBLISHER_CLIENT_SECRET=' /opt/playos-cloud/identity/.env | cut -d= -f2-")
TOKEN=$(curl -sS -d grant_type=client_credentials -d client_id=playos-publisher \
  --data-urlencode client_secret="$PUBLISHER_CLIENT_SECRET" \
  https://auth.playos.dev/realms/playos/protocol/openid-connect/token | jq -r .access_token)

export PLAYOS_SDK=/path/to/playos-tools/sdk
"$PLAYOS_SDK/bin/playos" pkg package <project-dir> /tmp/smoke.gpk \
  --key playos-refdistro/keys/dev/manifest-key.sec --json
PLAYOS_MARKETPLACE_TOKEN="$TOKEN" \
  "$PLAYOS_SDK/bin/playos" publish --store https://store.playos.dev /tmp/smoke.gpk --json
curl -fsS https://store.playos.dev/api/v1/marketplace/catalog.json > /tmp/catalog.json
URL=$(jq -r --arg id <app-id> --arg ver <version> '.items[] | select(.app_id==$id and .version==$ver) | .url' /tmp/catalog.json)
curl -fsS "$URL" -o /tmp/downloaded.gpk
sha256sum /tmp/smoke.gpk /tmp/downloaded.gpk
"$PLAYOS_SDK/bin/playos" pkg verify /tmp/downloaded.gpk
```

Verify the catalog signature with the store public key:
`mkdir -p /tmp/storecheck && cp /tmp/catalog.json /tmp/storecheck/catalog.json && "$PLAYOS_SDK/bin/playos" store verify /tmp/storecheck --key <public_key_b64>`
(missing local packages are reported/skipped; the signature/schema are verified), or
use the S117 Go/Python test helper. Record `public_key_b64`, `public_key_fingerprint`,
`generated_at`, item `sha256`/`size`, and the `playos pkg verify` pass.

Negative matrix: publish with no token → 401; publish with a player token → 403;
upload a corrupted/tampered `.gpk` with a publisher token → 422; oversized upload → 413
(either temporarily lower `PLAYOS_MARKETPLACE_MAX_UPLOAD_BYTES` to e.g. `1024`, restart
`marketplaced`, test, restore the value and restart; or rely on the S117 handler test and
record the method). Unpublish the smoke package and confirm the catalog item disappears
and its download URL 404s. Delete the disposable test player if one was created.

## 7. Backups and restore

- Postgres: `./scripts/backup-postgres.sh` discovers and dumps `playos_marketplace`
  along with all `playos_%` DBs, and records an encrypted restic snapshot of the dumps
  + `identity/.env` + `identity/marketplace/store-key.sec` (local encrypted repo under
  `/var/backups/playos-identity/restic-repo`; offsite destination is a separate
  operator setting). Verify the snapshot contains `playos_marketplace-*.sql`, `env`
  and `store-key.sec`; run `./scripts/restore-drill.sh` and confirm it reports
  `playos_marketplace` tables and restores cleanly.
- Volume: Hetzner Volumes have no snapshots/backups; protect package blobs by syncing
  `/srv/marketplace/packages` to the offsite restic repository/Storage Box/S3 (or rely on
  re-upload for alpha) and verify a package can be restored or re-downloaded/re-published.
  Keep the volume mount/ownership/usage guard and never claim Hetzner volume snapshots.
- Store key: keep the offline seed copy; verify the restic snapshot includes it.
- Rollback: check out the previous `playos-cloud`/`playos-marketplace` commits,
  `docker compose build marketplaced && docker compose up -d marketplaced caddy`;
  the volume and DB are untouched; catalog regenerates from DB on startup/publish;
  verify `marketplace-smoke.sh` + `public-smoke.sh`.

## 8. Operations notes

- `playos-store` package accounting: `du -sh /srv/marketplace/packages /srv/marketplace/deltas`; keep <80% full. Retained deltas are capped per target by `PLAYOS_MARKETPLACE_DELTA_MAX_BASES` and pruned on upload/unpublish; publish smoke should also check `GET /api/v1/marketplace/deltas.json` (or `deltas.json` absence before any deltas).
- Unpublish/retention/GC: unpublishing removes the item from the public catalog and
  download route but leaves the blob/DB row for republish; delete unreferenced blobs
  only through an explicit operator retention procedure after a backup.
- Volume snapshots/offsite restic and TOTP/SMTP operator settings are documented in
  `playos-cloud/docs/security-hardening.md`; keep `security-audit.sh` at 0 failures.

## 9. Store web portal (Sprint 133)

`marketplaced` embeds the static player storefront (`web/` via `go:embed`) and serves it on
the same origin as the API. Caddy's `store.playos.dev` block routes `/`, `/app/*` and
`/assets/*` to `marketplaced:8080`; the existing `/api/v1/marketplace/*`, `/packages/*`,
`/deltas/*`, `/healthz` handles, shared security headers and the 404 fallback stay.

1. Update the `playos-marketplace` checkout on the VPS (the compose build context) and
   rebuild/recreate only the store service + Caddy:
   ```sh
   cd /opt/playos/playos-cloud/identity   # VPS checkout path
   docker compose build marketplaced
   docker compose up -d marketplaced caddy
   ```
2. Update the `playos-cloud` checkout + `identity/.env` on the VPS for portal sign-in
   (Sprint 133):
   ```sh
   # identity/.env additions (never print the whole file)
   PLAYOS_WEB_ALLOWED_NEXT_ORIGINS=https://store.playos.dev
   PLAYOS_WEB_CORS_ORIGINS=https://store.playos.dev,https://playos.dev
   ```
   then rebuild/recreate the BFF and Caddy:
   ```sh
   docker compose build web
   docker compose up -d web caddy
   ```
3. Verify:
   ```sh
   ./scripts/marketplace-smoke.sh https://store.playos.dev
   ./scripts/security-audit.sh --static && ./scripts/security-audit.sh
   curl -fsS https://store.playos.dev/ | grep -q 'PlayOS Store'
   curl -s -o /dev/null -w '%{http_code}\n' https://store.playos.dev/app/com.example.nonexistent   # 404
   curl -sS -D - -o /dev/null -H 'Origin: https://store.playos.dev' https://auth.playos.dev/auth/session | grep -i '^access-control-allow-origin: https://store.playos.dev'
   ```
   In a browser: signed-out `https://store.playos.dev/` shows the Store front page with
   Sign in / Create account (through `https://playos.dev/signin.html?next=...`), while a
   signed-in session at `auth.playos.dev` lands directly in the catalog with the username
   and Log out in the nav.
4. Rollback: check out the previous `playos-marketplace`/`playos-cloud` commits, rebuild
   `marketplaced` + `web`, `docker compose up -d marketplaced web caddy`; the volume and DB
   are untouched (`PLAYOS_WEB_ALLOWED_NEXT_ORIGINS`/`PLAYOS_WEB_CORS_ORIGINS` empty restore
   the previous same-origin-only behavior).

# Raspberry Pi rehearsal: backup and rollback

Status: **not approved for cutover**. This runbook describes a future isolated
rehearsal only. It has not been executed on Raspberry Pi hardware. It does not
authorize stopping the existing bot, changing production data, or deploying
Neko-Tori.

## What is verified in the repositories

- Neko-Tori's `compose.yaml` runs only `nekodb` and `neko-tori`, publishes no
  host ports, sets both restart policies to `no`, and persists NekoDB data in a
  named volume.
- The database network is internal. Neko-Tori additionally joins an outbound
  network for the Discord Gateway.
- NekoDB ships `/nekodb-admin` in its container. Its offline `backup-set`
  command requires the NekoDB daemon to be stopped, retains at least two
  verified generations, and reads the 32-byte master key from the configured
  secret file. A standalone artifact includes the encrypted WAL and durable
  idempotency receipts; restore targets a new, non-existing path.
- CI has built both container images for AMD64 and ARM64. This is a cross-build,
  not Raspberry Pi hardware validation. CI also resolves the rehearsal Compose
  overlay and checks its image tags, restart settings, network, host-port
  exposure, and project-scoped volume names.

## Safety boundary

The first Pi exercise must be a side-by-side rehearsal, with all of these kept
separate from the existing bot:

- A newly created test Discord application and token; never reuse the existing
  bot token. Restrict the test bot to a private test guild.
- A fresh NekoDB master key, test-only CA and individual test certificates.
- A uniquely named Compose project and NekoDB volume.
- The tracked `compose.pi-rehearsal.example.yaml` overlay, which gives the
  rehearsal distinct image tags so its builds cannot move the existing
  `nekodb:local` or `neko-tori:local` tags.
- A backup directory on a different storage device for disaster recovery.
  A second directory on the same SD card is only a local copy, not protection
  from card failure.

The old bot's service names, image digest, configuration, data location, and
backup procedure have not been verified here. Do not stop or replace it until
those are inventoried and its own rollback artifacts are verified. No
cross-format migration from old bot data is defined.

## Preflight checklist

Do not start the rehearsal until every item is checked on the Pi:

1. Confirm the Pi is Linux ARM64 and has enough free disk for two images, the
   isolated test volume, and a separate backup copy. Record the output.
2. Inventory running containers, Compose projects, restart policies, image IDs,
   mounts, named volumes, and available storage. Do not change any of them.
3. Confirm the existing bot and its data are untouched and identify its actual
   recovery procedure. If that cannot be established, stop here.
4. Place NekoDB and Neko-Tori checkouts in sibling directories, with the tested
   commit SHAs recorded. Do not build from an uncommitted tree.
5. Create the test-only credentials and certificates described in
   `docs/docker-local.md`. Keep private keys, the master key, and token files
   outside Git and Docker build contexts. Check the server DNS SAN and client
   URI SANs before starting.
6. Use the tracked `compose.pi-rehearsal.example.yaml` overlay. It changes only
   the two image tags; it adds no ports, volumes, or services. The base Compose
   file still sets both restart policies to `no`.
7. Use a new project name, for example `nekotori-pi-rehearsal`. Explicit
   `-p` takes precedence over the Compose file's `name: neko-local`, so its
   volume and networks receive separate project-scoped names.
8. Confirm the test bot is not already connected elsewhere and slash-command
   registration remains disabled.

Any missing token, certificate, free space, or verified legacy recovery
procedure is a blocker. Do not substitute production credentials or infer
existing Pi names.

## Rehearsal backup and restore drill

The rehearsal starts with a new, empty NekoDB volume, so it must contain only
synthetic test data. After checking the project name, run Compose commands only
with the explicit project and both files:

```sh
PROJECT=nekotori-pi-rehearsal
COMPOSE="docker compose -p $PROJECT -f compose.yaml -f compose.pi-rehearsal.example.yaml"

$COMPOSE config --quiet
$COMPOSE build
$COMPOSE up -d
$COMPOSE ps
```

Check that both services become healthy, confirm the running image tags and
volume name belong to this project, and exercise only the test guild. Check
NekoDB readiness and a harmless database-backed test operation. Then restart
only the rehearsal services and verify the synthetic state survives.

Before making a backup, stop the bot first and the database second. This makes
it impossible for the test bot to issue writes while the offline admin tool
opens the store:

```sh
$COMPOSE stop neko-tori
$COMPOSE stop nekodb
```

Set `BACKUP_DIR` to an already existing, access-restricted directory on the
separate backup device. Ensure the container's non-root UID (65532) can write
there. The Compose service supplies the key through its mounted secret; never
put the key value on a command line.

```sh
$COMPOSE run --rm --no-deps \
  --volume "$BACKUP_DIR:/backups:rw" \
  --entrypoint /nekodb-admin nekodb \
  backup-set --source /var/lib/nekodb/nekodb.wal \
  --directory /backups --retain 2
```

Record the reported backup ID and sequence, then set `BACKUP_FILE` to the
exact artifact filename. Prepare a second, empty, access-restricted host
directory `RESTORE_DIR`; it must not be the active data or backup directory.
Verify and restore through the same offline admin image, which receives the
test key as a mounted secret:

```sh
$COMPOSE run --rm --no-deps --volume "$BACKUP_DIR:/backups:ro" \
  --entrypoint /nekodb-admin nekodb \
  verify --backup "/backups/$BACKUP_FILE"

$COMPOSE run --rm --no-deps \
  --volume "$BACKUP_DIR:/backups:ro" \
  --volume "$RESTORE_DIR:/restore:rw" \
  --entrypoint /nekodb-admin nekodb \
  restore --backup "/backups/$BACKUP_FILE" --target /restore/nekodb.wal

$COMPOSE run --rm --no-deps \
  --volume "$RESTORE_DIR:/restore:ro" \
  --entrypoint /nekodb-admin nekodb \
  stats --store /restore/nekodb.wal
```

Never use the active `/var/lib/nekodb/nekodb.wal` path as a restore target.
The master key must be the same test-only key. Repeat the restore check after
another container recreation. If verification or restore fails, stop; preserve
the source volume and every backup artifact for investigation. The restored
store must be opened successfully and its expected synthetic account state
checked through the authorized test command path before calling the drill
successful.

NekoDB documents process-interruption and corrupt-input tests. That evidence
does not establish recovery from power loss, SD-card failure, or filesystem
corruption. Those remain unverified.

## Rehearsal rollback

For this side-by-side test, rollback means stopping **only** the named rehearsal
project. Keep its volume, images, logs, and backup artifacts until the failure
has been understood:

```sh
docker compose -p nekotori-pi-rehearsal \
  -f compose.yaml -f compose.pi-rehearsal.example.yaml stop neko-tori
docker compose -p nekotori-pi-rehearsal \
  -f compose.yaml -f compose.pi-rehearsal.example.yaml stop nekodb
```

Do not use `down -v`, `docker volume prune`, broad container cleanup, or
commands against an unverified project name. This rehearsal does not require
touching the existing bot, so its rollback is simply to leave that bot running
and stop the candidate.

## Later cutover is a separate decision

A replacement would require a new, reviewed maintenance plan: verified backups
of the existing bot and its actual data; a recorded image/configuration and
restart procedure; a final NekoDB backup-set on a separate device; tested
restore from that artifact; explicit downtime approval; and a tested path back
to the exact previous service and data. Existing and NekoDB data formats must
not be treated as interchangeable. Do not delete the old bot's containers,
images, volumes, or files as part of a cutover.

## Decision

- **Isolated Pi rehearsal:** conditionally suitable after the preflight,
  test-only Discord identity, secrets, storage, and unique project/image setup
  are verified. No rehearsal has been run yet.
- **Replace the existing bot:** **not ready**. The current Pi inventory and the
  existing bot's data/rollback procedure have not been verified, and no live
  ARM64 runtime test has been performed.

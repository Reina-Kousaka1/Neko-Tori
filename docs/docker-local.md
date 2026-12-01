# Isolated local Docker rehearsal

This is a development-only stack. It starts only NekoDB and Neko-Tori. Both
services use `restart: "no"`; no host ports are published. The `database`
network is internal, while only Neko-Tori joins the outbound network needed
for the Discord Gateway. NekoDB data and encrypted compact backup generations
persist in separate `nekodb_data` and `nekodb_backups` named volumes across
container recreation. Both volumes remain on the same Docker host and storage
failure domain; copy verified backups to a separate device for disaster
recovery.

NekoDB creates a verified compact backup every 24 hours by default and keeps
two generations. NekoDB creates an initial backup after opening the store;
later generations follow the configured interval. A failed run is retried at
most twice with bounded delays. After a verified backup, NekoDB compacts the
active WAL when it has reached the configured threshold. This protects against
unbounded active-WAL growth during normal operation, but it is not an off-host
backup or a promise that writes cannot reach the store's hard size limit
between maintenance runs.
See the NekoDB `docs/scheduled-backups.md` and `docs/backup-generations.md`.

## Optional separate backup filesystem

The default `nekodb_backups` named volume is retained for local development.
It shares the Docker host's storage failure domain with the database volume.
For a host where a separate backup filesystem is already mounted, the optional
`compose.backups-offhost.example.yaml` overlay writes new scheduled generations
to that mounted directory instead. Set `NEKODB_BACKUP_HOST_DIRECTORY` in the
untracked `.env` to its existing absolute host path, then use both Compose files
for configuration, build, and startup:

```sh
docker compose -f compose.yaml -f compose.backups-offhost.example.yaml config --quiet
docker compose -f compose.yaml -f compose.backups-offhost.example.yaml up -d --build
```

The host directory must be mounted and writable by the NekoDB container's
unprivileged UID 65532. The overlay uses `create_host_path: false`, so a missing
path fails instead of silently creating a directory on the root filesystem.
Confirm that the path is on a different physical device or independently
managed storage before calling it an off-device backup. Compose cannot prove
that the host path has an independent failure domain. The base named volume is
left mounted and untouched; existing generations are not copied or migrated
automatically. Before switching an existing installation, stop writers and
verify/copy the desired backup generations under a separately reviewed
procedure. This overlay does not change the active database volume or any
other service.

## Required local inputs

Place this checkout beside the NekoDB checkout and copy
`.env.docker.example` to `.env`. A development-only helper can create a fresh
local test bundle (it does not create a Discord token):

```sh
mkdir -p secrets
go run ./cmd/nekotori-local-secrets --output ./secrets/nekodb-local-test
```

The output directory must not already exist. Keep it under the ignored
`secrets/` directory. Set the corresponding `NEKODB_*_SOURCE` and
`NEKOTORI_CLIENT_*_SOURCE` paths in `.env` to the files from that directory.
The filename mapping is `nekodb-master.key` → `NEKODB_MASTER_KEY_SOURCE`,
`nekodb-server-cert.pem` / `nekodb-server-key.pem` → the server certificate
variables, `nekodb-client-ca.pem` → `NEKODB_CLIENT_CA_SOURCE`,
`nekodb-server-ca.pem` → `NEKODB_SERVER_CA_SOURCE`,
`nekodb-health-cert.pem` / `nekodb-health-key.pem` → the health certificate
variables, and `nekotori-client-cert.pem` / `nekotori-client-key.pem` → the
Neko-Tori client certificate variables.
Then provide a test-only Discord application ID and token file if you intend
to start the Gateway. Compose intentionally refuses to render until every
required input path is supplied. The Discord token is mounted as a Docker
secret and read from a bounded token file; it is not placed in the container
environment. Never use production keys or bot tokens in this rehearsal.

The key file must contain exactly 32 raw bytes. Use separate test certificate
authorities for server identity and client identity. The NekoDB server
certificate needs DNS SAN `nekodb.local`. The client certificate URI SANs
must be `spiffe://nekodb.local/apps/nekodb-health-local` and
`spiffe://nekodb.local/apps/nekotori-local`; issue distinct keys and
certificates. The server trusts the client CA bundle, while the bot and health
probe trust the server CA. `config/principals.docker.example.json` grants the
health identity only `health` and `readiness`; the Neko-Tori identity is
limited to its `nekotori` namespace and the operations exercised by the
current adapter.

The helper creates independent server and client test CAs, a 32-byte storage
key, and three distinct leaf identities. It does not generate or include
Discord application IDs or tokens. Treat the generated bundle as disposable
local test material, never as production credentials. Slash-command
registration is forced off in the Compose service. A test bot token is needed
only if an operator intentionally starts the Discord Gateway locally.
On Windows, the helper applies a protected NTFS DACL to the generated bundle
directory for the invoking user, and files inherit that restricted ACL. The
caller still needs Docker Desktop file-sharing access to the parent path; check
that boundary before starting the local stack and do not broaden the secret
directory to make sharing easier.

## Offline command provisioning

The optional `nekodb-admin` Compose service provisions Tori's reviewed command
definitions into the existing NekoDB store. It is in the `admin` profile, has
no network, receives no Discord token or client certificate, and is never
started by the normal `up` command. It shares the NekoDB data volume only for
the explicit one-shot command. NekoDB's exclusive store lock makes the command
fail closed if the database daemon is still running.

Before changing definitions, create and verify a NekoDB backup using the
documented offline backup procedure. Copy
`config/nekotori-command-definitions.example.json` to the ignored local file
`config/nekotori-command-definitions.local.json`, review all rewards, product
prices, text, retention values, and enabled flags, then set
`NEKOTORI_COMMAND_DEFINITIONS_SOURCE` in `.env` to that local file. The checked-in
example keeps every command disabled.

Stop writers in this order and run the single atomic bundle transaction:

```sh
docker compose stop neko-tori
docker compose stop nekodb
docker compose --profile admin run --rm --no-deps nekodb-admin command-bundle \
  --store /var/lib/nekodb/nekodb.wal \
  --application nekotori --namespace nekotori \
  --definitions-file /etc/nekodb/command-definitions.json
```

Start NekoDB, verify its health and the intended command configuration, then
start Neko-Tori. The administrator service is not a runtime identity and must
not be left running. If provisioning fails or its result is unclear, retain
the backup and inspect the store before retrying; do not delete the volume or
use `down -v`.

## Health meaning

NekoDB health is a real TLS 1.3/mTLS `readiness` protocol request using its
separate read-only principal. Neko-Tori's private `127.0.0.1:8722` endpoint
keeps `/health/live` as process liveness and returns ready from
`/health/ready` only when both the Discord Gateway is READY and the
authenticated NekoDB readiness and required-operation capability checks
succeed within their bounded timeout. `/health/components` reports capability
health separately. Dependency errors and missing grants are not exposed. The
endpoint is not published outside the container.

## Build limitations

The Dockerfiles pin the Go toolchain patch release and the multi-architecture
OCI digests for the Dockerfile frontend, Go build image, and Distroless runtime.
The selected build and runtime indexes include Linux AMD64 and ARM64. GitHub
Actions are pinned to verified full commit SHAs with readable release tags in
comments. Updating a base or action requires reviewing its upstream version
and immutable reference together, then passing CI. These pins do not by
themselves guarantee byte-for-byte identical images across different BuildKit
versions or build environments. CI builds AMD64 and ARM64 images but does not
publish them or start containers.
GitHub Actions validates the Compose configuration and builds the AMD64 and
ARM64 images. Docker is not installed in the current local environment, so a
local container startup, persistence rehearsal, and Raspberry Pi hardware run
remain unverified.

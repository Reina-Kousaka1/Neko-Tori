# Neko-Tori ↔ NekoDB protocol v1 integration

Neko-Tori uses the official Go client and protocol packages from NekoDB commit
`69697aafda4bafb014cc0be11baccb98c25d5e8c`, vendored to keep this repository
buildable independently. The wire contract is documented in NekoDB's
`docs/network-protocol-v1.md`.

## Identity and transport

The client certificate identity is the URI SAN
`spiffe://nekodb.local/apps/nekotori`, issued by a CA trusted by the configured
NekoDB server. Neko-Tori validates the server chain against its separate CA
file and `NEKODB_SERVER_NAME`. Transport is TLS 1.3 only with ALPN `nekodb/1`;
there is no plaintext fallback or shared admin token.

## Namespace and permissions

NekoDB binds data to both certificate identity and an explicit namespace.
Server-side principal policies list permitted namespaces and operations;
controller and read-only roles cannot write. Neko-Tori's certificates and
server-side policy are not provisioned by this repository.

## Request semantics

Request IDs are correlation only. Mutations use a distinct idempotency key.
The adapter supports health, readiness, get, put, and delete within one
configured namespace, plus guild-scoped `economy-daily` and `economy-balance`
operations, including atomic `economy-transfer`. Economy records are isolated
by the authenticated application identity and namespace. Each operation must
be granted explicitly by the NekoDB principal policy; deployments that enable `/pay` or
`nya!pay` must add `economy-transfer` to the Neko-Tori principal's grants. The
fixed application namespace is authorized by NekoDB policy; Discord guild/user
IDs are passed separately as strings and never become policy wildcards. The
client never retries automatically. After a timeout
or connection loss, the caller must repeat the exact mutation with the same
idempotency key to resolve an unknown outcome safely.

## Current status

- **Implemented in NekoDB:** bounded length-prefixed JSON, TLS 1.3/mTLS,
  certificate chain and URI SAN identity validation, configured serial
  revocation, explicit namespace/operation grants, per-application isolation,
  rate limiting, encrypted storage, and idempotent mutations.
- **Implemented in Neko-Tori:** strict endpoint, namespace, server-name,
  certificate path, timeout, Discord token, and application-ID validation;
  authenticated database adapter with no automatic mutation retries. The
  Discord token may be read from a bounded secret file, mutually exclusive
  with the direct environment-variable form.
- **Implemented in Neko-Tori:** `/ping`, `/db-health`, `/daily`, `/balance`, and
  `/pay` with typed recipient and amount options,
  with the same handlers reachable through `nya!` and direct bot mentions. The
  database health and economy commands call the real NekoDB protocol client.
- **Tested locally:** a synthetic daily claim commits through mTLS, replays the
  same Discord invocation ID without a second credit, respects cooldowns, and
  keeps a user's balances separate between guilds.
- **Tested locally:** the `/pay` shared command handler performs a guild-scoped
  mTLS wallet transfer, replays the same invocation without double-debiting,
  and keeps the recipient balance isolated across guilds. Prefix, mention, and
  slash argument paths share the handler; no live Discord registration was run.
- **Tested locally:** generated CA/server/client certificates; authenticated
  loopback protocol health/readiness, get/put/delete, idempotent replay,
  changed-payload rejection, ungranted namespace denial, and rejection of an
  untrusted server. Tests use only synthetic data and temporary files.
- **Prepared, not live-tested:** Discord Gateway startup and slash-command
  synchronization. Registration is off by default and requires
  `NEKOTORI_REGISTER_SLASH_COMMANDS=true`; no real Discord token or REST action
  was used.
- **Not implemented:** music/Lavalink, moderation, modmail, and additional
  economy commands such as profiles/XP.

The vendored NekoDB module snapshot is pinned in `go.mod` to the source commit
above. Update the vendor snapshot and protocol integration tests together when
the NekoDB client contract changes.

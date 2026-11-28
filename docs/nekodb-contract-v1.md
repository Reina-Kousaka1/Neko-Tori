# Neko-Tori ↔ NekoDB protocol v1 integration status

NekoDB now contains a development protocol v1 implementation. Its wire
contract and current limitations are documented in NekoDB's
`docs/network-protocol-v1.md`. This repository does not yet import the NekoDB
module or open a database connection.

## Identity and transport

The planned Neko-Tori client identity is the URI SAN
`spiffe://nekodb.local/apps/nekotori`, issued by a CA trusted by the configured
NekoDB server. Neko-Tori will validate the server certificate against its
separate CA file and `NEKODB_SERVER_NAME`. Transport is TLS 1.3 only with ALPN
`nekodb/1`; there is no plaintext fallback and no shared admin token.

## Namespace and permissions

NekoDB binds data to both application identity and an explicit namespace, so
another application cannot read Neko-Tori values merely because it has a grant
to a namespace with the same name. Server-side principal policies list
permitted namespaces and operations. Controller and read-only roles cannot
write. Neko-Tori credentials and its policy are not provisioned by this repo.

## Request semantics

Request IDs are correlation only. Mutations use a distinct idempotency key.
The NekoDB client does not automatically retry mutations; after timeout or
connection loss Neko-Tori must repeat the same operation with the same
idempotency key or query the result using a supported application flow.

## Current status

- **Implemented in NekoDB:** bounded length-prefixed JSON, TLS 1.3/mTLS,
  certificate chain validation, URI SAN identity lookup, configured serial
  revocation, explicit namespace/operation grants, per-application isolation,
  rate limiting, and idempotent get/put/delete protocol operations.
- **Prepared here:** configuration validation for TLS endpoint, server name,
  CA path, individual client certificate/key paths, Discord token, and
  application ID.
- **Not implemented here:** NekoDB module dependency, certificate files,
  connection lifecycle, reconnect policy, Discord gateway, command handling,
  and end-to-end bot/database tests.

Do not treat the two projects as operationally integrated until the client is
wired into Neko-Tori and tested against a packaged NekoDB process.

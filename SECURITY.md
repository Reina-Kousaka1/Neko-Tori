# Security status

Neko-Tori includes a Discord Gateway runtime and an authenticated NekoDB
protocol-v1 client. Automated integration tests use generated certificates,
synthetic data, and a local test server; they do not establish production
readiness or verify live Discord permissions and actions.

- Keep bot tokens, database keys, client private keys, and `.env` files out of
  Git, images, and logs. Prefer the bounded secret-file configuration used by
  the local Compose example.
- NekoDB traffic requires TLS 1.3, mutual TLS, server-name validation, a
  client URI SAN identity, and explicit server-side namespace and operation
  grants. There is no plaintext or shared admin-token fallback.
- The Tori principal is intended for its own namespace and application
  operations. Do not grant command registration, backup, restore, statistics,
  or controller permissions to the runtime identity unless a separately
  reviewed feature requires them.
- Mutating calls use durable idempotency keys and are not automatically
  retried after uncertain outcomes. Resolve an unknown result before a human
  or operator submits a new operation.
- Moderation actions require fresh Discord permission checks and durable
  intent/outcome records, but the live Discord role configuration and action
  behavior have not been verified. Pending or unknown results are not retried
  automatically.
- Slash-command registration is opt-in. No production token, certificate, or
  database has been used for the integration tests. Do not treat local test
  success as authorization to deploy or replace an existing bot.

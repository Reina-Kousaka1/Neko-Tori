# Neko Controller client (Neko-Tori)

Neko-Tori has an opt-in protocol-v1 service client. It remains disabled unless all connection and certificate settings are configured. The client presents only the `neko-tori` service identity; a valid service certificate does not grant management permissions.

Configure `NEKOTORI_NC_ADDRESS` as `host:port`, `NEKOTORI_NC_SERVER_NAME` as the exact controller DNS SAN, and absolute paths for `NEKOTORI_NC_CA_FILE`, `NEKOTORI_NC_CLIENT_CERT_FILE`, and `NEKOTORI_NC_CLIENT_KEY_FILE`. The mTLS certificate must carry the DNS SAN `neko-tori`. `NEKOTORI_NC_HEARTBEAT_INTERVAL` defaults to 10 seconds (allowed range: 1–60 seconds). Partial configuration is rejected; omit all of these fields to keep integration disabled.

The client enforces TLS 1.3, verifies the trust chain and exact configured DNS SAN with wildcard matching rejected, and maintains a random per-process session plus increasing sequence across reconnects. A process restart creates a new session. It sends bounded protocol-v1 heartbeats using a four-byte big-endian length and JSON payload (maximum 4096 bytes), and answers authenticated health requests. Network work runs in a context-cancellable worker and does not block Discord commands.

Health reflects the actual runtime: `STARTING` before Discord readiness; `DEGRADED` during Gateway reconnect or a failed existing NekoDB readiness/capability probe; `HEALTHY` only after Gateway and required NekoDB checks succeed. Economy values, database records, Discord command data, and credentials are never included. Controller unreachability is not evidence that NC failed. No JC emergency authority or inbound lifecycle operation is implemented.

The client has protocol and cancellation tests. CI runs the full race-enabled Go suite, vet, and build. This does not yet constitute a combined end-to-end run against a live NC process, Discord, or NekoDB. See [`docs/neko-controller-integration.md`](docs/neko-controller-integration.md).

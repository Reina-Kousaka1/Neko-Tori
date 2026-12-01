# Detection-only AutoMod

Neko-Tori can evaluate three bounded message rules and record detections in
NekoDB. This feature never deletes messages, warns members, changes roles,
times members out, or performs any other moderation action.

## Setup and commands

The authenticated NekoDB application principal must explicitly grant the
`moderation-automod` operation in Tori's namespace. New or legacy storage that
has not been verified as checkpoint-v3 rejects detection writes with
`UPGRADE_REQUIRED`; upgrade and verify the store before enabling this feature.

Configuration is administrator-only and slash responses are private. Detection
history is restricted to private slash invocations so message-linked
identifiers are never returned to a public channel:

- `/automod status`
- `/automod history [limit]`
- `/automod enable`
- `/automod disable`
- `/automod rule name:<rule> enabled:<true|false> [threshold] [window-seconds]`

Configuration commands share the registry through `nya!automod ...` and a
direct bot mention. History is intentionally unavailable through text
commands. Server administrators can enable the guild policy separately from
each rule. The service starts disabled and the default rules are all off.
Configuration updates use the stored version and Discord request ID as an
idempotency key; concurrent stale edits fail closed and should be retried
after reading status.

## Rules and privacy

- `mention-burst`: counts member, role, and `@everyone` mentions in one
  message; the threshold is 3–10.
- `repeated-message`: hashes normalized content in process memory only and
  detects consecutive identical messages from one member in one channel. The
  threshold is 2–10 and the window is 1–600 seconds.
- `invite-link`: detects Discord invite URL patterns.

Incoming text is processed in a 256-item in-memory queue, with a 4 KiB message
bound. The repeat detector holds only a SHA-256 digest and timestamps in a
bounded 10,000-sender cache. Raw text is not sent to NekoDB or written to logs.
NekoDB records only guild/channel/user/message IDs, rule ID, time, and ordinal.
Per-guild persisted history is bounded to 1,000 events. Receipt retention is
30 days; expired receipt bytes are removed only by verified checkpointing or
compaction. Configuration reads are cached for at most one second, so a newly
disabled policy may be observed for that short interval by already queued
messages.

The gateway callback only performs a non-blocking enqueue. The single worker
uses the existing authenticated NekoDB client. A failed policy read or
detection write is retried up to three times with 50 ms and 100 ms backoff;
write retries use the same guild/message/rule identity, so NekoDB's idempotent
event key prevents a second audit record if the first response was lost after
commit. Persistent failure is reported without logging message data, and
later matched rules are still attempted. The input queue is not durable:
events can still be dropped when it is full, when shutdown exceeds its bounded
drain, or when all attempts fail. The loopback-only `/health/components`
response reports cumulative process-local `dropped` and `failed` counts and
marks AutoMod and overall health `degraded` when either count is nonzero. These
counters reset on restart and do not provide recovery or a durable delivery
guarantee. This is an audit aid, not a guaranteed moderation event delivery
service.

Automated moderation remains out of scope and must be designed and separately
authorized before any action is added.

## Architecture self-review

The implementation was checked against the existing single-Gateway command
registry, mTLS database adapter, permission model, and bounded-worker lifecycle.
No separate Discord client or new storage path was introduced. This is a
documented self-review; no independent Architect review tool was available.

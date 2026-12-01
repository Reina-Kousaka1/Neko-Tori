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

Candidate text is processed in four deterministic guild shards with one shared
256-item admission bound, a 64-item per-guild pending limit, and a 4 KiB message
bound. Each shard has enough buffering for the full bound, while a shared slot
counter keeps aggregate queued messages at 256. The per-guild limit prevents
one busy server from reserving the entire global queue. Messages from a guild
always use the same shard; each shard is processed serially, while different
shards can make progress concurrently. A busy shard can still delay other
guilds mapped to that shard.
After a guild's disabled policy has
been cached, later messages bypass the queue until that one-second cache entry
expires. Unknown, enabled, and expired-policy guilds continue through their
shard. The repeat detector holds only a SHA-256 digest and timestamps in a
bounded 10,000-sender cache. Raw text is not sent to NekoDB or written to logs.
NekoDB records only guild/channel/user/message IDs, rule ID, time, and ordinal.
Per-guild persisted history is bounded to 1,000 events. Receipt retention is
30 days; expired receipt bytes are removed only by verified checkpointing or
compaction. Configuration reads are cached for at most one second, so a newly
disabled policy may be observed for that short interval by already queued
messages.

The gateway callback only performs a non-blocking enqueue. Four bounded workers
use the existing authenticated NekoDB client. A slow or failing policy read
blocks only its shard, not all guilds; other guilds assigned to that shard may
wait behind it. A failed policy read or
detection write is retried up to three times with 50 ms and 100 ms backoff;
write retries use the same guild/message/rule identity, so NekoDB's idempotent
event key prevents a second audit record if the first response was lost after
commit. Persistent failure is reported without logging message data, and
later matched rules are still attempted.

An optional encrypted retry spool can preserve already-matched, content-free
detection events when NekoDB remains unavailable after retries. Configure both
`NEKOTORI_AUTOMOD_SPOOL_DIRECTORY` and `NEKOTORI_AUTOMOD_SPOOL_KEY_FILE`; the
key file contains exactly 64 hexadecimal characters encoding 32 random bytes.
Keep the key separately protected and the directory on persistent storage with
private access. Neko-Tori seals only guild, channel, user, message, rule, and
timestamp fields with AES-256-GCM. It retries pending events after startup and
periodically; it removes a record only after NekoDB confirms the idempotent
write. An OS-backed exclusive lock prevents a second process from using the
same spool directory and bypassing its capacity bound. The spool is bounded to
2,048 events and 16 MiB. A full spool, corrupt
record, or spool write failure is surfaced as degraded/failed health and never
silently treated as delivered. On Windows, restrict the directory ACL to the
service identity. The implementation flushes record contents and publishes
with `MoveFileEx` write-through without replacing an existing record. The Go
API does not expose a portable directory-handle flush on Windows, so full
directory-entry durability under power loss is not claimed.

The initial gateway ingress queue remains bounded and non-blocking. Messages
can still be dropped if that in-memory queue is full before rule evaluation,
or if a policy read fails; the encrypted spool cannot preserve a detection
that was never evaluated. Shutdown drains only for its configured bounded
window. `/health/components` reports process-local `dropped` and `failed`
counts, the current durable `pending` count, and queued messages waiting across
all four shards. A queued count does not itself mark AutoMod degraded; dropped,
failed, or durable pending work does. The counters reset after restart; pending records survive
restart only when the optional spool is configured. This remains an audit aid,
not an exactly-once or guaranteed event-delivery service.

Automated moderation remains out of scope and must be designed and separately
authorized before any action is added.

## Architecture self-review

The implementation was checked against the existing single-Gateway command
registry, mTLS database adapter, permission model, and bounded-worker lifecycle.
No separate Discord client or new storage path was introduced. This is a
documented self-review; no independent Architect review tool was available.

# Modmail

Neko-Tori can receive member direct messages through its existing DiscordGo
Gateway session and forward them to one fixed, administrator-configured guild
text channel. It does not create ticket channels, threads, or categories and
does not send Modmail content to the moderation case log.

## Setup and commands

The application requires the Discord `Guilds` and `Direct Messages` Gateway
intents, plus the privileged `Message Content` intent to forward message text.
Enable the required intents for the bot application. The bot needs permission
to view the selected destination and send messages and embeds there. The
destination must be a guild text channel where `@everyone` cannot view the
channel. Configure an existing channel; the bot does not create one.

An administrator can configure the destination using `/modmail set-channel`
with the existing channel selected, or `nya!modmail set-channel #channel`.
`/modmail status` and `nya!modmail status` report readiness without exposing
the channel ID. Other members of the configured guild cannot read this status
through the command handler. The configuration is persisted in NekoDB and
loaded automatically on subsequent DMs; Modmail is operational only after a
valid channel has been configured.

Slash command registration remains controlled by the existing
`NEKOTORI_REGISTER_SLASH_COMMANDS=true` setting. No live registration or
Discord connection has been performed by local tests.

## Message handling and privacy

Only messages from members of the configured guild are forwarded. The embed
contains the sender name and ID, source message ID, timestamp, message text,
and safe HTTPS links for Discord-hosted attachments. User content is mention
neutralized, and outgoing embeds disable allowed mentions. Other attachment
hosts, malformed links, oversized content, and excess attachments are rejected.
The member receives a DM only after a successful send and durable receipt.

By default, NekoDB stores the chosen guild/channel and minimal delivery
references; message bodies are not archived. An operator can explicitly enable
encrypted transcript storage with `NEKOTORI_MODMAIL_TRANSCRIPTS_ENABLED=true`
after provisioning the separate `modmail-transcript` command in NekoDB with a
retention between 24 hours and 365 days. The archive stores delivered message
text and staff replies, but not attachment URLs or files. It remains opt-in and
does not change the private Discord destination, which administrators must
protect. Transcript bodies use NekoDB's encrypted storage and are bounded to
128 entries per conversation generation and 12 KiB per message. Expired
entries are hidden by reads and can be pruned through NekoDB's bounded prune
operation. When enabled, Tori starts a low-frequency maintenance worker after
the Gateway is ready and attempts up to 256 expired-row removals per day;
incomplete cleanup is retried on the next cycle. Ciphertext may remain in
older WAL, backups, or snapshots until those generations are separately
retired. Discord delivery and transcript
commit are not atomic. If delivery succeeds but archiving cannot be confirmed,
the sender is told delivery succeeded but archive state is uncertain, and a
retry attempts archival without reposting the Discord message.

An independent durable delivery queue can be enabled with
`NEKOTORI_MODMAIL_DURABLE_QUEUE_ENABLED=true` after the `modmail-outbox`
command is provisioned in NekoDB. It is off by default because queued bodies
are private message content. While enabled, queued bodies and attachments are
stored encrypted for the configured retention of 24 hours to 365 days
(30 days by default); the queue is bounded to 256 pending and 512 retained
records per guild. A bounded worker resumes pending
deliveries after Gateway readiness and periodically retries pending records.
The delivery receipt is read back after a send so a repeated Gateway event
does not post twice. If the Discord result or the receipt write is ambiguous,
the item becomes `unknown` (or is conservatively converted to `unknown` after
an expired claim) and is never automatically sent again. Operators must
reconcile such records manually; this avoids claiming exactly-once delivery.
An enqueue acknowledgement means “queued”, not “delivered”; the success DM is
sent only after Discord confirms the post and NekoDB confirms the receipt.
Delivery and the separate legacy Modmail session/member metadata are not one
atomic cross-system operation, so a failure there can leave a delivered
outbox receipt that needs a repeated DM event to repair those secondary
references.

When encrypted transcripts are enabled and provisioned, administrators can
read them with the private `/modmail transcript` slash subcommand. It returns
at most five short message excerpts from the current session generation and
provides an opaque cursor for the next private page. Prefix requests are
rejected before any transcript read, and the response neutralizes user
mentions and control characters. Closed-session transcripts remain readable
until their retention deadline; reopening starts a new generation. This command
does not retrieve attachment URLs or files.

The adapter verifies that the `@everyone`
role cannot view the channel and that the bot can view and post embeds; it does
not audit every role or member overwrite. Administrators must ensure that only
the moderation team has access.

Per-sender throttling is process-local and limits rapid messages; it is not a
distributed spam-control system. The Gateway delivery and overload-notice
queues are bounded. If the delivery queue fills, a worker attempts to DM a
failure notice without blocking the Gateway callback. If both queues are
saturated, the bot logs a generic warning and the member may need to resend.
Discord does not provide
an atomic transaction with NekoDB. Before forwarding, the service persists an
in-flight delivery marker. If the process or network fails around the Discord
send, it reports an uncertain outcome and refuses automatic re-forwarding for
that source message, avoiding a likely duplicate at the cost of requiring
moderator review. A random durable claim payload makes concurrent claims from
separate service processes conflict through NekoDB's idempotency check. This
is not an exactly-once delivery guarantee.

## Verification boundary

Unit tests cover configuration, guild isolation, membership checks, private
destination validation through an adapter boundary, safe attachment handling,
idempotent and concurrent multi-process claims, ambiguous send outcomes, metadata privacy, and command
authorization, private transcript reads, pagination cursors, and mention
neutralization. Tests use synthetic IDs and in-memory storage. No live Discord
server, real member DM, or production NekoDB instance was used.

Administrators can use `/modmail reply` or `nya!modmail reply <member-id> <message>` to send a private response. The command targets only a current member of the configured guild and stores the moderator and recipient IDs, a request digest, and the Discord delivery reference without retaining the reply body. Its request ID prevents duplicate DMs: replaying the same request is a no-op, while reuse with changed content is rejected. If Discord's send result or the final metadata write is ambiguous, a durable pending marker blocks automatic retries. The operator must verify delivery before following up.

## Session lifecycle

Neko-Tori also uses NekoDB's typed `modmail.session.v1` command. A delivered
member DM opens or reopens one guild/member session using the source Discord
message ID as its durable idempotency key. The stored session contains only
IDs, lifecycle state, assignment, timestamps, generation, and the latest 32
action records; it contains no message text or attachment URLs. If Discord
delivery succeeds but the session write is unavailable, the bot does not claim
success to the member. A retry recovers the existing delivery reference and
retries the same idempotent session transition without forwarding a duplicate.

Administrators can inspect a session with `/modmail session` or
`nya!modmail session <member-id>`. `/modmail assign`, `release`, `close`, and
`reopen` change lifecycle state; the text forms take the same member ID. These
commands are administrator-only and use the Discord interaction/message ID as
the idempotency key. Assignment is serialized by NekoDB, so two concurrent
moderators cannot both acquire the same session. Staff replies are rejected
for closed sessions and for sessions assigned to another moderator. A new DM
from the member opens a new generation and clears the prior assignment.
Closing also clears the assignment atomically, so closed-session metadata does
not retain an inactive moderator owner.

Before enabling these lifecycle commands, a trusted NekoDB operator must
provision a versioned `modmail` command definition with kind
`modmail.session.v1` in Neko-Tori's namespace, and the bot's existing
application certificate must have `command-execute`. Do not grant the bot
`command-register`; use the NekoDB `command_targets` allowlist for operator
provisioning. See NekoDB's `docs/modmail-sessions.md` for the wire contract.

For the optional durable queue, the operator must similarly provision the
versioned `modmail-outbox` command with kind `modmail.delivery.v1` and set
`delivery_retention_ms` from 86,400,000 (24 hours) through 31,536,000,000
(365 days); omission keeps the 2,592,000,000 ms (30-day) default. Increase the
definition version when changing retention and enable
`NEKOTORI_MODMAIL_DURABLE_QUEUE_ENABLED=true`. The bot needs only its existing
`command-execute` grant for this namespace. Queue payloads remain encrypted
private content and are pruned after their configured expiry.

NekoDB transactions make each session transition atomic and idempotent, but
Discord delivery and storage cannot share a distributed transaction. The
outbox therefore uses conservative `unknown` outcomes rather than claiming
exactly-once delivery. Without the explicit outbox opt-in, no message-content
persistence is introduced. No ticket channels or threads are created.
The recipient must also have a persisted reference to a previously delivered Modmail message; administrators cannot use this command to send unsolicited DMs to arbitrary guild members.

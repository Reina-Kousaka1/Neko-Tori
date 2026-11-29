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

NekoDB stores the chosen guild/channel and minimal delivery references. The
message body and attachment URLs are not stored by this Modmail service. The
Discord destination itself contains the forwarded content and must be kept
private by server administrators. The adapter verifies that the `@everyone`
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
authorization. Tests use synthetic IDs and in-memory storage. No live Discord
server, real member DM, or production NekoDB instance was used.

Administrators can use `/modmail reply` or `nya!modmail reply <member-id> <message>` to send a private response. The command targets only a current member of the configured guild and stores the moderator and recipient IDs, a request digest, and the Discord delivery reference without retaining the reply body. Its request ID prevents duplicate DMs: replaying the same request is a no-op, while reuse with changed content is rejected. If Discord's send result or the final metadata write is ambiguous, a durable pending marker blocks automatic retries. The operator must verify delivery before following up. This reply path is not a session, assignment, transcript, or ticket workflow.
The recipient must also have a persisted reference to a previously delivered Modmail message; administrators cannot use this command to send unsolicited DMs to arbitrary guild members.

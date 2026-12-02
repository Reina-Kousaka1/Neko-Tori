# Neko-Tori runtime foundation

Slash interactions, `nya!` messages, and direct bot mentions dispatch through
one command registry. At most 64 slash and prefix commands run concurrently,
with no more than eight per guild. When a limit is reached, new requests
receive a retry-later response without starting extra NekoDB or Lavalink work.
Command execution uses the separate
`NEKOTORI_COMMAND_TIMEOUT` deadline (30 seconds by default), while individual
NekoDB operations retain their shorter `NEKODB_TIMEOUT`. On shutdown, command
admission closes, active command contexts are cancelled with the bot lifecycle,
and the runtime waits up to ten seconds for handlers to release their slots.
Each `Bot` instance is single-use: a second `Run` call is rejected so it cannot
register duplicate Gateway handlers or start competing local health listeners.
After a startup failure or shutdown, restart the process to create a fresh
runtime instance.
The loopback-only `/health/components` endpoint reports Discord Gateway,
NekoDB, and optional Lavalink state. A disconnected optional music node marks
the service degraded; it does not mark the bot unready or expose node details.

## Request flow

`cmd/nekotori` loads and validates configuration, constructs the NekoDB
protocol-v1 client, builds one command registry, and opens one DiscordGo
Gateway session. Slash interactions, `nya!` messages, and direct bot mentions all
dispatch through the same registry. `/help` derives its paginated command guide
from that registry; its category menu and navigation buttons are scoped to the
requesting user. Fixed slash-option choices are validated in the registry and
sent to Discord as the same declared values.
`db-health` uses NekoDB's authenticated
readiness operation when the adapter supports it, so its positive response
means the store is ready for normal operations; transport-only adapters fall
back to a health request. Economy commands (`daily`, `balance`, `pay`, `buy`, `refund`,
`inventory`, and the configured reward/profile commands) invoke versioned,
data-only NekoDB command definitions through one `command-execute` operation.
`shop` reads the product list from the same versioned purchase definition used
by `buy`, then displays up to eight products per private page with each
limited item's current guild stock. Slash pages add Previous/Next buttons bound
to the invoking member; component requests from another user are rejected.
Availability is a consistent read but can
change before purchase; NekoDB atomically enforces stock with the wallet
debit, inventory change, history, and idempotency receipt.
Products may include a syntax-validated HTTPS `preview_url`; `shop` and
`nail-catalog` display it as a bounded link. Tori does not fetch preview URLs
or verify public reachability, so operators must configure public links without
credentials or private query tokens.
The `/buy` item option also requests bounded autocomplete suggestions from
that same guild-scoped catalog. Suggestions omit invalid and sold-out products;
they are advisory only, and NekoDB remains authoritative for every submitted
purchase.
The `/wardrobe`, `/equip`, and `/unequip` commands use the same registry and
NekoDB client. NekoDB enforces same-guild ownership and atomically records
equipped slots and mutation receipts; Tori only renders the bounded result.
`outfit-save`, `outfit-list`, `outfit`, and `outfit-delete` manage up to ten
NekoDB-backed presets per member and guild. Applying a saved outfit replaces
the member's equipped slots atomically after NekoDB rechecks the current item
allowlist and inventory. Discord interaction IDs are the mutation idempotency
keys; the adapter does not retry ambiguous writes.
Slash `/outfit-save` collects the preset name in a modal whose custom ID is
bound to the invoking member and guild. Submission uses the same registry
handler and durable NekoDB write as prefix and mention invocations.
The `/nails`, `/nail-catalog`, `/nail-set`, and `/nail-clear` commands provide
a focused nail-studio view over the same guild-scoped purchase catalog and
wardrobe. Catalog details come from validated NekoDB definition metadata; wear
changes use the configured `nails` slot and require current-guild ownership.
Tori does not create catalog entries or bypass purchase and ownership rules.
The `/collection` command is a read-only view of NekoDB's versioned Fashion
Calendar result for the current guild, including its configured local time zone,
date, season, and day segment. Tori performs no holiday calculations and stores
no independent rotation timer.
NekoDB owns the business rules and records the definition version with
mutations. The bot does not access NekoDB storage files directly.
The synthetic NekoDB integration test drives one daily claim through the
actual slash handler, then reads its durable balance through both the `nya!`
prefix and direct bot-mention handlers. It also repeats one slash purchase and
checks the atomic wallet debit, inventory entry, durable idempotency result, and
both values after reopening the store. It stops the synthetic database server
and confirms that a subsequent balance interaction returns a safe generic
failure without leaking transport details. Discord REST is recorded locally;
the test does not connect a Gateway or verify application registration.
Moderation commands fetch fresh guild, role, and member data from Discord REST,
evaluate the fail-closed permission and hierarchy policy, reserve a durable
NekoDB case, recheck authorization, perform one REST action, and persist its
outcome. A repeated interaction never repeats the action. An uncertain
response or failed outcome write leaves a case requiring a private,
moderator-authorized review. The review appends evidence and an observed
outcome without changing the original status or repeating the Discord action.
The optional private-slash-only `/cases` command reads a bounded, newest-first
history only when the NekoDB principal explicitly grants `moderation-history`.
Each request also fetches the actor's current guild membership and roles from
Discord REST; only the guild owner, an administrator, or a member with Manage
Messages or Manage Guild can view it. Prefix and mention invocations never
return case data because those replies are public. Both authorization layers
fail closed.
The optional `/automod` command uses the separately granted
`moderation-automod` operation. Tori evaluates a small fixed set of detection
rules on a bounded background worker and sends only content-free event
metadata to NekoDB. Policy is disabled by default, configuration is
administrator-only and versioned, and no automatic moderation action exists.
An optional encrypted, bounded local spool preserves already-matched events
through NekoDB outages when configured. Ingress overflow and failed policy
reads remain observable loss boundaries. See [`automod.md`](automod.md) for
thresholds, cache timing, retention, and delivery limits.
Slash replies for economy and moderation commands are ephemeral except for
`/daily` success and cooldown responses. `/daily` operational failures use a
sanitized ephemeral follow-up. Prefix and mention replies are sent to their
invoking channel because Discord text messages do not support ephemeral
visibility.

Eligible server messages are queued to a bounded worker for XP. The Gateway
callback does not wait on NekoDB. Bot messages, direct messages, blank content,
and recognized commands are excluded; Tori's one-minute local throttle bounds
traffic, while NekoDB remains authoritative for XP cooldown and idempotency.

The NekoDB adapter opens a bounded TLS 1.3/mTLS request connection per
operation. Server identity is checked against the configured CA and DNS name;
the client certificate carries the app identity SAN. The adapter has no
automatic mutation retry. A caller must retain and reuse its idempotency key
when resolving an unknown write outcome.

Modmail uses this same Gateway session and a bounded background queue. It
accepts DMs only from members of its single persisted guild configuration,
validates the fixed destination as a guild text channel hidden from
`@everyone`, and rechecks the bot's send/embed permissions before forwarding.
Delivery metadata is stored without message bodies by default. An explicitly
enabled NekoDB outbox retains encrypted queue payloads for the configured
24-hour to 365-day period (30 days by default), resumes pending items after
Gateway readiness, and moves ambiguous outcomes to
`unknown` rather than automatically forwarding them again. Details and
privacy boundaries are in `docs/modmail.md`.

## Gateway and command registration

The loopback-only `/health/live` endpoint reports process liveness.
`/health/ready` is stricter: it returns ready only after the Discord Gateway is
ready, a bounded authenticated NekoDB readiness request succeeds, and the
authenticated principal has every operation required by the adapter. Missing
grants or capability-discovery errors keep the container unready; the
`/health/components` response reports capability health separately without
exposing missing operation names. The healthcheck request is limited to two
seconds; liveness never performs a network call.

The requested gateway intents are Guilds, Guild Messages, Direct Messages,
Message Content, and Guild Voice States. Direct Messages is required for
Modmail. Message Content is privileged and must be enabled for prefix, mention,
and Modmail body handling.

Slash command registration is disabled by default. Setting
`NEKOTORI_REGISTER_SLASH_COMMANDS=true` enables targeted create/edit calls for
Neko-Tori's registered commands. It does not bulk-overwrite or delete other
application commands. No Discord REST call or Gateway connection is made by
tests. Set `NEKOTORI_SLASH_COMMAND_GUILD_ID` to a validated Discord guild ID
to scope registration to one private test server; leave it blank for global
registration. Lookup and create/edit calls use the same scope, so guild testing
does not modify global commands.

The rule-based presence rotation applies its first activity after the Gateway
`Ready` event and stops with the bot lifecycle. The full configured interval
starts after that first update and restarts after each rotation or reconnect;
time spent waiting for Gateway readiness does not consume the interval.
Consecutive duplicate activities are not sent again; each new `Ready` event
reapplies the current activity. Its default interval is 120 seconds. Operators
may configure two to sixteen `playing`, `watching`, or `listening` activities
through `NEKOTORI_PRESENCE_ACTIVITIES` using `type:text|type:text`; each text is
limited to 128 Unicode code points. The interval can be set from 120 seconds
through 24 hours with `NEKOTORI_PRESENCE_INTERVAL`. Presence updates are
best-effort and failures are logged without activity text or credentials.
When `NEKOTORI_PRESENCE_GUILD_ID` is set, the bot also makes a bounded,
read-only Fashion Calendar request for that one explicitly selected guild.
The returned validated collection name is included as an additional activity
in the normal rotation. When present, the validated season and day segment
are included too, so the text reflects the configured calendar context. The
bot also checks the bounded, read-only catalog for Nail Studio products in
that active collection and can add a Nail Studio activity when one is present.
If the catalog check fails, the calendar activity remains available and the
configured activity rotation continues normally. The bot identity is used only
as the required read actor; no user profile or personal data is fetched. If the
calendar lookup fails or is not configured, the configured activity rotation
continues unchanged.

For a plain bot mention, Tori sends the cached guild `preferred_locale` with
the read-only NekoDB persona request. NekoDB chooses an exact locale, then a
language-only response, then the untagged default pool. If guild state is not
cached, Tori omits the locale and uses the configured default pool. Locale
selection does not persist member language preferences or message content.

The `/transform`, `/nekoprofile`, and `/restore-look` commands use the same
slash, `nya!`, and mention registry. They store only the invoking member's
guild-scoped cosmetic look in NekoDB; `random` selects deterministically from
the four documented variants per Discord request ID, so an interaction retry
cannot choose a different look. A look expires after one hour or can be ended
early. Slash replies are ephemeral. No Discord profile, nickname, or role is
changed, and the commands never target another member. The matching NekoDB
`persona.transformation.v1` definition must be provisioned with the same
variant IDs before these commands can succeed.

## Dependency snapshot

NekoDB client/protocol/server/economy/command/social source is vendored from commit
`b729e69d8f1e2339e0371126bbee46e9f7d12d12`. DiscordGo is pinned at v0.29.0.
The supplementary `golang.org/x/crypto` dependency is overridden to v0.59.0
and vendored with the other modules. The pinned NekoDB pseudo-version and
checked-in vendor tree refer to the same source commit. Refresh the pin and
vendor tree together, then rerun the integration tests.

## Boundaries and self-review

There is no live Discord token, command registration, production certificate,
or production database in this development setup. Moderation handlers were
tested with a local fake Discord API and synthetic NekoDB mTLS server; live
role state and action permissions remain unverified. Gateway reconnect behavior
is delegated to DiscordGo; the official NekoDB client reuses up to four idle
authenticated connections, limits active requests to 32 by default, applies
bounded request timeouts, and never retries mutations automatically. Requests
above its configured concurrency bound fail before network I/O. Certificate
reload closes idle connections from the previous TLS generation. Guild XP and
economy commands require their corresponding NekoDB command definitions. Music
commands require optional Lavalink configuration; live playback remains
unverified. Modmail
uses one fixed channel with durable delivery claims and guild/member-scoped
session lifecycle and assignment. Moderation-case reconciliation requires one
exact bot-authored Discord audit entry for supported actions and never retries
the action. Message-content transcripts are deliberately not persisted.

The automated slash-path integration test invokes Neko-Tori's actual
`InteractionCreate` handler with a synthetic event, authenticates to a local
NekoDB server using generated mTLS certificates, records the private deferred
Discord response through a fake REST transport, and verifies a daily reward,
duplicate delivery, and store reopen. It also creates a durable reminder
through the slash handler, replays the same interaction, exercises prefix and
mention routes, restores the encrypted store, and confirms that the same
reminder identity remains idempotent. Reminder-worker behavior and its DM
payload are covered with fakes; the test does not open a Discord Gateway or
verify live Discord REST behavior.

Local process configuration accepts either `NEKOTORI_DISCORD_TOKEN` or a
bounded `NEKOTORI_DISCORD_TOKEN_FILE`, never both. Compose uses the file form
with a Docker secret mount; token values are not baked into the image or
Compose environment.
Token and Lavalink password files are read with their configured byte bounds
from regular files without following a final-component symlink or Windows
reparse point. Filesystem ACLs and ownership remain the operator's
responsibility.

No separate Architect tool is available in this environment. This is a
documented architecture self-review, not an independent review. The review
checked atomic purchase and XP receipts in NekoDB, server-scoped inventory reads,
catalog item validation, response-size bounds, the shared slash/prefix/mention
dispatch path, default-off REST registration, privileged
intent declaration, TLS name/CA verification, distinct request and
idempotency IDs, no automatic mutation retry, and synthetic-only integration
fixtures.

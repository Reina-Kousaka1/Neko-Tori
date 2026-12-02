# Neko-Tori ↔ NekoDB protocol v1 integration

Neko-Tori uses the official Go client and protocol packages from its pinned
NekoDB module revision, vendored to keep this repository buildable
independently. The Go module pin and vendor tree refer to the same source
revision. The wire contract is documented in NekoDB's
`docs/network-protocol-v1.md`.

## Scheduled reminders

`/remindme create`, `/remindme list`, and `/remindme cancel` use the
application/namespace-scoped `utility.reminder.v1` NekoDB command. The sample
definition is disabled by default; a trusted NekoDB operator must enable it.
The bot needs only its existing `command-execute` grant, never
`command-register`. Schedule requests use the Discord interaction or message
Snowflake as a stable reminder ID and derive the absolute due time from that
Snowflake, so replaying the same request retains the original schedule.

Delays are limited to 2 minutes through 365 days. Message bodies are limited to
500 bytes and never appear in the list response. Reminders are guild- and
member-scoped, bounded to 32 pending and 64 retained per member, and retained
for 30 days after their scheduled time. Slash responses are ephemeral; prefix
and mention responses are public but do not echo private reminder text.

After the Gateway becomes ready, a background worker polls every 30 seconds,
claims due reminders atomically, and sends a direct message with all Discord
mentions disabled. On a confirmed send, NekoDB records delivery and erases the
body. Any send failure with an uncertain outcome is marked `unknown` and is
not retried automatically; this favors duplicate prevention over guaranteed
delivery. The two-minute claim lease is recovered as `unknown` after expiry.
Expired records are pruned in bounded pages during startup and daily upkeep.
Bounded idempotency receipts require the NekoDB storage format to be
checkpoint-v3 or newer; older stores fail closed until the documented offline
checkpoint upgrade is performed. No live Discord message is sent by tests.

Persona mention requests may include the cached guild locale. NekoDB selects
an exact locale, then a language-only variant, then the untagged default pool;
the response content remains data-only and is never interpolated.

## Identity and transport

The client certificate identity is the URI SAN
`spiffe://nekodb.local/apps/nekotori`, issued by a CA trusted by the configured
NekoDB server. Neko-Tori validates the server chain against its separate CA
file and `NEKODB_SERVER_NAME`. Transport is TLS 1.3 only with ALPN `nekodb/1`;
there is no plaintext fallback or shared admin token.

The official client caps concurrent requests at 32 by default (configurable
up to 256) and retains up to four idle connections. Requests rejected at the
concurrency cap return before opening a socket; mutations are never retried
automatically after transport errors.

## Client certificate renewal

The adapter retains only the configured CA/certificate/key file paths. On Unix,
send `SIGHUP` to Neko-Tori after atomically replacing those files to make the
official NekoDB client reload them. The new CA bundle and client certificate
are fully validated before the client swaps identity; if validation fails, the
old identity stays active and the bot continues running. Idle connections from
the old TLS generation are closed, and in-flight requests are allowed to
finish. Windows has no SIGHUP path here; restart Neko-Tori after replacing the
files.

For a CA or client-identity change, first stage overlapping trust on both
sides: NekoDB must trust the new client issuer, and Tori must trust the new
server issuer. Reload NekoDB's TLS state and Tori's client state while both old
and new certificates remain valid. Verify a read-only NekoDB health request
with the new identity before removing the old trust or revoking its serial.
Keep the old certificate and trust files available for rollback until that
verification succeeds. This is an operator-controlled renewal procedure, not
automatic issuance, rotation, or a zero-downtime guarantee.

## Namespace and permissions

NekoDB binds data to both certificate identity and an explicit namespace.
Server-side principal policies list permitted namespaces and operations;
controller and read-only roles cannot write. Recent case history additionally
requires an explicit `moderation-history` operation grant. Neko-Tori's
certificates and server-side policy are not provisioned by this repository.
The runtime performs a bounded, authenticated `capabilities` request at startup
and compares the effective role-filtered operation list with the adapter's
required operation set. Missing grants or an older server that does not support
capability discovery are reported as sanitized warnings; they do not prevent
the Discord Gateway from starting. `/health/ready` additionally requires a
successful capability check with every required adapter operation granted, so
the process is not advertised as ready while a feature's database access is
missing. `/health/components` reports that state without disclosing operation
names. Grant `capabilities` to the application principal; the response returns
operation names only and does not reveal configured namespaces. The example
principal includes this grant.
The local mTLS integration test verifies that Tori receives exactly the
synthetic principal's effective grants from the real NekoDB server and reports
the remaining adapter grants as missing.

## Request semantics

Request IDs are correlation only. Mutations use a separate idempotency key.
The adapter supports health, readiness, get, put, and delete in one configured
namespace. Readiness validates the current live-key, receipt, and WAL counters
against the hard limits returned by NekoDB; missing, negative, or over-limit
values make the response invalid. Tori does not expose these counters through
public commands. The ephemeral `/db-stats` command exposes only aggregate
counters to Discord server administrators; it never returns stored keys,
values, or filesystem paths. Neko Coins commands invoke versioned, data-only
NekoDB command definitions through `command-execute` (`daily`, `weekly`, `work`,
`fishing`, `mining`, `balance`, `profile`, `pay`, `deposit`, `withdraw`, `buy`, `refund`, and
`inventory`); Tori no longer needs direct economy mutation grants. Definitions
are application and namespace scoped. A separate trusted administrator must
provision them through
`command-register`, with its target application explicitly listed in
`command_targets`. Do not give the bot's application certificate the
`command-register` grant. Discord guild and user IDs remain strings and are
separate from the authorized namespace. Mutating calls use the Discord
invocation ID as their durable idempotency key. The client never retries
automatically; after a timeout or connection loss, resolve the same mutation
with that same key. Weekly and work amounts and rolling cooldown durations are
set in their NekoDB command definitions; no defaults or calendar-week behavior
are assumed.

`/giveaway` uses the typed `economy.giveaway.v1` command definition. Creation
escrows the configured NekoCoin prize atomically; each guild member can enter
once, and the creator can close or cancel the drawing. Closing selects a winner
using `crypto/rand` and transfers the escrow in the same NekoDB transaction; an
empty drawing refunds its creator. Every mutation requires a durable
idempotency key, while listing and status are reads. The sample definition is
disabled and caps the reward at 5,000 NekoCoins. There is no automatic deadline
or Discord announcement delivery. Configure and enable this command only
through the separately authorized NekoDB operator path.

The `career` command uses the typed `economy.career.v1` definition. It offers
guild-scoped `profile`, `select`, and `practice` actions for the configured
career paths. Selection and practice require the Discord invocation ID as the
idempotency key. NekoDB atomically commits practice XP, the configured virtual
Neko Coin reward, cooldown, and ledger history. A timeout is treated as an
uncertain outcome; the same invocation must be retried unchanged. Provision the
career definition through the trusted operator path before enabling the Discord
command; the sample command bundle keeps it disabled.

`/fishing` and `/mining` use `economy.fishing.v1` and `economy.mining.v1`
definitions. Each definition supplies one to 32 safe display outcomes with
positive Neko Coin amounts and relative weights; NekoDB chooses the outcome and
stores it atomically with the wallet credit, per-activity cooldown, history,
and idempotency receipt. A replay shows the original outcome, including after
the definition is updated. These virtual activities do not support real-money
conversion. For example, a trusted operator can provision a definition using
the existing NekoDB `command` tool with data like:

```json
{
  "name": "fishing",
  "version": 1,
  "kind": "economy.fishing.v1",
  "enabled": true,
  "cooldown_ms": 3600000,
  "reward_outcomes": [
    {"id": "silver-minnow", "name": "Silver Minnow", "amount": 3, "weight": 8},
    {"id": "moon-carp", "name": "Moon Carp", "amount": 20, "weight": 1}
  ]
}
```

Provision `mining` separately with its own outcomes and cooldown. Keep
`command-register` restricted to a trusted operator identity; Neko-Tori's
runtime certificate needs only its existing `command-execute` grant.

Consent-based `/social` actions use the `social.interaction.v1` definition and
the same `command-execute` grant. Neko-Tori verifies the selected recipient is
a current member of the invoking guild; NekoDB enforces bilateral consent,
guild-scoped actor cooldown, and idempotency atomically. Consent defaults to
off. See [`social-interactions.md`](social-interactions.md) for the exact
operator provisioning and privacy boundaries.

The adapter also supports `moderation-history`, a bounded newest-first query
scoped to one guild. It is separate from `command-execute` and must be granted
explicitly by the server operator. Neko-Tori performs an additional fresh
Discord REST permission check before displaying results, and only the private
slash invocation returns case data; public prefix/mention replies do not.

The separately granted `economy-reconcile` operation enables the private
`/wallet-audit` diagnostic. It audits only the invoking administrator's own
wallet in the current guild. The command returns aggregate consistency status
and entry count, never transaction references, and does not change stored data.
It does not run through public prefix or mention messages. The complete scan is
bounded to 100,000 ledger entries, so operators should grant this operation
only when they intend to make the diagnostic available to server administrators.

The typed client also exposes bounded guild-scoped sorted sets through the
`sorted-set-read` and `sorted-set-write` grants. `SortedSetAdd`,
`SortedSetRemove`, `SortedSetScore`, `SortedSetMembers`, and `SortedSetRange`
preserve integer scores and validate Discord guild/member IDs. Mutations require
caller-provided idempotency keys and are not retried automatically. The server
limits each set to 256 members and each range to an explicit bounded result;
the authenticated application, configured namespace, and guild jointly scope
the stored set. Grant these operations only to the application that needs them.
This is protocol/client support only: no Tori command or economy feature
currently consumes sorted sets.

## Modmail session lifecycle

The Modmail client uses the typed `modmail.session.v1` NekoDB command for
guild/member session state. A trusted operator must provision the `modmail`
definition in the Neko-Tori namespace and allow `command-execute` for the bot
principal; the bot must not receive `command-register`. By default, the adapter
sends only Discord IDs, lifecycle actions, and idempotency IDs. If
`NEKOTORI_MODMAIL_TRANSCRIPTS_ENABLED=true` and the separate
`modmail-transcript` definition is provisioned, it also sends delivered message
text and staff replies to NekoDB's encrypted transcript store; attachment URLs
are never included. Transcript retention must be set in the definition to 24h–
365d, and expiry pruning is a separate bounded operation. Session assignment,
transcript isolation, and transcript idempotency use NekoDB's atomic
transaction path. See `modmail.md` for command and delivery behavior.

The typed adapter also exposes NekoDB's signed counter primitive through the
`counter-read` and `counter-write` grants. `CounterGet` distinguishes an absent
counter from a stored zero; `CounterAdd` applies a signed 64-bit delta and
returns a durable idempotency receipt. Counter identity and idempotency are
scoped by authenticated application, configured namespace, guild, and logical
name/key as applicable. Read-only/controller roles may only read when granted.
No Tori economy command consumes these counters: NekoDB's configured economy
commands remain the Neko Coins source of truth.

The typed adapter also supports bounded guild-scoped hashes, sets, and lists
through `hash-read`/`hash-write`, `set-read`/`set-write`, and
`list-read`/`list-write`. `Database.HashGet/HashSet/HashDelete`,
`SetContains/SetMembers/SetAdd/SetRemove`, and list length/index/push/pop
methods use the configured application namespace and an explicit Discord guild
ID. Mutations require caller-stable idempotency keys and are never retried
automatically. The server enforces collection bounds and authorization per
operation; operators must grant only the required read/write operations to the
Neko-Tori principal. These primitives are currently adapter support, not a
dependency of the economy or other user-facing command paths. The mTLS
integration test exercises each type against an isolated temporary NekoDB
store, including durable replay behavior for set and list mutations.

`/deposit` and `/withdraw` accept a positive whole-number amount and move funds
atomically between the caller's wallet and guild bank using the `bank` command
definition (`economy.bank.v1`). Both are guild-only, private slash commands;
prefix and mention dispatch use the same handler. The Discord invocation ID is
the durable idempotency key, so a retry resolves the same movement. `/profile`
reads wallet, bank, streak, XP, and level from one consistent NekoDB profile.
The bank definition must be provisioned by the separate administrator before
these commands are available.

`/bank balance`, `/bank deposit`, and `/bank withdraw` provide a grouped
interface to those same bank operations; they do not create a second ledger or
use a different transaction path. `/timezone zone:<IANA name>` stores a
per-guild, per-user preference under the Neko-Tori application namespace using
the existing generic `get` and idempotent `put` protocol operations. It does
not mutate economy state. `/profile` displays that preference alongside the
consistent fields returned by the existing NekoDB profile command.

The `buy` command takes one catalog item ID. NekoDB owns price, label, balance
debit, inventory quantity, purchase history, and durable idempotency; Tori does
not accept a client-supplied price. The purchase result is private for slash
interactions, and prefix/mention forms share the same handler. Inventory reads
are also private for slash interactions and remain guild-scoped. Operators
register catalog items through the offline admin utility's bounded
`--products-file` JSON input. Updating a definition requires a higher version.
Each product may set a positive `stock_limit`; the limit and remaining count
are read from NekoDB and shown by `/shop` and `nya!shop`. Stock is isolated
per guild, enforced atomically during purchase, and restored when a limited
item is refunded. Availability can change after it is displayed, so NekoDB's
purchase result remains authoritative. Omitted or zero stock means unlimited.
Products may include an optional HTTPS `preview_url` (maximum 512 bytes)
without credentials, query parameters, fragments, nonstandard ports, or
mention syntax. NekoDB validates syntax but does not check whether a host is
public or reachable. `/shop` and `/nail-catalog` display the link; Tori never
fetches it. Configure only public, non-secret URLs because catalog readers can
see the value.
The purchase definition may optionally enable NekoDB's deterministic weighted
catalog rotation. Tori continues to use the same catalog and purchase requests;
NekoDB selects a stable subset for each configured UTC period and enforces
period-scoped limited stock. Configure rotation on the NekoDB purchase
definition, not in a bot-local timer. Re-registering a higher definition
version intentionally selects a new generation. The Tori example bundle keeps
rotation off by default. To enable it, prepare a reviewed replacement for the
complete `buy` definition, preserve the intended catalog fields, set a higher
definition version, and add (for example) `"rotation":{"interval_ms":604800000,"count":2}`.
Optional product `rotation_weight` values are integers from 1 through 1,000;
omitted or zero means 1. The interval is limited to one hour through seven
days, and the selected count must not exceed the number of candidate products.
Keep the definition disabled until the operator explicitly chooses to enable
it. NekoDB documents the strict JSON bundle format and registration procedure
in its [`backup-format.md`](https://github.com/Reina-Kousaka1/NekoDB/blob/main/docs/backup-format.md).
The purchase confirmation includes its durable interaction reference. `/refund`
accepts that reference and asks NekoDB to refund only the caller's purchase in
the current guild. NekoDB atomically credits the original amount, removes one
inventory unit, and records a durable refund receipt. Replaying the same refund
interaction returns the prior result; a second refund with a new interaction
is rejected. No price or user identity can be supplied by the caller. Refund
responses are private for slash interactions.

The wardrobe adapter uses the versioned `boutique.wardrobe.v1` command. `/wardrobe`
reads equipped slots; `/equip <slot> <item>` and `/unequip <slot>` use the
same registry for slash, `nya!`, and mention dispatch. NekoDB verifies ownership
in the caller's application namespace and guild, then stores slot state and an
idempotency receipt atomically. Equipment changes are private on slash
interactions. The bot does not decrement inventory when an item is equipped.
The nail studio adds `/nails`, `/nail-catalog`, `/nail-set <item>`, and
`/nail-clear`. `nail-catalog` reads typed nail metadata from the same
versioned NekoDB purchase catalog; the other equipment commands use the exact
same `nails` wardrobe slot. They require a configured NekoDB wardrobe
definition and guild-scoped ownership; no separate storage or purchase path is
introduced.

The `/collection` command executes the read-only `boutique.calendar.v1`
definition. NekoDB supplies the guild-specific collection, local date, time
zone, season, day segment, and optional configured event ID. Tori validates the
bounded result and renders it ephemerally. Collection choice is recomputed from
NekoDB's current clock and configured IANA zone after restarts; Tori does not
cache a rotation timer. Event dates and guild overrides must be maintained by
an authorized NekoDB command administrator.
`/outfit-save`, `/outfit-list`, `/outfit`, and `/outfit-delete` manage up to ten
presets per guild member. Applying one replaces equipped slots atomically after
NekoDB checks the current allowlist and inventory. Discord interaction IDs are
the idempotency keys; ambiguous writes are not retried automatically.

The voluntary transformation adapter uses `persona.transformation.v1`.
`/transform <variant|random>` stores a one-hour cosmetic look for the invoking
member; `/nekoprofile` reads it and `/restore-look` ends it early. The `random`
choice is stable for the Discord interaction ID. Configure `mooncat`, `sakura`,
`midnight`, and `snowbell` variants in NekoDB before enabling these commands.
Only guild/user-scoped cosmetic data is stored: no other member is targeted and
no Discord profile, role, or nickname is changed. The mTLS integration test
verifies set, profile, and restore through the shared command registry.

Mention-only greetings and daily claim copy can use NekoDB's
`persona.response.v1` command named `persona-mention`, with weighted `mention`
and `daily` contexts. The guild's preferred locale selects an exact-language
variant first, then its base language, then the default variant. Tori formats
the `{streak}` value as English `day(s)` or German `Tag(e)` based on the selected
guild locale. A daily template must include `{reward}`, `{balance}`,
`{streak}`, and the literal currency name `Neko Coins`; Tori substitutes only
those numeric values and rejects mass mentions, user mentions, unknown tokens,
and Justine's `Royal Ribbons` currency. The authorized NekoDB command
administrator can publish a higher definition version without rebuilding
Tori. Selection uses the Discord invocation ID, so a retried request against
the same definition version chooses the same variant. If the optional daily
pool is missing, unavailable, or invalid, Tori uses its built-in safe response
pool; the reward transaction remains authoritative and is never repeated for
copy selection. These lookups use the configured NekoDB request timeout.
Synthetic mTLS integration tests exercise the configured response and fallback;
no Discord Gateway or live server was used.

The adapter records confirmed outcomes and exposes a durable moderation intent
lifecycle. `BeginModerationCase` reserves a pending NekoDB case before an
external action; `CompleteModerationCase` records a final succeeded, failed, or
unknown outcome. Replays return saved state, changed payloads and final-state
changes are rejected, and an unknown outcome cannot be reissued automatically.
An authorized moderator may append one evidence note and an observed outcome to
a pending or unknown case using `ModerationPhase=reconcile`, the explicit case
number, and a separate idempotency key. This review does not change the
original status or issue a Discord action. The Neko-Tori `/case-reconcile`
command first reads one exact guild-scoped case through `moderation-history`,
then checks for exactly one bot-authored Discord audit entry matching its
guild, case-number reason, action, and target. Neko-Tori writes the audit entry
ID as the evidence note only after that match; this is still an application-side
verification, not a proof performed by NekoDB. Missing or ambiguous audit
entries leave the case unchanged. Warnings and purges are not reconciled.
Cases have monotone numbers per application, namespace, and guild. The shared
command registry wires warn, timeout, kick, ban, and unban to fresh Discord
REST authorization snapshots and this durable lifecycle. No live Discord
registration or action was performed during local tests. If the external
outcome or final persistence is uncertain, the command reports an unresolved
case and will not replay it; authorized manual review is available through the
private `/case-resolve` command, while unique audit-log confirmation is
available for supported actions through `/case-reconcile`.

Eligible non-command messages in guilds can receive XP through the bounded
gateway worker. Direct messages, bot-authored messages, empty messages, and
recognized commands are excluded. Tori applies a bounded one-minute local
per-member throttle to limit protocol traffic; NekoDB's configured XP command
cooldown is authoritative and must be at least one minute. XP is not awarded
when the NekoDB experience definition is missing or disabled. The private
`/profile` response includes the consistent wallet, streak, XP total, and
level.

The local principal example grants the bot `command-execute` and defines a
separate `nekodb-admin-local` identity for registration. Seed the required
definitions with the official NekoDB `nekodb-admin command` tool while the
store is stopped, or use the client `RegisterCommand` API from a separately
authorized admin process. The application identity cannot provision its own
rules. The offline CLI requires access to the store's master key and must not
run while the server holds the exclusive store lock.

For an initial review, `config/nekotori-command-definitions.example.json`
contains the complete set of command names and validated data shapes used by
the current Neko-Tori adapter. Every example definition is disabled and several
values are illustrative; review rewards, products, calendar settings, response
text, and retention before deliberately enabling anything. With a current
NekoDB `nekodb-admin` build that supports atomic bundles, register an operator-
reviewed copy in one transaction while the database is stopped:

```sh
nekodb-admin command-bundle --store <stopped-store> --application nekotori \
  --namespace nekotori --definitions-file <reviewed-definitions.json>
```

The Neko-Tori runtime still cannot provision definitions. Grant it only the
operations required by its enabled features; use a separate authorized
operator identity for registration. Back up and verify the store before this
offline change.

`config/nekodb-principals.example.json` is the matching NekoDB server policy
template for the Tori runtime identity. Copy it to the database host's protected
principal-policy path and configure `NEKODB_PRINCIPALS_FILE`; the certificate
must identify as `spiffe://nekodb.local/apps/nekotori`. This profile grants only
the operations exercised by the current adapter in the `nekotori` namespace;
it does not grant `command-register`, `economy-adjust`, `stats`, `metrics`,
backup, restore, or controller access. Keep operator registration credentials
and certificates separate from the bot's runtime identity.

## Current status

- **Implemented in NekoDB:** bounded length-prefixed JSON, TLS 1.3/mTLS,
  certificate chain and URI SAN identity validation, configured serial
  revocation, explicit namespace/operation grants, per-application isolation,
  rate limiting, encrypted storage, and idempotent mutations.
- **Implemented in NekoDB:** a compiled data-only command engine for daily,
  weekly, and work rewards, profile and balance reads, transfers, fixed-price
  purchases, inventory reads, idempotent XP awards, and atomic wallet/bank
  movements;
  explicit admin target allowlists; version conflicts; and durable versioned
  execution results.
- **Implemented in NekoDB:** optional per-guild limited catalog stock with
  consistent availability reads and atomic purchase/refund accounting.
- **Implemented in NekoDB:** durable pending moderation intents with
  idempotent outcome finalization; unknown outcomes remain unresolved, and
  changes to a final outcome are rejected.
- **Implemented in NekoDB:** explicitly granted, bounded newest-first
  moderation history scoped to one guild; read-only and controller roles are
  denied, and missing or corrupt numbered records fail closed.
- **Implemented in NekoDB:** guild-scoped giveaways with escrowed NekoCoin
  prizes, bounded unique entries, cryptographic winner selection, atomic
  payout/refund, and durable idempotency receipts.
- **Implemented in Neko-Tori:** strict endpoint, namespace, server-name,
  certificate path, timeout, Discord token, and application-ID validation;
  authenticated database adapter with no automatic mutation retries. The
  Discord token may be read from a bounded secret file, mutually exclusive
  with the direct environment-variable form.
- **Conflict handling:** if NekoDB exhausts its bounded optimistic retries, it
  returns `TRANSACTION_CONFLICT` and confirms that this request did not commit.
  Tori presents a retry message for reward claims, transfers, and purchases;
  its client never replays the mutation automatically. This response is distinct
  from a timeout or `COMMIT_UNKNOWN` result.
- **Implemented in Neko-Tori:** `/ping`, `/db-health`, `/daily`, `/weekly`,
  `/work`, `/profile`, `/balance`, `/pay`, `/deposit`, `/withdraw`, `/buy`, `/refund`, `/inventory`, `/warn`,
  `/timeout`, `/kick`, `/ban`, `/unban`, private-slash-only `/cases`, and
  private `/case-reconcile` for uniquely matching audit evidence. The
  commands use typed recipient, amount, item, target, and duration options
  where applicable. Economy and moderation action handlers are also reachable
  through `nya!` and direct bot mentions; `/cases` does not return data on
  public message paths. Database health and economy commands call the real
  NekoDB protocol client.
- **Implemented in Neko-Tori:** `/giveaway` and the shared `nya!`/mention
  handler support create, list, status, enter, end, and cancel through the
  authenticated NekoDB client. The command is available only when the connected
  adapter supports the typed operation; no automatic deadline or public
  announcement delivery is claimed.
- **Implemented in Neko-Tori:** eligible guild message XP is submitted through
  a bounded background worker. A local one-minute throttle reduces request
  volume; NekoDB atomically enforces the configured award cooldown and durable
  event idempotency. `/profile` displays XP and level from one consistent read.
- **Implemented in Neko-Tori:** `/shop` and `nya!shop [page]` read the active
  purchase catalog over the authenticated protocol, display eight validated
  products per private page, show remaining limited stock or sold-out status,
  and use the same stored prices as `buy`. NekoDB remains authoritative if
  stock changes after the catalog view.
- **Tested locally:** synthetic daily, weekly, and work claims commit through
  mTLS, replay the same Discord invocation ID without a second credit, respect
  their configured independent cooldowns, and keep balances separate between
  guilds.
- **Tested locally:** `/profile` reads a balance and daily streak together from
  one NekoDB store view over loopback mTLS; the handler is shared with prefix
  and mention dispatch and returns an ephemeral slash-command response.
- **Tested locally:** the `/pay` shared command handler performs a guild-scoped
  mTLS wallet transfer, replays the same invocation without double-debiting,
  and keeps the recipient balance isolated across guilds. Prefix, mention, and
  slash argument paths share the handler; no live Discord registration was run.
- **Implemented and tested:** `/deposit` and `/withdraw` call the typed bank
  command through synthetic loopback mTLS. Tests verify durable replay,
  wallet/bank profile consistency, invalid amounts, and guild isolation. No
  live Discord registration or action was run.
- **Tested locally:** `/buy` and `/inventory` run through the authenticated
  protocol adapter against an isolated NekoDB test store. Replaying the same
  Discord interaction returns its saved purchase result without a second
  debit; inventory is sorted and private on the slash path. No live Discord
  registration was run.
- **Implemented and tested:** `/refund` uses the purchase reference from `/buy`.
  Synthetic loopback mTLS verifies the atomic credit and inventory decrement,
  stable replay, rejection of a second refund, and private-command response.
  No live Discord registration or action was run.
- **Implemented and tested:** `/wardrobe`, `/equip`, and `/unequip` run through
  synthetic loopback mTLS. Tests cover ownership, guild isolation, stable
  duplicate handling, persistence, display, and clearing a slot. No live
  Discord registration was run.
- **Implemented and tested:** outfit save, list, apply, replay, and delete run
  through synthetic loopback mTLS. NekoDB tests also cover concurrent apply,
  guild and user isolation, atomic replacement, and restart persistence. No
  live Discord registration was run.
- **Tested locally:** message XP is awarded and replayed through loopback mTLS;
  the saved profile remains guild-scoped, cooldown retries do not increase XP,
  and Gateway tests confirm commands, bot messages, and DMs do not enter the XP
  queue. Slash profile output includes the resulting progress.
- **Tested locally:** Tori's economy handlers call NekoDB's `command-execute`
  path over synthetic loopback mTLS. The integration test seeds temporary
  definitions and verifies daily/weekly/work replay and cooldowns, balance,
  transfer replay, purchase replay, inventory, and guild isolation.
- **Tested locally:** the DiscordGo slash handler and shared command registry
  execute a daily reward and Boutique purchase through the real NekoDB mTLS
  protocol adapter. The test creates a compact authenticated backup, removes
  the original temporary store, restores into a new directory, restarts the
  NekoDB server, and verifies wallet history, inventory, guild isolation, and
  idempotent replays through a new Tori client. It also verifies that an
  unregistered mTLS identity and a client requesting an ungranted namespace
  or operation are denied. Discord REST uses a local recorder; no Gateway,
  Discord account, or production service is used.
- **Implemented and tested:** the Neko-Tori adapter reserves and finalizes
  moderation cases through the authenticated NekoDB client. Synthetic mTLS
  tests verify pending replay, successful completion replay, changed-outcome
  rejection, actor binding, and guild-scoped numbering. No Discord action is
  issued by these tests.
- **Implemented and mock-tested:** moderation handlers authorize fresh REST
  snapshots, persist intent before an action, record succeeded/failed/unknown
  outcomes, and refuse to repeat an idempotent replay. Tests do not call
  Discord; live permissions, application-command registration, and actual
  actions remain unverified.
- **Implemented and tested:** `/cases` requires a fresh Discord REST permission
  check, limits output to eight guild-scoped records, neutralizes mention and
  formatting syntax in reasons, and relies on NekoDB's separate operation
  grant. Synthetic loopback mTLS verifies newest-first ordering and guild
  isolation. Public prefix and mention invocations do not return case data; no
  live Discord registration was performed.
- **Tested locally:** generated CA/server/client certificates; authenticated
  loopback protocol health/readiness, get/put/delete, idempotent replay,
  changed-payload rejection, ungranted namespace denial, and rejection of an
  untrusted server. Tests use only synthetic data and temporary files.
- **Implemented, not live-tested:** Discord Gateway startup and slash-command
  synchronization. Registration is off by default and requires
  `NEKOTORI_REGISTER_SLASH_COMMANDS=true`; tests use fakes and no real Discord
  token or REST action was used.
- **Implemented but not live-tested:** fresh Discord REST authorization and
  moderation action wiring. Pending or unknown outcomes require a private,
  authorized moderator review; no automatic Discord action is retried.
- **Implemented and locally tested:** nail catalog/equipment commands, outfit
  presets, and `/collection` use typed NekoDB definitions over synthetic
  loopback mTLS. Calendar selection is recomputed by NekoDB for each guild
  using its configured IANA time zone and rules.
- **Implemented and locally tested:** Modmail delivery metadata/configuration,
  permissions, the NekoDB mTLS outbox adapter, bounded queue recovery, and
  conservative unknown-outcome handling. The optional payload queue remains
  disabled by default; no live Discord DM or channel delivery was performed.
- **Implemented, not live-tested:** optional Lavalink v4 adapter and isolated
  guild queues. No production node connection or playback was attempted.
- **Implemented and locally tested:** private `/case-resolve` human review and
  `/case-reconcile` audit-log verification for timeout, kick, ban, and unban.
  Reconciliation requires one exact bot-authored audit entry, persists its ID,
  preserves the original case status, and never repeats a Discord action.
  Warnings, purges, and live Discord operation are not verified.

The vendored NekoDB module snapshot is pinned in `go.mod` to commit
`2c2d6e70099f` (virtual-token economy support). Update the module pin, vendor
snapshot, and protocol integration tests together when the NekoDB client
contract changes. The durable queue requires a separately provisioned
`modmail-outbox` command definition of kind `modmail.delivery.v1`, with bounded
`delivery_retention_ms` (24 hours–365 days; 30 days if omitted); the bot must
not receive `command-register` authority.

## Virtual tokens

The private `/crypto market`, `/crypto wallet`, `/crypto buy`, and `/crypto
sell` operations (also available through `nya!crypto ...` and bot mentions)
use NekoDB's `economy.crypto.v1` command over the existing authenticated v1
protocol. NekoCoins remain the only wallet currency; token holdings are a
separate guild- and member-scoped asset. A trusted operator configures at most
16 tokens with stable IDs and fixed whole-NekoCoin unit prices. Buy and sell
commit the wallet delta, virtual holding, ledger entry, and durable idempotency
receipt atomically in NekoDB. Market and wallet are read-only and do not write
receipts. Rates are operator-set values, not market prices: no external price
feed, blockchain, wallet, or real-money conversion is used. Because changing a
configured rate affects future sale proceeds, rate changes require operator
review. The example command definition is disabled; the bot needs the existing
`command-execute` grant only and must not receive `command-register`.

## Neko Coins wallet history

The private `wallet-history` command reads the latest five Neko Coins
transactions for the invoking member in the current guild through NekoDB's
bounded `economy-history` operation. The Neko-Tori principal needs that
operation explicitly granted. Results are wallet-scoped, newest-first, and
never expose another member's history. NekoDB writes ledger rows atomically
with the balance change and idempotency receipt for new daily/reward claims,
purchases, refunds, transfers, and bank movements. Existing pre-ledger
transactions are not backfilled, so the command reports only entries recorded
since the ledger feature was introduced.

The client validates every ledger kind currently emitted by the NekoDB v1
economy engine, including stock and virtual-crypto trades, loans, bounties,
giveaways, companies, properties, mining, and upgrades. Unknown kinds remain
rejected so malformed or incompatible responses fail closed.

The private, administrator-only `wallet-audit` command checks the invoking
administrator's wallet against its full ledger. It requires the explicit
`economy-reconcile` principal grant and reports aggregate results only. The
audit is read-only and refuses to claim consistency for missing history,
corruption, mismatches, or ledgers above NekoDB's 100,000-entry bound.

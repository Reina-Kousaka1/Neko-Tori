# Command expansion status

This document tracks the requested Neko-Tori command expansion against the
current Go registry and the NekoDB v1 contract. Slash commands, `nya!` prefix
commands, and direct bot mentions use the same registry. The `givemoney` alias
is accepted only by prefix and mention parsing; it dispatches to the existing
`pay` transfer and is not registered as a slash command.

## Implemented in this change

- `/slots bet:<amount>` and `nya!slots <amount>` call NekoDB's typed,
  guild-scoped `economy.slots.v1` operation. The server validates the configured
  wager ceiling, selects three reels with `crypto/rand`, and commits wager,
  gross payout, wallet ledger entry, cooldown, result, and durable idempotency
  receipt atomically. Exact interaction retries return their recorded result;
  uncertain commits are reported as requiring reconciliation. The shipped
  command definition is disabled by default and has no real-money or external
  cryptocurrency behavior.
- `/opencrates [amount]` and `nya!opencrates [amount]` use a versioned
  `economy.opencrates.v1` NekoDB operation. NekoDB atomically consumes up to
  ten guild-owned crates, chooses configured item rewards with `crypto/rand`,
  grants them, and persists the cooldown, history, and interaction receipt.
  Replaying an interaction returns the original rewards without consuming
  another crate. The example definition is disabled by default; no local
  inventory fallback is used.
- `/crime` and `nya!crime` use NekoDB's `economy.crime.v1` weighted reward
  operation, with a durable guild/member cooldown, cryptographic outcome
  selection, ledger/history entry, and idempotent retry receipt. The example
  definition is disabled by default. It grants virtual NekoCoins only; it does
  not debit or target another member and has no penalty outcome.
- `/rob user:<member>` and `nya!rob @member` call NekoDB's atomic
  `economy.rob.v1` operation. The configured success chance and maximum take
  are bounded; success transfers only the target's available wallet balance,
  failure changes no balances, and either result consumes a persistent
  per-actor guild cooldown. Attempts are idempotent and require a verified
  same-guild target. The example definition is disabled by default.
- `/crypto market`, `/crypto wallet`, `/crypto buy`, and `/crypto sell` use
  NekoDB's `economy.crypto.v1` operation over the authenticated protocol. Token
  holdings are separate from NekoCoins, scoped to guild and member, and use
  fixed operator-configured rates. Trades atomically update wallet, holdings,
  ledger, and durable idempotency receipts; read operations do not write
  receipts. The example definition is disabled by default. These are simulated
  virtual tokens with no external price feed, blockchain, wallet, or real-world
  value. See `docs/virtual-crypto.md`.
- `/wateratree` and `nya!wateratree` increment a guild-scoped NekoDB counter.
  The Discord interaction/message ID makes retries idempotent. It is a
  participation count only: no rewards, per-member profile, or real-world
  environmental claim is attached to it.

- `/bank balance`, `/bank deposit`, and `/bank withdraw`. Deposits and
  withdrawals use the existing idempotent NekoDB `bank` operation; the
  balance view reads one consistent wallet/bank profile. Existing top-level
  `/deposit` and `/withdraw` remain available through the same operation.
- `/profile` now returns an ephemeral embed with the actual available wallet,
  bank, daily streak, XP, level, prestige count, and timezone fields. When the
  complete NekoDB profile interface is available, all economy values come from
  one consistent profile snapshot; older adapters retain their existing
  partial-profile fallback.
- `/prestige` resets guild-scoped profile XP only after the configured level
  threshold. NekoDB atomically preserves a durable prestige count, history,
  and idempotency receipt; NekoCoins, the XP cooldown, and separate career
  progress are unchanged. The example definition is disabled by default and
  uses a configurable required level.
- `/kredit status|borrow|repay` is backed by NekoDB's atomic
  `economy.loan.v1` operation. It persists debt, wallet changes, ledger,
  history, and idempotency receipts together. Loans use a single flat fee and
  never compound. The command remains unavailable until an operator provisions
  its disabled sample definition; see `docs/virtual-loans.md`.
- `/bounty create|list|status|claim|approve|decline|cancel` and the matching
  prefix/mention forms use NekoDB's atomic `economy.bounty.v1` escrow ledger.
  Creation escrows the configured reward; the creator reviews a claim, and
  approval releases funds once. A creator may cancel an open or claimed task
  for an atomic refund. Durable idempotency, concurrent claims, guild isolation,
  bounded history, cancellation at the transition cap, and mention-safe task
  display are tested. The sample definition is disabled by default; see
  `docs/virtual-bounties.md`.
- `/dividende` and `/invest dividend` use NekoDB's atomic stock-market
  operation. Per-asset rates are capped at 1,000 basis points; each member can
  claim once per UTC day. Wallet credit, ledger entry, day marker, and durable
  idempotency receipt commit together. Payouts use current virtual prices and
  integer NekoCoin arithmetic; see `docs/stock-market.md`.
- `/achievements` reads configured, guild-scoped milestones from NekoDB and
  supports one-time reward claims. NekoDB atomically records the wallet credit,
  ledger entry, claim marker, and retry receipt. Criteria can use XP, daily
  streak, wallet balance, or the existing level formula; all configured
  criteria must be met. Exact interaction replays return the original result,
  new requests cannot claim an already claimed reward, and no local balance
  fallback is used. Sample definitions are disabled until reviewed by an
  operator; see `docs/achievement-rewards.md`.
- `/firma status`, `/firma gruenden name:<name>`, `/firma rename name:<name>`,
  `/firma upgrade`, and `/firma collect` use NekoDB's atomic guild-scoped company
  state. Founding charges the configured
  cost once; fixed configured revenue is available immediately and then once
  per 24 hours, without missed-day accumulation. Configured upgrades atomically
  charge `base + level × step` and increase the company's stored daily revenue
  by a fixed amount, up to a bounded maximum level. Rename atomically records
  the new name, company history, and durable idempotency receipt without
  changing the wallet, revenue, level, or collection timing. The sample is
  disabled by default; see `docs/virtual-companies.md`.
- `/immobilie status|kaufen|collect` uses an atomic, guild-scoped NekoDB
  property record. Purchase debits the configured one-time price; collection
  pays fixed configured income immediately and then once per 24 hours, without
  catch-up. The sample definition is disabled; see `docs/virtual-properties.md`.
- `/rig status|build|power|collect` and `/strom zahlen` use NekoDB's atomic,
  guild-scoped virtual rig. Purchase and electricity use NekoCoins; production
  is a separate, non-convertible virtual asset. See `docs/virtual-mining-rig.md`.
- `/timezone zone:<IANA name>` stores a guild-scoped preference using the
  existing NekoDB `get`/`put` operations. Values are validated with Go's IANA
  timezone database. The Discord message/interaction ID is transformed into
  a stable idempotency key. A setting is shown as “Not configured” until saved.
- `/ping` reports the Discord Gateway heartbeat latency in milliseconds only
  when DiscordGo has a positive measurement; otherwise it explicitly reports
  that latency is unavailable.
- `/coinflip` remains no-stakes when invoked without arguments. With `choice`
  and `bet`, it uses NekoDB's configured, guild-scoped atomic Neko Coins wager:
  a correct guess pays 2× gross and a loss forfeits the wager. The optional
  wager requires a configured NekoDB adapter and enabled command definition;
  there is no local balance fallback or real-money/cryptocurrency conversion.
- `/rockpaperscissors` remains a free game when invoked with only a choice.
  Supplying both `choice` and `bet` routes the wager to NekoDB's configured,
  guild-scoped atomic `economy.rockpaperscissors.v1` operation. NekoDB chooses
  the opponent move with `crypto/rand` and atomically stores the wallet change,
  ledger entry, cooldown, result, and idempotency receipt. A win pays 2× gross,
  a tie refunds the wager, and a loss forfeits it. The sample definition is
  disabled by default; there is no local balance fallback or real-money/crypto
  conversion. `/8ball` remains no-stakes. See
  `docs/virtual-minigame-wagers.md`.
- `/counting` reports the next guild-scoped value. Setting
  `NEKOTORI_COUNTING_CHANNEL_ID` enables one shared channel. Incoming messages
  are processed by a bounded single worker and persisted through NekoDB's
  durable, idempotent counter. State transitions use NekoDB compare-and-swap
  with bounded conflict retries, so multiple bot processes cannot overwrite a
  stale counter value. Counter ownership and replay receipts remain guild- and
  message-scoped.
- `/wikipedia` searches English Wikipedia and `/github` reads public repository
  metadata. Both use fixed HTTPS hosts, a four-second client timeout, a bounded
  response body, and safe public error messages. GitHub lookups need no token;
  rate-limit responses are reported without retries. Search queries and
  repository names are sent to those public services when a user invokes the
  commands.
- `/fandoms wiki:<subdomain> query:<topic>` searches one explicitly selected
  Fandom-hosted wiki through its read-only MediaWiki Action API. This command's
  scope is a deliberate design decision because the original request did not
  define what “fandoms” should do: it searches only a caller-selected
  `*.fandom.com` wiki, uses HTTPS, a fixed `/api.php` path, bounded query and
  response sizes, and the same four-second timeout. Arbitrary URLs and
  non-Fandom hosts are rejected. Prefix and mention forms accept
  `fandoms <wiki-subdomain> <search words>`. Search text is sent to the
  selected public wiki. See the [MediaWiki Action API search documentation](https://www.mediawiki.org/wiki/API:Search).
- `/color hex:<value>` renders a private preview embed for a validated
  six-digit hexadecimal color. It does not change a saved profile or persist
  user input. Slash, `nya!` prefix, and bot-mention routing share the same
  command handler.
- `/questionoftheday` posts a public community prompt. A fixed local question
  list rotates deterministically at 00:00 UTC; it stores no user responses and
  needs no external API.
- `/soundboard list|play` uses Discord's built-in default and current-guild
  soundboard APIs. Playback is limited to sounds listed for that server and
  requires the member and bot to share a voice channel with the required
  permissions. It accepts no audio URLs; see `docs/soundboard.md`.
- `/trivia` serves a curated four-choice question that rotates by UTC date.
  Answers accept A–D through the shared command handler; this is a no-stakes
  game and makes no balance, profile, or persistent-state changes.
- `/blackjack action:<deal|hit|stand>` is a no-stakes game using a
  cryptographically shuffled standard deck. Sessions are isolated per guild
  and member, expire after 30 minutes, and are bounded in memory. Discord
  interaction retries are replay-protected for the same action during that
  window. Sessions intentionally do not survive process restarts and never
  touch NekoDB or NekoCoins.
- `/afk [reason]` records a guild-scoped, in-memory away note for at most 24
  hours. The bot clears it on that member's next ordinary server message and
  replies to up to three mentioned away members with mention parsing disabled.
  AFK state is intentionally transient and resets when the process restarts.
- `/outbreak action:<shelter|supply-run|rescue>` is a documented one-shot,
  no-stakes scenario. The explicit design uses success thresholds of 80%, 55%,
  and 60% respectively, selected with `crypto/rand`; it has no campaign,
  rewards, or persistent state. Same-interaction retries replay the first
  result for 30 minutes per guild/member.
- `/birthday set <MM-DD>`, `/birthday view`, and `/birthday clear` manage an
  explicitly supplied month/day privately in the member's guild-scoped NekoDB
  profile. No birth year or age is stored; there are no automatic birthday
  announcements because the current contract has no safe scheduled-delivery
  workflow.
- `/suggestion` validates an 8–1,500-character idea and posts it as a
  mention-safe embed to the configured same-guild text channel. It verifies
  cached channel ownership/type and the bot's View Channel, Send Messages, and
  Embed Links permissions. Suggestions are first recorded in NekoDB's
  encrypted `suggestion-outbox` command; confirmed Discord message IDs survive
  restarts and delivered text is erased from the receipt. Ambiguous Discord
  sends are retained as `unknown` and never automatically retried, so this is
  not an exactly-once delivery guarantee. A bounded per-guild/member one-minute
  cooldown remains process-local. Configure
  `NEKOTORI_SUGGESTION_CHANNEL_ID`; see `docs/suggestions.md`.

The profile timezone is a preference, not a location claim. It is isolated by
guild and Discord user ID. Generic NekoDB `put` is sufficient because this is
a single-key preference; it is not used as a substitute for atomic economy
operations.

## Existing command functionality reused

The registry already provides `/daily`, `/weekly`, `/work`, `/fishing`,
`/mining`, `/balance`, `/pay`, `/deposit`, `/withdraw`, profile XP/levels,
career progression, shop/inventory, marketplace, moderation, music, Modmail,
and the boutique/wardrobe systems. These handlers were reused and their
storage semantics were not replaced.

Gaming-stat commands already present in the repository were left untouched.
No gaming API clients, credentials, configuration, or dependencies were added
or repaired in this work.

The public lookup commands use the documented read-only
[MediaWiki Action API search module](https://www.mediawiki.org/wiki/API:Search)
and [GitHub REST get-repository endpoint](https://docs.github.com/en/rest/repos/repos#get-a-repository).

## Remaining work and NekoDB blockers

The following requested balance-changing systems remain incomplete:

- Additional investment models beyond the implemented NekoCoin stock market
  and virtual crypto holdings. Achievement rewards are implemented through
  NekoDB's durable ledger and idempotent claim primitive.
- Company lifecycle beyond founding, configured upgrades, and fixed revenue, and property management beyond the first fixed-income property. The virtual NekoCoin stock market and share portfolio
  are implemented through NekoDB; virtual loans are implemented separately,
  and task bounties use an escrowed NekoDB ledger flow. See
  `docs/stock-market.md`, `docs/virtual-loans.md`, and `docs/virtual-bounties.md`.
- Additional minigame payout systems beyond `/slots`, `/coinflip`, and the
  optional atomic `/rockpaperscissors` wager.

Work-reward upgrades are implemented through `/upgrade status` and `/upgrade buy`; company upgrades are available through `/firma upgrade`. See `docs/virtual-upgrades.md`, `docs/virtual-companies.md`, `docs/virtual-properties.md`, and `docs/virtual-mining-rig.md`. Company lifecycle beyond the first slice,
additional property types still need reviewed NekoDB domain models and atomic server operations. They must not be approximated with
local balances or separate `get`/`put` calls. NekoCoins and virtual
cryptocurrency must remain separate ledger assets when those features are
designed. Loans and bounties are separate durable NekoDB domain primitives and
do not imply those other features are supported.

Counting uses the `counter-write` CAS form in NekoDB protocol v1. The server
checks expected existence and value atomically, persists a request receipt, and
returns a conflict without consuming the idempotency key when another writer
changed the value. Tori retries only explicit `COUNTER_CONFLICT` responses a
bounded number of times; uncertain transport or commit outcomes fail closed.
Each bot process still has a bounded FIFO message queue, while the database CAS
coordinates concurrent processes.

`/remindme` is implemented through NekoDB's encrypted scheduled-reminder
primitive. It supports slash, `nya!`, and bot-mention invocation, owner-scoped
list/cancel, an automatic bounded worker, and restart recovery. Discord sends
with an uncertain result are retained as `unknown` and are never automatically
retried, so delivery is not exactly-once. The command definition must be
enabled by a trusted operator, and the NekoDB store must use checkpoint-v3 for
bounded idempotency receipts. `/giveaway` now uses NekoDB's atomic escrowed
NekoCoin drawing, bounded entries, guild scoping, durable idempotency, and
cryptographic winner selection. It is manually closed by its creator; no
automatic deadline or public announcement delivery is claimed. Automatic
birthday announcements still need a scheduled-delivery policy. AFK notices are
intentionally transient and reset on restart. Other
requested utility and entertainment commands still need individually defined
behavior and integration contracts; they are not represented by placeholder
handlers. The documented `/outbreak` behavior is a deliberately small,
one-shot no-stakes scenario, not a persistent outbreak campaign. `/soundboard`
uses Discord's native guild/default soundboard through the documented API v10
endpoints; see `docs/soundboard.md` for its explicitly scoped behavior and
permissions. `/hemdboys` remains open because the repository contains no prior
behavior or configuration contract from which a meaningful command can be
implemented without inventing its purpose.

## Verification scope

The new registry tests cover prefix/mention routing for the alias, slash-only
`pay` registration, private bank commands, timezone validation and scope,
profile and prestige embed fields, Fandom search validation and routing,
real-vs-unknown Gateway latency, and no-stakes game
responses, `/questionoftheday` public routing and UTC rotation, `/trivia`
answer validation and UTC rotation, validated `/color` previews, and
suggestion registration, input bounds, configuration state, and publisher
routing. The authenticated NekoDB end-to-end test asserts the specified economy,
game, community, profile, and diagnostic slash-command roots. It also checks
that `givemoney` remains prefix-only. `/hemdboys` is excluded until its purpose
is specified. Suggestion tests additionally cover outbox adapter validation,
delivery coalescing, process recreation, and non-retry of ambiguous sends. The
local mTLS NekoDB integration test also exercises suggestion persistence across
a standalone backup/restore. Reminder tests cover adapter request scoping, create replay,
owner/guild isolation, slash/prefix/mention dispatch, standalone backup restore,
and ambiguous DM handling without automatic retry. Suggestion bot tests verify same-guild channel authorization,
mention-neutralized payloads, and coalescing of concurrent repeated requests.
These are local component tests; they do not prove delivery against Discord's
live API. Existing integration tests also cover slash, prefix, and mention
routing. Blackjack tests cover natural and soft
aces, busts, deck validation, per-guild isolation, concurrent duplicate
interaction replay, session expiry, and slash/prefix/mention routing. AFK tests
cover input sanitization, guild isolation, expiration, capacity, and command
routing. Outbreak tests cover probability boundaries, invalid entropy, replay
and concurrency, guild isolation, expiry, and slash/prefix/mention routing.
Birthday command tests cover privacy, leap-day validation, guild scope,
clear/set/view behavior, and prefix routing; the mTLS NekoDB integration test
covers persistence, idempotency conflicts, clearing, and guild isolation.
Live Discord notification delivery is not tested here.
Achievement tests cover exact thresholds, guild scope, ephemeral output, safe
database-error handling, and a synthetic full Discord handler → mTLS adapter →
NekoDB store flow, including exact replay, no duplicate credit, and guild
isolation. Soundboard tests cover list/play routing, mention-safe names,
same-guild voice-state and permission checks, malformed sound IDs, and the
API-v10 REST request contract using a mock transport. Counting tests cover increment/reset, durable-message replay
behavior, guild isolation across separate registry instances, and overflow. The authenticated
NekoDB integration test exercises timezone writes and replay, guild isolation,
counting increments, concurrent writers from separate registries, and replay
protection through the real command registry and mTLS adapter, plus counter persistence/idempotency after standalone backup
restore with the source store removed. The slots tests cover server-configured
wager bounds, wallet insufficiency, cooldowns, accounting validation,
concurrent/idempotent transactions, slash replay, prefix/mention routing, and
the same durable result after standalone restore without the source store.
Rock-paper-scissors wager tests cover wallet bounds, cooldowns, accounting
validation, concurrent/idempotent transactions, slash replay, and prefix/mention
routing through the authenticated mTLS NekoDB adapter.

For this implementation pass, `go test -race -count=1 ./...`, `go vet ./...`,
and `go build ./...` passed on Windows/amd64 with CGO enabled. The full NekoDB
`go test -race ./...` suite also passed on Windows/amd64. Linux ARM64
cross-compilation with `CGO_ENABLED=0` passed in the previous local validation
pass. No live Discord, production database, Docker runtime, or Raspberry Pi was
used.

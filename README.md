# Neko-Tori

[![Go CI](https://github.com/Reina-Kousaka1/Neko-Tori/actions/workflows/ci.yml/badge.svg?branch=Neko)](https://github.com/Reina-Kousaka1/Neko-Tori/actions/workflows/ci.yml?query=branch%3ANeko)
![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)
![License: GPL-3.0](https://img.shields.io/badge/License-GPL--3.0-blue)
![Platforms](https://img.shields.io/badge/Builds-Windows%20%7C%20Linux%20AMD64%20%7C%20ARM64-blue)

An elegant Go Discord bot intended to become the successor to the archived
Java bot. It is designed to use NekoDB for persistent application data and
DisGoLink with Lavalink v4 for music, while keeping Discord actions in the bot.

## Current status

This repository contains strict runtime configuration, a vendored and pinned
NekoDB protocol client, a TLS 1.3/mTLS data adapter, a shared command registry,
and a DiscordGo Gateway runtime. `/help`, `/ping`, `/db-health`, administrator-only
`/db-stats`, `/daily`, `/weekly`, `/work`, `/fishing`, `/mining`,
`/crime`, `/rob`, `/slots`, `/opencrates`, `/wateratree`, `/profile`, `/balance`, `/wallet-history`, administrator-only
`/wallet-audit`, `/pay`, `/bank`, `/deposit`, `/withdraw`, `/timezone`,
`/coinflip`, `/rockpaperscissors`, `/8ball`, `/counting`, `/wikipedia`, `/github`, `/shop`,
`/buy`, `/refund`, `/inventory`, `/wardrobe`, `/equip`, `/unequip`, `/nails`,
`/nail-catalog`, `/nail-set`, `/nail-clear`,
`/outfit-save`, `/outfit-list`, `/outfit`, `/outfit-delete`, `/transform`,
`/nekoprofile`, `/restore-look`, `/market`, `/modmail`, `/remindme`, and `/suggestion` are
available as slash commands and through `nya!` or a direct bot mention. The
virtual economy also includes `/firma`, `/immobilie`, `/rig`, and `/strom` when
their disabled sample definitions are explicitly provisioned. Company upgrades,
property income, virtual rig charges, and separate non-convertible rig
production use atomic NekoDB operations. See
[`docs/virtual-mining-rig.md`](docs/virtual-mining-rig.md). The
independent `/fortnite`, `/valorant`, `/rainbow`, `/overwatch`, and `/osu`
commands provide public player lookups where a suitable authorized API exists;
they do not store player data and are outside the current command-expansion
work. See [`docs/gaming-stats.md`](docs/gaming-stats.md)
for providers, configuration, and unavailable APIs. `/collection`
shows the guild-specific NekoDB Fashion Calendar selection. The same
registry also exposes `/career` for guild-scoped Ballet, Volleyball, and Cheer
progression, plus `/warn`, `/timeout`, `/kick`, `/ban`, `/unban`, `/purge`,
and `/cases`. Unresolved timeout, kick, ban, and unban cases also support the
private `/case-reconcile` audit check when the bot can view the server audit
log. Neko Coins commands invoke versioned NekoDB definitions. `/daily`
successes and cooldown notices are public; operational failures are returned
privately. Responses are not automatically deleted.
`/rockpaperscissors` stays free without a wager; Neko Coins wagers are optional
and disabled until an operator enables the NekoDB command definition. See
[`docs/virtual-minigame-wagers.md`](docs/virtual-minigame-wagers.md).
`/remindme create`, `list`, and `cancel` use NekoDB's encrypted durable queue;
prefix and bot-mention forms use the same command registry. Reminder delivery
starts automatically after Gateway readiness, and uncertain DM sends are held
as unknown rather than retried. See [`docs/nekodb-contract-v1.md`](docs/nekodb-contract-v1.md)
for the command-definition, storage-format, and retention requirements.
The multi-company portfolio command and its explicit legacy-record conflict
behavior are documented in [`docs/company-portfolios.md`](docs/company-portfolios.md).
When the configured NekoDB principal grants `moderation-automod`,
administrator-only `/automod` commands configure detection-only per-guild
rules. Detection is disabled by default and never performs moderation actions;
see [`docs/automod.md`](docs/automod.md).
The optional shared counting channel is configured with
`NEKOTORI_COUNTING_CHANNEL_ID`; its single-process and persistence requirements
are documented in [`docs/counting.md`](docs/counting.md).
`/suggestion` requires the optional `NEKOTORI_SUGGESTION_CHANNEL_ID` destination
and the enabled NekoDB `suggestion-outbox` command; durable delivery and
ambiguous-send handling are documented in
[`docs/suggestions.md`](docs/suggestions.md).
Local mTLS tests exercise rewards, robbery attempts, balances, wallet and guild-bank transfers,
guild-scoped wallet history with idempotent transfer pagination, paginated
catalog reads, purchases, guild-scoped limited stock, escrow marketplace
listing/browse/purchase and durable replay, one-time
refunds, inventory, private wallet audits, wardrobe, catalog-backed nail
designs and outfit presets,
idempotent temporary cosmetic transformations, guild-isolated career selection
and atomic practice XP/Neko Coin awards, and message XP
against NekoDB's server library with synthetic certificates and data.
The `/daily` command is also exercised through the shared command registry and
the real Tori adapter, protocol client, NekoDB server, and encrypted store;
the test verifies durable idempotency replay and isolation between guilds.
Slash replies for economy commands are private to the
invoking user, except that `/daily` success and cooldown notices are public.
Prefix and mention replies appear in the channel where they are
invoked. `/wallet-audit` is an exception: it is administrator-only and rejects
prefix/mention invocation so the audit remains private. The `/buy` item option
offers bounded autocomplete suggestions from
the current guild's NekoDB catalog; final price, stock, and eligibility are
still rechecked atomically by NekoDB when the purchase is submitted. Slash
`/shop` pages include owner-bound Previous/Next controls; the text command can
also select a page explicitly.
Configured catalog preview links are syntax-validated HTTPS URLs. Tori displays
them without fetching or checking public reachability; configure public URLs
without credentials or private query tokens.
`/help` lists registered commands by category, with an owner-bound select menu
and page controls on slash interactions.
Slash `/outfit-save` opens a private, member-and-guild-bound modal for the preset
name; prefix and mention forms continue to accept the name as a text argument.

Tori's rule-based Discord presence rotates after the Gateway is ready. The
default interval is 120 seconds; `NEKOTORI_PRESENCE_INTERVAL` and
`NEKOTORI_PRESENCE_ACTIVITIES` can configure a bounded list of playing,
watching, and listening activities. See `docs/architecture.md` for the format.
When `NEKOTORI_PRESENCE_GUILD_ID` is configured, Tori can add read-only
NekoDB calendar context for the active collection, season, time segment, and
whether that collection includes Nail Studio products. A failed context lookup
does not stop the configured rotation.

`/warn`, `/timeout`, `/kick`, `/ban`, `/unban`, and `/purge` use fresh Discord
REST permission snapshots and durable NekoDB intent/outcome records. Purge is
limited to 100 recent messages in a guild text or announcement channel; older
messages are skipped. Slash replies are ephemeral except for `/daily` success
and cooldown responses; prefix and mention replies use their invoking channel.
Uncertain outcomes are not replayed and require
manual review. `/cases` is private-slash-
only and requires a fresh guild permission check plus an explicit NekoDB
`moderation-history` grant; it returns at most eight recent guild cases and
fails closed on authorization errors. `/case-reconcile` records success only
after one exact bot-authored audit entry matches; absent or ambiguous entries
leave the case unresolved. Tests use mocks and a local synthetic
mTLS server; no live Discord action or command registration has run.

Purchase refunds are available using the purchase reference returned by `/buy`;
each purchase can be refunded once by the same member in the same server.
An optional Lavalink v4 adapter and guild-scoped music commands are available
when `NEKOTORI_LAVALINK_URL` and one password source are configured. Queue state
is process-local. Voice playback has not been verified against the configured
Lavalink server. DAVE compatibility depends on a DAVE-capable Lavalink node
(Lavalink 4.2.0 or newer) and a client that sends the required voice-channel
ID; this adapter includes that field. See
[`docs/music.md`](docs/music.md).
Modmail receives member DMs through the existing Gateway session and forwards
them to one administrator-configured private guild text channel. The slash
subcommands `/modmail set-channel` and `/modmail status` are administrator-only;
the prefix forms are `nya!modmail set-channel <#channel>` and
`nya!modmail status`. Delivery references are stored in NekoDB without message
text by default. Encrypted transcript retention can be enabled explicitly with
`NEKOTORI_MODMAIL_TRANSCRIPTS_ENABLED=true` after separately provisioning the
NekoDB transcript command and its retention period. A durable in-flight marker
prevents duplicate forwarding when Discord delivery has an ambiguous outcome.
An optional encrypted durable delivery queue can be enabled with
`NEKOTORI_MODMAIL_DURABLE_QUEUE_ENABLED=true` after provisioning NekoDB's
`modmail-outbox` command with a 24-hour to 365-day `delivery_retention_ms`
(30 days by default). It resumes pending deliveries after Gateway readiness
and never automatically retries a delivery whose Discord outcome became
ambiguous.
Administrators can read retained messages only through the private
`/modmail transcript` slash command; prefix transcript reads are rejected.
See [`docs/modmail.md`](docs/modmail.md). Pending or unknown moderation cases
can receive one private, moderator-authorized evidence review through
`/case-resolve`; the original status is retained and Discord actions are never
retried. `/case-reconcile` checks Discord's audit log for a unique exact entry
for supported actions and records its ID; it never repeats an action. No live
Discord token or production database has been used.

## Development

Requires Go 1.27 or newer.

Command execution has a separate bounded deadline (default `30s`, configurable
with `NEKOTORI_COMMAND_TIMEOUT`, from `1s` to `2m`). `NEKODB_TIMEOUT` remains
the database client's request timeout. Separating these lets bounded external
work such as Lavalink track search use its own request budget without changing
the database connection timeout. At most 64 slash and prefix commands run at
once, with no more than eight per guild; additional requests receive a
retry-later response.

```sh
go test ./...
go test -race ./...
go vet ./...
go build ./...
```

The test configuration uses generated test certificates and synthetic
credentials. Do not add real Discord or database secrets to `.env.example` or
Git. Prefix commands require the Discord Message Content privileged intent to
be enabled for the bot application. Slash commands already registered for the
application can be handled immediately; Neko-Tori only creates or edits its
registered commands when `NEKOTORI_REGISTER_SLASH_COMMANDS=true` is explicitly set.
For a private test server, set `NEKOTORI_SLASH_COMMAND_GUILD_ID` to scope
registration to that guild; leave it blank for global registration.
Music commands require the optional Lavalink configuration. The adapter has
synthetic protocol coverage, but neither the configured Lavalink version nor a
live DAVE voice session has been verified; see
[`docs/music.md`](docs/music.md).

## Local Docker stack

`compose.yaml` describes a local Neko-Tori plus NekoDB stack. It publishes no
ports, uses a private database-only network plus a separate outbound network
for Discord, persists NekoDB in a named volume, and sets both restart policies
to `no`. Copy `.env.docker.example` to `.env` and supply only synthetic local
credentials and certificates before validating it. Discord and database
secrets are mounted as files at runtime. The database healthcheck uses a
separate read-only mTLS identity. The bot's loopback-only `/health/live`
reports process liveness; `/health/ready` requires both a ready Discord Gateway
and bounded, authenticated NekoDB readiness and capability checks for the
adapter's required operations. `/health/components` reports database capability
health separately. Dependency errors and missing grant names are not exposed.

The local credential helper can create a synthetic NekoDB certificate bundle
and a separate AutoMod spool key in a new directory:
`go run ./cmd/nekotori-local-secrets --output <new-local-secret-directory>`.
Use the generated spool key as `NEKOTORI_AUTOMOD_SPOOL_KEY_SOURCE`; Compose
stores encrypted pending detections in its own named volume. Do not reuse the
local bundle or spool key for production.

The Compose file expects this repository and NekoDB in sibling directories.
Docker is unavailable in the current environment, so neither Compose parsing,
image builds nor container startup have been verified locally. CI performs
multi-architecture image builds without publishing images.

To configure music in Compose, add the variable names from
`.env.music.example` to the untracked `.env`, create the referenced password
file, and include `compose.music.yaml` alongside `compose.yaml`. The overlay
mounts the node password as a file-backed Docker secret; without it, music
remains disabled. The example hostname is intentionally non-routable and is
not a tested node address.

## Integration status

See [`docs/nekodb-contract-v1.md`](docs/nekodb-contract-v1.md) for the
protocol, identity, permission, and local integration-test details. The
NekoDB client, protocol, economy, command, and server sources are vendored from
NekoDB commit `88160028b83e2e133dc51e3820011cc610d83c9a` so this repository
builds without a local sibling checkout. Keep the vendor snapshot aligned when
updating the NekoDB protocol dependency. DiscordGo v0.29.0 and its dependencies are pinned
and vendored as well.

Consent-based guild social interactions are documented in
[`docs/social-interactions.md`](docs/social-interactions.md).

See [`docs/feature-parity.md`](docs/feature-parity.md) for a source-reviewed
comparison with the archived Java/Elixir Tori project, including deliberately
unported ticket/order workflows and remaining feature gaps.

Career configuration, atomic rewards, cooldown behavior, and the manual
provisioning steps are documented in [`docs/careers.md`](docs/careers.md).

## License

GPL-3.0. See [`LICENSE`](LICENSE).

## Neko Controller

An opt-in protocol-v1 mTLS client can report service heartbeats and answer health probes. It is disabled unless its full endpoint and certificate configuration is provided. It sends no NekoCoins or NekoDB application data. See [the integration contract](docs/neko-controller-integration.md).

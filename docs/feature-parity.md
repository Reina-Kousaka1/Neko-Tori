# Tori legacy feature parity

This matrix compares Neko-Tori with the archived Java/Elixir application in
[`Reina-Kousaka1/Tori-Legacy`](https://github.com/Reina-Kousaka1/Tori-Legacy).
The legacy repository was inspected read-only at tree commit
`cf4fcde0309bfd5c689132ccc98f79ea17fd5c9b`. Its README and source files were
reviewed; this is a feature inventory, not a claim that every legacy feature
was independently run or verified.

Neko-Tori remains a separate Go implementation. No legacy implementation code
was copied. The legacy repository includes Java/JDA music, moderation,
tickets/orders and economy paths, alongside an Elixir/Nostrum economy/domain
service. The old system uses PostgreSQL; Neko-Tori uses NekoDB and does not
carry that storage dependency forward.

| Area | Legacy evidence | Neko-Tori status | Remaining work / boundary |
| --- | --- | --- | --- |
| Discord command transport | Java `CommandListener`, `CommandRegistration`, `PrefixCommands`; Elixir `discord/commands.ex` | **Implemented:** slash, `nya!` prefix and direct-mention dispatch share one Go registry. | Live command registration has not been run; it is opt-in. |
| Gaming profile lookups | No equivalent legacy game-stat adapter is claimed. | **Implemented as five independent commands:** Fortnite, VALORANT, Rainbow Six Siege, Overwatch 2, and osu! share slash, `nya!` prefix and direct-mention routing, bounded read-only provider clients and embeds. | Slash replies are ephemeral; message replies are public. VALORANT remains unavailable without an authorized player-linking flow; Fortnite, R6, and osu! require provider credentials; Overwatch uses a third-party public-data service. No live provider request was made. |
| Music and Lavalink | `MusicBot.java`, `TrackQueue.java`, `SpotifyPlayback.java`, `YouTubeSearch.java` | **Commands and protocol adapter implemented:** guild-scoped queue controls, DAVE-required `channelId`, and a startup minimum-version gate have synthetic tests. | The intended node's runtime and live DAVE playback have not been verified; require Lavalink 4.2.0+ and an isolated voice test before production. Queue state is process-local. |
| Moderation | `ModerationBot.java`, `ModerationPolicy.java`, `WebhookModLogger.java` | **Partial:** warn, timeout, kick, ban, unban, bounded purge, private case history, moderator review, and private audit-log reconciliation for timeout/kick/ban/unban; fresh permission snapshots and durable NekoDB intent/outcome cases. | Reconciliation requires one exact bot-authored Discord audit entry; warn/purge and missing or ambiguous entries stay unresolved. Live Discord permissions/actions are unverified. |
| Tickets and staff orders | `TicketOrderBot.java`, `TicketOrderStore.java`, `OrderPolicy.java` | **Intentionally not ported.** | The new project uses Modmail instead; it does not create ticket channels or reproduce ordering workflows. |
| Modmail | No equivalent single-channel DM flow is claimed for the legacy system. | **Partial:** one configured private destination, DM forwarding, staff replies, durable delivery metadata, bounded in-process work queues, guild/member-scoped session assignment and close/reopen lifecycle, and private administrator-only transcript reads in NekoDB. Encrypted transcripts and a separately bounded, restart-resumable delivery outbox are explicit opt-ins. | Both NekoDB commands require provisioning. Ambiguous Discord sends become `unknown` and are never automatically retried; secondary session metadata is not atomic with Discord delivery. Live Discord delivery remains unverified. |
| Economy rewards and wallet | Legacy Java `CurrencyStore`/`DailyCooldown`; Elixir `accounts.ex`, `activity.ex`, `idempotency.ex` | **Implemented for the current slice:** daily, weekly, work, weighted fishing/mining rewards, profile/XP, configured guild-scoped prestige, guild-scoped Ballet, Volleyball and Cheer careers, transfers, guild bank operations, virtual loans, and escrow-backed task bounties use NekoDB command definitions and durable idempotency. Prestige resets XP only after its configured level gate, preserves its receipt/history and count atomically, and leaves careers and NekoCoins intact. Bounty escrow, claim, creator review, payout/refund, bounded history, and guild isolation are covered by tests. Career practice atomically awards configured XP and virtual currency; bounded cross-career prerequisite DAGs, level gates, and equipped-item gates are enforced by NekoDB. | Legacy gambling flows, cross-server progression and legacy-specific rewards have not been ported. No real-money functions are included. |
| Virtual economy, companies and investments | No legacy NekoDB contract claimed. | **Implemented in bounded slices:** `/börse`, `/dividende`, `/invest portfolio|buy|sell|dividend`, `/crypto market|wallet|buy|sell`, legacy `/firma status|gruenden|upgrade|collect`, multi-company `/firmen katalog|status|gründen|rename|collect|upgrade`, `/immobilie status|kaufen|collect`, and `/rig status|build|power|collect` plus `/strom zahlen` use guild-scoped NekoDB operations. Stock, token, company, property, and rig trades use atomic state changes with durable idempotency; reads remain read-only. Virtual token holdings are separate from NekoCoins and use fixed operator-configured rates. Rig production is a non-convertible virtual asset; NekoCoin purchase and electricity costs use the wallet ledger. | Definitions are opt-in and disabled in the example bundle. Market/company/property/rig/token values are fictional and have no real-world value. Legacy single-company and multi-company definitions are mutually exclusive; existing records are never migrated automatically. More property types, exchange/trading for virtual rig assets, and investment products beyond the stock and fixed-rate token slices remain open. Live Discord registration and operation remain unverified. Virtual loans use a separate atomic NekoDB facility documented in `virtual-loans.md`. |
| Boutique and marketplace | `DynamicPricing.java`, `ShopCatalog.java`, Elixir `catalog.ex`, `marketplace.ex`, `shop/rotation.ex` | **Implemented for the current slice:** versioned NekoDB catalog, bounded stock, optional atomic sales-based pricing, deterministic weighted catalog rotation by UTC period, calendar-gated collection exclusivity, refunds, inventory, wardrobe/presets, nail designs, syntax-validated HTTPS preview links, and a guild-scoped player marketplace with escrow, atomic purchase, seller proceeds, cancellation, and durable idempotency. | Rotation requires an explicit NekoDB purchase-definition configuration; catalog candidates and prices are not rewritten. Live Discord registration and operation remain unverified. |
| Profiles and progression | Elixir `progression.ex`, `queries.ex`; Java command handlers | **Implemented for the current slice:** guild-scoped wallet/streak/global XP, level and prestige count, message XP awards, the gated `/prestige` claim, and Ballet/Volleyball/Cheer selection and practice progression through `/career`, `nya!career`, or a direct mention, including bounded acyclic prerequisite graphs, level and equipped-item gates. | Cross-server progression and legacy-specific level rewards remain unported. Live Discord command registration remains opt-in and was not run. |
| Social actions and relationships | `SocialActionCommands.java`; Elixir `social.ex`, `marriage.ex` | **Implemented:** opt-in social interactions plus `/marry propose|accept|decline|cancel`, `/marriage`, and `/divorce`, using the same slash, `nya!` prefix and direct-mention registry. NekoDB stores one guild-scoped current relationship, enforces recipient-only acceptance/decline and durable idempotency, and removes ended current state. | Relationship history is intentionally not queryable. Proposal targets are verified as current guild members; live Discord registration and behavior remain unverified. |
| Persona and presence | `ToriPersona.java`, `ToriPresencePolicy.java`, `ToriPresenceSync.java`; Elixir persona context | **Partial:** deterministic rule-based mention responses, configurable activity rotation, and optional read-only NekoDB calendar context for collection, season, time segment, and Nail Studio collections, plus voluntary temporary guild-scoped cosmetic transformation profiles. | Legacy semantic mood/context behavior is not reproduced. Transformations do not alter Discord account profiles, roles, or nicknames. No generated text or AI integration is used. |
| AutoMod | Elixir `auto_mod/` modules | **Detection-only foundation implemented:** three bounded rules, explicit per-guild opt-in, private administrator configuration, content-free NekoDB audit records, four deterministic guild shards under a shared 256-message bound and 64-message per-guild admission cap, and an optional encrypted persistent retry spool for matched events. | Automated actions are not implemented. Events can still be dropped before evaluation if shared or per-guild ingress capacity fills or a policy read fails; spool recovery requires its separate key and persistent storage. Live Discord and production mTLS behavior remain unverified. |
| Persistence and security | Legacy database interfaces and PostgreSQL/Flyway migrations | **Replaced:** encrypted NekoDB WAL, mTLS client, namespace grants, idempotent business commands and standalone backup/restore. | No PostgreSQL compatibility or legacy data migration is provided. NekoDB remains an early-stage bounded store, not declared production-ready. |
| Containers and platforms | Legacy Docker Compose includes PostgreSQL, Lavalink, API and bot services. | **Implemented as configuration:** separate NekoDB/Neko-Tori services, non-root images, no published ports, local restart policy `no`, CI AMD64/ARM64 image builds. | Docker Desktop is unavailable in the local environment; no local container runtime or Raspberry Pi hardware test has been completed. |

## Source references

The comparison used the archived repository's README and these source paths:

- Java: `Tori/src/main/java/music/MusicBot.java`, `ModerationBot.java`,
  `TicketOrderBot.java`, `DynamicPricing.java`, `SocialActionCommands.java`,
  `GamblingPolicy.java`, `MiningFishingPolicy.java`, and `StatusRotation.java`.
- Elixir: `Tori/economy-v2/lib/tori_economy/` modules for accounts, activity,
  catalog, marketplace, progression, social, marriage, persona and AutoMod.
- Neko-Tori implementation and current boundaries: [`README.md`](../README.md),
  [`architecture.md`](architecture.md), [`music.md`](music.md), and
  [`modmail.md`](modmail.md).

## Suggested next implementation order

1. Close storage and durability gaps in NekoDB before expanding the number of
   persistent business features.
2. Add remaining safe economy/catalog behaviors only with atomic NekoDB
   commands and replay/concurrency tests.
3. Keep social records minimal; design separate retention rules before adding
   queryable relationship or interaction-history features.
4. Keep tickets/orders out of scope; extend the existing Modmail lifecycle
   only after its overload and retention behavior is addressed.
5. Verify voice, moderation and deployment integrations in isolated test
   environments before describing them as operational.

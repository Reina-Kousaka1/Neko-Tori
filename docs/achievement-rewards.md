# Durable achievements

`/achievements` and `nya!achievements` read the configured achievement state for
the current guild. `/achievements claim:<id>` or `nya!achievements <id>` claims
one configured reward. NekoDB stores the rules, claim marker, wallet change,
ledger entry, and retry receipt. Tori does not keep a local balance fallback.

Before enabling the command, provision the `achievements` definition from
`config/nekotori-command-definitions.example.json` through the trusted NekoDB
operator path. Keep it disabled until the reward amounts and thresholds have
been reviewed for the target server. The sample rewards are design defaults,
not production policy. The bot certificate needs `command-execute`; it must
not receive `command-register`.

The sample rules use these NekoDB predicates:

- First Steps: at least 1 XP; 25 Neko Coins.
- Steady Paws: a 7-day daily streak; 50 Neko Coins.
- Coin Keeper: at least 1,000 wallet Neko Coins; 100 Neko Coins.
- Level Five: profile level 5; 250 Neko Coins.

Every non-zero predicate on a rule must be satisfied. Rewards are guild-scoped,
one-time claims. Tori uses the Discord interaction/message ID as the durable
idempotency key. Retrying the same interaction returns the original receipt;
a new interaction cannot claim an already claimed milestone. The NekoDB
command definition version is part of the idempotency fingerprint, so change
it when changing a rule or reward. XP levels use NekoDB's existing
`ExperienceLevel` progression formula.

This feature does not grant real-world value and does not change existing
balances, streaks, or cooldowns. The durable command must be provisioned before
the feature can answer; missing configuration fails closed and never substitutes
an in-memory balance or unlock state.

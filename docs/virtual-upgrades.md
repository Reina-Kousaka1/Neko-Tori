# Work reward upgrades

Neko-Tori's `/upgrade` command has two subcommands:

- `/upgrade status` (also `nya!upgrade status` or `@NekoTori upgrade status`) reads the caller's level and next cost.
- `/upgrade buy` purchases exactly one level. A successful response reports the debited NekoCoins, resulting level, and wallet balance.

The feature is configured through the NekoDB command definition named `upgrade`. The example definition in `config/nekotori-command-definitions.example.json` is disabled by default and is illustrative only; an administrator must review and register their chosen values before use. The matching `work` definition must also be enabled for work claims.

The configured cost for purchasing from current level `L` is:

```text
upgrade_cost(L) = upgrade_base_cost + L * upgrade_cost_step
```

Each level contributes `upgrade_bonus_bps` basis points to future `/work` rewards. If the member has level `L`, the configured work reward `R` becomes:

```text
work_reward = floor(R * (10,000 + L * upgrade_bonus_bps) / 10,000)
```

The bonus applies only to claims made after purchase; prior claims are never recalculated. Values, maximum level, arithmetic overflow, wallet sufficiency, and guild/member scope are checked in NekoDB. Purchases atomically debit the wallet, advance the level, append the ledger/history entry, and persist the idempotency receipt. The Discord interaction ID supplies the stable purchase key; on an uncertain commit, check status and do not submit a replacement purchase under a new key until the original outcome is resolved.

Balances and levels are isolated per guild. There is no conversion to real money or cryptocurrency. When the `upgrade` definition is absent or disabled, `/upgrade` is unavailable and `/work` uses its configured base reward without a bonus.

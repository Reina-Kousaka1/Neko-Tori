# Virtual guild companies

`/firma status`, `/firma gruenden name:<name>`, and `/firma collect` are
guild-scoped NekoDB operations. Prefix and bot-mention forms use the same
handler; prefix founding accepts both `gründen` and `gruenden`.

The operator-provisioned `firma` command definition supplies a one-time
founding cost and a fixed daily revenue amount. Both values are positive
NekoCoin amounts capped at 1,000,000,000. The example definition is disabled
by default. A member can own one company per guild. Names are trimmed, one
line, valid UTF-8, and at most 48 Unicode characters.

The first revenue collection is available immediately after founding. Each
successful collection credits exactly the configured fixed amount and starts a
24-hour cooldown. Missed intervals do not accumulate; there is no offline
catch-up or hidden interest. `status` reports the next eligible collection
time. Companies are virtual role-play assets and do not represent real
businesses, investments, or transferable property.

Founding and collection atomically update the company record, wallet, NekoCoin
ledger, history, and durable idempotency receipt. Exact retries return the
stored result; a changed payload with the same key is rejected. Guild and owner
IDs scope company records. This first slice does not yet support hiring,
upgrades, shares, loans, or company sale.

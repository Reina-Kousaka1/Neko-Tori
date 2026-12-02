# Virtual guild companies

`/firma status`, `/firma gruenden name:<name>`, `/firma rename name:<name>`,
`/firma upgrade`, and `/firma collect` are
guild-scoped NekoDB operations. Prefix and bot-mention forms use the same
handler; prefix founding accepts both `gründen` and `gruenden`.

The operator-provisioned `firma` command definition supplies a one-time
founding cost and a fixed daily revenue amount. Both values are positive
NekoCoin amounts capped at 1,000,000,000. The example definition is disabled
by default. It can also set an upgrade base cost, a nonnegative cost step, a
fixed daily revenue increase, and a maximum level from 1 through 50. These
four upgrade settings must either all be omitted (upgrade disabled) or be
valid together. A member can own one company per guild. Names are trimmed, one
line, valid UTF-8, and at most 48 Unicode characters. `rename` updates only
the owner's company name; it preserves founding time, level, stored daily
revenue, and collection timing. Renaming to the current name is rejected.
Rename state, company history, and its durable idempotency receipt commit
atomically; it does not alter the wallet or create a synthetic NekoCoin ledger
movement.

The first revenue collection is available immediately after founding. Each
successful collection credits exactly the configured fixed amount and starts a
24-hour cooldown. Missed intervals do not accumulate; there is no offline
catch-up or hidden interest. `status` reports the next eligible collection
time. Companies are virtual role-play assets and do not represent real
businesses, investments, or transferable property.

When upgrades are configured, `upgrade` costs `base cost + current level ×
cost step`, increments the level by one, and permanently adds the configured
fixed amount to that company's daily revenue. The maximum level is enforced by
NekoDB. Existing companies retain their persisted revenue across definition
changes; older records without a stored revenue use their configured base rate
until upgraded. The status command reports current level, daily revenue, and
the next upgrade cost. Revenue collection continues to use the company's
stored rate and the same 24-hour cooldown.

Founding and collection atomically update the company record, wallet, NekoCoin
ledger, history, and durable idempotency receipt. Exact retries return the
stored result; a changed payload with the same key is rejected. Guild and owner
IDs scope company records. Company upgrades have their own durable idempotency
receipt and `company-upgrade` ledger entry. Hiring, shares, loans, and company
sale remain unsupported.
